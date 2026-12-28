package integration_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bvarnai/git-drev/internal/domain"
	"github.com/bvarnai/git-drev/internal/errcode"
	"github.com/bvarnai/git-drev/internal/git"
	"github.com/bvarnai/git-drev/internal/state"
	"github.com/bvarnai/git-drev/internal/storage"
	"github.com/bvarnai/git-drev/test/integration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingDownloadStorage struct {
	storage.Manager
	downloadErr error
}

func (s *failingDownloadStorage) Download(ctx context.Context, req storage.TransferRequest) error {
	return s.downloadErr
}

func countStorageDirs(t *testing.T, storageDir string) int {
	t.Helper()
	entries, err := os.ReadDir(storageDir)
	require.NoError(t, err)
	count := 0
	for _, e := range entries {
		if e.IsDir() {
			count++
		}
	}
	return count
}

func headUUID(t *testing.T, f *integration.RepoFixture) string {
	t.Helper()
	subj := f.MustGit(f.WorkDir, "log", "-1", "--format=%s")
	meta, err := domain.ParseRevisionMeta(subj)
	require.NoError(t, err)
	return meta.UUID
}

func TestPutGuard_StaleWorkdirAndForceRecovery(t *testing.T) {
	f := integration.NewRepoFixture(t)

	// 1. Producer puts U1 and U2 on main
	var stdout, stderr bytes.Buffer
	f.WriteFile("data/file.txt", "version-1")
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "10"))
	u1 := headUUID(t, f)

	// Clone replica while origin/main is at U1, and get U1 into replica
	replica := f.CloneReplica("replica")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "get"))

	// Producer puts U2 on main
	f.WriteFile("data/file.txt", "version-2")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "20"))
	u2 := headUUID(t, f)
	require.NotEqual(t, u1, u2)

	// 2. Replica runs update (HEAD moves to U2, data/ still holds U1) and edits data/
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "update"))
	replica.WriteFile("data/file.txt", "stale-local-edit")

	storageBefore := countStorageDirs(t, f.StorageDir)

	// 3. Replica runs put without get -> blocked with exit 4, no remote upload
	stdout.Reset()
	stderr.Reset()
	err := replica.RunDrev(&stdout, &stderr, "put")
	require.Error(t, err)
	assert.Equal(t, errcode.ExitGitState, errcode.ExitCode(err))
	assert.Contains(t, err.Error(), "is based on revision")
	assert.Equal(t, storageBefore, countStorageDirs(t, f.StorageDir), "remote storage must remain untouched")

	// 4. Replica runs put --force -> succeeds and updates state.json to U3, unblocking subsequent put
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "put", "--force"))
	u3 := headUUID(t, replica)

	st, err := state.Load(filepath.Join(replica.WorkDir, ".git"))
	require.NoError(t, err)
	assert.True(t, st.Complete)
	assert.Equal(t, u3, st.UUID)

	replica.WriteFile("data/file.txt", "clean-follow-up")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "put"))
	u4 := headUUID(t, replica)
	assert.NotEqual(t, u3, u4)
}

func TestPutGuard_RemoteAheadBlocksInteractivePut(t *testing.T) {
	f := integration.NewRepoFixture(t)

	// 1. Put U1 on main
	var stdout, stderr bytes.Buffer
	f.WriteFile("data/file.txt", "v1")
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "10"))
	u1 := headUUID(t, f)

	// 2. Replica clones and syncs U1
	replica := f.CloneReplica("replica")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "get"))

	// 3. Producer pushes U2 to origin/main
	f.WriteFile("data/file.txt", "v2")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "20"))

	// 4. Replica edits data/ (still synced to U1 locally) and runs put without -s
	replica.WriteFile("data/file.txt", "local-edit-against-old-head")
	storageBefore := countStorageDirs(t, f.StorageDir)

	stdout.Reset()
	stderr.Reset()
	err := replica.RunDrev(&stdout, &stderr, "put")
	require.Error(t, err)
	assert.Equal(t, errcode.ExitGitState, errcode.ExitCode(err))
	assert.Contains(t, err.Error(), "Remote branch 'origin/main' has moved ahead of local HEAD")
	assert.Equal(t, storageBefore, countStorageDirs(t, f.StorageDir), "remote storage must remain untouched")

	// State remains U1
	st, loadErr := state.Load(filepath.Join(replica.WorkDir, ".git"))
	require.NoError(t, loadErr)
	assert.Equal(t, u1, st.UUID)
}

func TestPutGuard_IncompleteGetBlocksUntilResynced(t *testing.T) {
	f := integration.NewRepoFixture(t)

	// 1. Put U1 on main
	var stdout, stderr bytes.Buffer
	f.WriteFile("data/file.txt", "v1")
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "10"))
	u1 := headUUID(t, f)

	// 2. Replica clones and runs get with failing Download
	replica := f.CloneReplica("replica")
	app := replica.NewApp(&stdout, &stderr)
	app.Storage = &failingDownloadStorage{
		Manager:     app.Storage,
		downloadErr: errcode.NewError(errcode.ErrTransport, "simulated rsync failure"),
	}
	app.RootCmd.SetArgs([]string{"get"})
	err := app.Execute(context.Background())
	require.Error(t, err)
	assert.Equal(t, errcode.ExitTransport, errcode.ExitCode(err))

	st, loadErr := state.Load(filepath.Join(replica.WorkDir, ".git"))
	require.NoError(t, loadErr)
	assert.False(t, st.Complete)
	assert.Equal(t, u1, st.UUID)

	// 3. Replica put is blocked by incomplete state
	replica.WriteFile("data/file.txt", "partial-edit")
	storageBefore := countStorageDirs(t, f.StorageDir)
	stdout.Reset()
	stderr.Reset()
	err = replica.RunDrev(&stdout, &stderr, "put")
	require.Error(t, err)
	assert.Equal(t, errcode.ExitGitState, errcode.ExitCode(err))
	assert.Contains(t, err.Error(), "incomplete download")
	assert.Equal(t, storageBefore, countStorageDirs(t, f.StorageDir))

	// 4. Clean get restores complete state and unblocks put
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "get"))

	st, loadErr = state.Load(filepath.Join(replica.WorkDir, ".git"))
	require.NoError(t, loadErr)
	assert.True(t, st.Complete)

	replica.WriteFile("data/file.txt", "valid-edit")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "put"))
}

func TestPutGuard_CreateBranchFromSyncedRevisionAllowsPut(t *testing.T) {
	f := integration.NewRepoFixture(t)

	var stdout, stderr bytes.Buffer
	f.WriteFile("data/file.txt", "base")
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "10"))
	u1 := headUUID(t, f)

	// Replica gets U1, creates feature branch (marker carries U1), and runs put
	replica := f.CloneReplica("replica")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "get"))

	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "create", "feature/branch-from-u1"))

	replica.WriteFile("data/extra.txt", "branch-delta")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "put"))
	u2 := headUUID(t, replica)
	assert.NotEqual(t, u1, u2)

	st, err := state.Load(filepath.Join(replica.WorkDir, ".git"))
	require.NoError(t, err)
	assert.True(t, st.Complete)
	assert.Equal(t, u2, st.UUID)
}

func TestPutGuard_ExplicitSequenceRetainsOCCAndPreservesStateOnDropOlder(t *testing.T) {
	f := integration.NewRepoFixture(t)

	var stdout, stderr bytes.Buffer
	f.WriteFile("data/file.txt", "v1")
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "10"))
	u1 := headUUID(t, f)

	replica := f.CloneReplica("replica")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "get"))

	// Producer pushes seq 100
	f.WriteFile("data/file.txt", "v2-newer")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "100"))
	u2 := headUUID(t, f)

	// Replica puts older seq 50 -> OCC drops older and hard-resets to origin/main
	replica.WriteFile("data/file.txt", "v-older")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "put", "-s", "50"))
	assert.Contains(t, stderr.String(), "Newer revision found, dropping older")
	assert.Equal(t, u2, headUUID(t, replica))

	// Replica state.json must still reflect U1 (workdir still has local payload, not U2)
	st, err := state.Load(filepath.Join(replica.WorkDir, ".git"))
	require.NoError(t, err)
	assert.Equal(t, u1, st.UUID)
	assert.True(t, st.Complete)
}

func TestPutGuard_CustomDirectoriesLeaveStateUntouched(t *testing.T) {
	f := integration.NewRepoFixture(t)

	var stdout, stderr bytes.Buffer
	f.WriteFile("data/file.txt", "v1")
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "10"))
	u1 := headUUID(t, f)

	// Custom target dir in replica should not create state.json
	replica := f.CloneReplica("replica")
	customGetDir := filepath.Join(replica.BaseDir, "custom-get")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "get", customGetDir))

	_, err := state.Load(filepath.Join(replica.WorkDir, ".git"))
	assert.ErrorIs(t, err, state.ErrNotFound)

	// Custom source dir in replica should bypass workdir guard and leave state.json absent
	customPutDir := filepath.Join(replica.BaseDir, "custom-put")
	require.NoError(t, os.MkdirAll(customPutDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(customPutDir, "alt.txt"), []byte("alt"), 0o644))

	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "put", customPutDir))
	u2 := headUUID(t, replica)
	assert.NotEqual(t, u1, u2)

	_, err = state.Load(filepath.Join(replica.WorkDir, ".git"))
	assert.ErrorIs(t, err, state.ErrNotFound)
}

func TestPutGuard_LinkedWorktreeIsolatesState(t *testing.T) {
	f := integration.NewRepoFixture(t)

	// 1. Put U1 on main and sync workdir in main worktree
	var stdout, stderr bytes.Buffer
	f.WriteFile("data/file.txt", "main-v1")
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "10"))
	u1 := headUUID(t, f)

	// 2. Create a second branch with U2 and check it out in a linked worktree
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, f.RunDrev(&stdout, &stderr, "create", "feature/wt"))
	f.WriteFile("data/file.txt", "wt-v2")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "20"))
	u2 := headUUID(t, f)

	// Switch main worktree back to main and get U1
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, f.RunDrev(&stdout, &stderr, "select", "main"))
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, f.RunDrev(&stdout, &stderr, "get"))

	// Add linked worktree for feature/wt and run get so its own state.json records U2
	wtDir := filepath.Join(f.BaseDir, "linked-wt")
	f.MustGit(f.WorkDir, "worktree", "add", wtDir, "feature/wt")

	runInWT := func(args ...string) error {
		runner := git.NewExecRunner()
		runner.BaseEnv = f.Env
		var outBuf, errBuf bytes.Buffer
		app := f.NewApp(&outBuf, &errBuf)
		app.WorkingDir = wtDir
		app.RootCmd.SetArgs(args)
		return app.Execute(context.Background())
	}

	require.NoError(t, runInWT("get"))

	mainState, err := state.Load(filepath.Join(f.WorkDir, ".git"))
	require.NoError(t, err)
	assert.Equal(t, u1, mainState.UUID)

	wtGitDir := strings.TrimSpace(f.MustGit(wtDir, "rev-parse", "--git-dir"))
	wtState, err := state.Load(wtGitDir)
	require.NoError(t, err)
	assert.Equal(t, u2, wtState.UUID)
	assert.True(t, wtState.Complete)

	// Advance feature/wt on origin via a replica (U3) and update linked worktree HEAD without get
	replica := f.CloneReplica("replica")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "select", "feature/wt"))
	replica.WriteFile("data/file.txt", "wt-v3")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, replica.RunDrev(&stdout, &stderr, "put", "-s", "30"))

	require.NoError(t, runInWT("update"))
	require.NoError(t, os.WriteFile(filepath.Join(wtDir, "data", "file.txt"), []byte("stale-in-wt"), 0o644))

	// Linked worktree put must be blocked because its own state.json is U2 while HEAD is U3
	err = runInWT("put")
	require.Error(t, err)
	assert.Equal(t, errcode.ExitGitState, errcode.ExitCode(err))

	// Main worktree put on main (HEAD == U1, main state.json == U1) still succeeds
	f.WriteFile("data/file.txt", "main-v2")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put"))
	u4 := headUUID(t, f)
	mainStateAfter, err := state.Load(filepath.Join(f.WorkDir, ".git"))
	require.NoError(t, err)
	assert.Equal(t, u4, mainStateAfter.UUID)
}

func TestPutGuard_ProducerUpgradeAndCIWorkspaces(t *testing.T) {
	f := integration.NewRepoFixture(t)

	// 1. Seed existing revision U1 on main
	var stdout, stderr bytes.Buffer
	f.WriteFile("data/file.txt", "v1")
	require.NoError(t, f.RunDrev(&stdout, &stderr, "put", "-s", "10"))
	u1 := headUUID(t, f)

	// 2. Fresh CI clone on existing revision branch (no state.json) builds data/ and runs `put -s 20`
	ciClone := f.CloneReplica("ci-agent")
	ciClone.WriteFile("data/file.txt", "ci-build-20")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, ciClone.RunDrev(&stdout, &stderr, "put", "-s", "20"))
	u2 := headUUID(t, ciClone)
	assert.NotEqual(t, u1, u2)

	st, err := state.Load(filepath.Join(ciClone.WorkDir, ".git"))
	require.NoError(t, err)
	assert.Equal(t, u2, st.UUID)
	assert.True(t, st.Complete)

	// 3. Another CI agent pushes U3 (`put -s 30`); first CI clone updates, rebuilds data/, and runs `put -s 40`
	ciClone2 := f.CloneReplica("ci-agent-2")
	ciClone2.WriteFile("data/file.txt", "ci-build-30")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, ciClone2.RunDrev(&stdout, &stderr, "put", "-s", "30"))
	u3 := headUUID(t, ciClone2)

	stdout.Reset()
	stderr.Reset()
	require.NoError(t, ciClone.RunDrev(&stdout, &stderr, "update"))
	assert.Equal(t, u3, headUUID(t, ciClone))
	ciClone.WriteFile("data/file.txt", "ci-build-40")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, ciClone.RunDrev(&stdout, &stderr, "put", "-s", "40"))
	u4 := headUUID(t, ciClone)
	assert.NotEqual(t, u3, u4)

	// 4. Upgraded existing clone (no state.json) on matching HEAD runs interactive `put` without -s and succeeds
	upgradedClone := f.CloneReplica("upgraded-producer")
	upgradedClone.WriteFile("data/file.txt", "local-producer-build")
	stdout.Reset()
	stderr.Reset()
	require.NoError(t, upgradedClone.RunDrev(&stdout, &stderr, "put"))
	u5 := headUUID(t, upgradedClone)
	assert.NotEqual(t, u4, u5)

	upgradedState, err := state.Load(filepath.Join(upgradedClone.WorkDir, ".git"))
	require.NoError(t, err)
	assert.Equal(t, u5, upgradedState.UUID)
	assert.True(t, upgradedState.Complete)
}
