package cli_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bvarnai/git-drev/internal/cli"
	"github.com/bvarnai/git-drev/internal/command"
	"github.com/bvarnai/git-drev/internal/domain"
	"github.com/bvarnai/git-drev/internal/errcode"
	"github.com/bvarnai/git-drev/internal/git"
	"github.com/bvarnai/git-drev/internal/state"
	"github.com/bvarnai/git-drev/internal/storage"
	"github.com/bvarnai/git-drev/internal/term"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPutCommand_UnitTable(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, ".git-drev.yaml")
	cfgContent := `
workdir: data
remote:
  host: backup.example.com
  path: /storage/myrepo
`
	require.NoError(t, os.WriteFile(configPath, []byte(cfgContent), 0o644))

	dataDir := filepath.Join(tempDir, "data")
	require.NoError(t, os.MkdirAll(dataDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "file.txt"), []byte("hello"), 0o644))

	gitDirUpload := filepath.Join(t.TempDir(), ".git")
	gitDirFallback := filepath.Join(t.TempDir(), ".git")
	gitDirMarkerNonZero := filepath.Join(t.TempDir(), ".git")
	gitDirMarkerZero := filepath.Join(t.TempDir(), ".git")
	gitDirStaleDrop := filepath.Join(t.TempDir(), ".git")

	tests := []struct {
		name          string
		args          []string
		setupFS       func(t *testing.T, dir string)
		mockGit       map[string]mockGitResponse
		mockStorage   *storage.MockManager
		mockHooks     *mockHookRunner
		expectedCode  int
		errSubstr     string
		checkExecuted func(t *testing.T, executed []string, storageCalls []string)
		checkStderr   func(t *testing.T, stderr string)
	}{
		{
			name:         "excess arguments returns usage error",
			args:         []string{"put", "dir1", "dir2"},
			expectedCode: errcode.ExitUsage,
			errSubstr:    "Too many arguments",
		},
		{
			name: "detached HEAD returns ExitGitState/ErrDetachedHead",
			args: []string{"put"},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {err: &command.Error{ExitCode: 1, Category: errcode.ErrGitExec}},
			},
			expectedCode: errcode.ExitGitState,
			errSubstr:    "Detached HEAD state detected, aborting",
		},
		{
			name: "locked index returns ErrGitState",
			args: []string{"put"},
			setupFS: func(t *testing.T, dir string) {
				gitDir := filepath.Join(dir, ".git")
				_ = os.MkdirAll(gitDir, 0o755)
				_ = os.WriteFile(filepath.Join(gitDir, "index.lock"), []byte{}, 0o644)
			},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
			},
			expectedCode: errcode.ExitGitState,
			errSubstr:    "Git index is locked",
		},
		{
			name: "missing source directory returns usage error",
			args: []string{"put", "nonexistent-dir"},
			setupFS: func(t *testing.T, dir string) {
				_ = os.Remove(filepath.Join(dir, ".git", "index.lock"))
			},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
			},
			expectedCode: errcode.ExitUsage,
			errSubstr:    "does not exist or is not a directory",
		},
		{
			name: "invalid non-numeric sequence returns usage error",
			args: []string{"put", "-s", "abc"},
			setupFS: func(t *testing.T, dir string) {
				_ = os.Remove(filepath.Join(dir, ".git", "index.lock"))
			},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
			},
			expectedCode: errcode.ExitUsage,
			errSubstr:    "Invalid sequence \"abc\"",
		},
		{
			name: "successful put uploads, runs hook, commits and pushes",
			args: []string{"put", "-s", "100"},
			setupFS: func(t *testing.T, dir string) {
				_ = os.Remove(filepath.Join(dir, ".git", "index.lock"))
				require.NoError(t, state.Save(gitDirUpload, state.State{
					WorkDir:  "data",
					UUID:     "11111111-1111-4111-8111-111111111111",
					Complete: true,
				}))
			},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"11111111-1111-4111-8111-111111111111","seq":"50"}`},
				"rev-parse --git-dir":                                           {out: gitDirUpload},
				"add --all":                                                     {out: ""},
				"reset -- data":                                                 {out: ""},
				"commit --allow-empty -m *":                                     {out: "[main a1b2c3d] revision"},
				"rev-parse --verify --quiet HEAD^{commit}":                      {out: "84bb88d1234567890abcdef1234567890abcdef1"},
				"push --force-with-lease origin refs/heads/main":                {out: "Everything up-to-date"},
			},
			mockStorage: &storage.MockManager{
				CloneBaselineFn: func(ctx context.Context, host, basePath, srcUUID, dstUUID string) error {
					assert.Equal(t, "backup.example.com", host)
					assert.Equal(t, "/storage/myrepo", basePath)
					assert.Equal(t, "11111111-1111-4111-8111-111111111111", srcUUID)
					return nil
				},
				UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
					assert.Equal(t, "backup.example.com", req.Host)
					assert.Equal(t, "/storage/myrepo", req.BasePath)
					return nil
				},
			},
			expectedCode: errcode.ExitSuccess,
			checkExecuted: func(t *testing.T, executed []string, storageCalls []string) {
				assert.Contains(t, executed, "add --all")
				assert.Contains(t, executed, "reset -- data")
				assert.Contains(t, executed, "push --force-with-lease origin refs/heads/main")
				var foundClone, foundUpload bool
				for _, c := range storageCalls {
					if len(c) >= 13 && c[:13] == "CloneBaseline" {
						foundClone = true
					}
					if len(c) >= 6 && c[:6] == "Upload" {
						foundUpload = true
					}
				}
				assert.True(t, foundClone, "expected CloneBaseline call")
				assert.True(t, foundUpload, "expected Upload call")
			},
			checkStderr: func(t *testing.T, stderr string) {
				assert.Regexp(t, regexp.MustCompile(`\[git-drev\] Uploading directory revision '[0-9a-f]{8}-[0-9a-f]{4}\.\.\.' to host 'backup\.example\.com'\n`), stderr)
				assert.Regexp(t, regexp.MustCompile(`\[git-drev\] Uploaded directory revision '[0-9a-f]{8}-[0-9a-f]{4}\.\.\.' to host 'backup\.example\.com'\n`), stderr)
				assert.NotContains(t, stderr, "[git-drev] Staging revision metadata")
				assert.NotContains(t, stderr, "[git-drev] Committing revision metadata")
				assert.NotContains(t, stderr, "[git-drev] Pushing revision metadata to 'origin/main'")
				assert.Contains(t, stderr, "[git-drev] Committed revision metadata '84bb88d'\n")
				assert.Contains(t, stderr, "[git-drev] Pushed revision metadata to 'origin/main'\n")
			},
		},
		{
			name: "put falls back to plain committed log when HEAD hash is unavailable",
			args: []string{"put", "-s", "100", "-v"},
			setupFS: func(t *testing.T, dir string) {
				_ = os.Remove(filepath.Join(dir, ".git", "index.lock"))
			},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"00000000-0000-0000-0000-000000000000","marker":"true"}`},
				"rev-parse --git-dir":                                           {out: gitDirFallback},
				"add --all":                                                     {out: ""},
				"reset -- data":                                                 {out: ""},
				"commit --allow-empty -m *":                                     {out: "[main a1b2c3d] revision"},
				"rev-parse --verify --quiet HEAD^{commit}":                      {err: &command.Error{ExitCode: 1, Category: errcode.ErrGitExec}},
				"push --force-with-lease origin refs/heads/main":                {out: "Everything up-to-date"},
			},
			mockStorage:  &storage.MockManager{},
			expectedCode: errcode.ExitSuccess,
			checkStderr: func(t *testing.T, stderr string) {
				assert.Regexp(t, regexp.MustCompile(`\[git-drev\] Uploading directory revision '[0-9a-f]{8}-[0-9a-f]{4}\.\.\.' to host 'backup\.example\.com'\n`), stderr)
				assert.Regexp(t, regexp.MustCompile(`\[git-drev\] Uploaded directory revision '[0-9a-f]{8}-[0-9a-f]{4}\.\.\.' to host 'backup\.example\.com'\n`), stderr)
				assert.Contains(t, stderr, "[git-drev] Staging revision metadata\n")
				assert.Contains(t, stderr, "[git-drev] Committing revision metadata\n")
				assert.Contains(t, stderr, "[git-drev] Pushing revision metadata to 'origin/main'\n")
				assert.Contains(t, stderr, "[git-drev] Committed revision metadata\n")
				assert.NotContains(t, stderr, "[git-drev] Committed revision metadata '")
				assert.Contains(t, stderr, "[git-drev] Pushed revision metadata to 'origin/main'\n")
			},
		},
		{
			name: "successful put on branch with non-zero marker commit clones baseline from parent UUID",
			args: []string{"put", "-s", "100"},
			setupFS: func(t *testing.T, dir string) {
				_ = os.Remove(filepath.Join(dir, ".git", "index.lock"))
				require.NoError(t, state.Save(gitDirMarkerNonZero, state.State{
					WorkDir:  "data",
					UUID:     "11111111-1111-4111-8111-111111111111",
					Complete: true,
				}))
			},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "feature"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"11111111-1111-4111-8111-111111111111","marker":"true"}`},
				"rev-parse --git-dir":                                           {out: gitDirMarkerNonZero},
				"add --all":                                                     {out: ""},
				"reset -- data":                                                 {out: ""},
				"commit --allow-empty -m *":                                     {out: "[feature a1b2c3d] revision"},
				"push --force-with-lease origin refs/heads/feature":             {out: "Everything up-to-date"},
			},
			mockStorage: &storage.MockManager{
				CloneBaselineFn: func(ctx context.Context, host, basePath, srcUUID, dstUUID string) error {
					assert.Equal(t, "backup.example.com", host)
					assert.Equal(t, "/storage/myrepo", basePath)
					assert.Equal(t, "11111111-1111-4111-8111-111111111111", srcUUID)
					return nil
				},
				UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
					assert.Equal(t, "backup.example.com", req.Host)
					assert.Equal(t, "/storage/myrepo", req.BasePath)
					return nil
				},
			},
			expectedCode: errcode.ExitSuccess,
			checkExecuted: func(t *testing.T, executed []string, storageCalls []string) {
				var foundClone, foundUpload bool
				for _, c := range storageCalls {
					if len(c) >= 13 && c[:13] == "CloneBaseline" {
						foundClone = true
					}
					if len(c) >= 6 && c[:6] == "Upload" {
						foundUpload = true
					}
				}
				assert.True(t, foundClone, "expected CloneBaseline call for non-zero marker commit")
				assert.True(t, foundUpload, "expected Upload call")
			},
		},
		{
			name: "put on branch with ZeroUUID marker commit skips CloneBaseline",
			args: []string{"put", "-s", "100"},
			setupFS: func(t *testing.T, dir string) {
				_ = os.Remove(filepath.Join(dir, ".git", "index.lock"))
			},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"00000000-0000-0000-0000-000000000000","marker":"true"}`},
				"rev-parse --git-dir":                                           {out: gitDirMarkerZero},
				"add --all":                                                     {out: ""},
				"reset -- data":                                                 {out: ""},
				"commit --allow-empty -m *":                                     {out: "[main a1b2c3d] revision"},
				"push --force-with-lease origin refs/heads/main":                {out: "Everything up-to-date"},
			},
			mockStorage: &storage.MockManager{
				CloneBaselineFn: func(ctx context.Context, host, basePath, srcUUID, dstUUID string) error {
					t.Fatalf("CloneBaseline must not be called when parent is ZeroUUID")
					return nil
				},
				UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
					assert.Equal(t, "backup.example.com", req.Host)
					assert.Equal(t, "/storage/myrepo", req.BasePath)
					return nil
				},
			},
			expectedCode: errcode.ExitSuccess,
			checkExecuted: func(t *testing.T, executed []string, storageCalls []string) {
				for _, c := range storageCalls {
					if len(c) >= 13 && c[:13] == "CloneBaseline" {
						t.Fatalf("CloneBaseline was called: %s", c)
					}
				}
			},
		},
		{
			name: "stale push resolution drops older revision when local < remote",
			args: []string{"put", "-s", "50"},
			setupFS: func(t *testing.T, dir string) {
				_ = os.Remove(filepath.Join(dir, ".git", "index.lock"))
				require.NoError(t, state.Save(gitDirStaleDrop, state.State{
					WorkDir:  "data",
					UUID:     "11111111-1111-4111-8111-111111111111",
					Complete: true,
				}))
			},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"11111111-1111-4111-8111-111111111111","seq":"40"}`},
				"rev-parse --git-dir":                                           {out: gitDirStaleDrop},
				"add --all":                                                     {out: ""},
				"reset -- data":                                                 {out: ""},
				"commit --allow-empty -m *":                                     {out: "[main a1b2c3d] revision"},
				"push --force-with-lease origin refs/heads/main":                {err: &command.Error{Stderr: "stale info", ExitCode: 1, Category: errcode.ErrGitExec}},
				"config --local --get-all remote.origin.fetch":                  {out: git.WildcardFetchRefspec},
				"fetch --all --prune":                                           {out: ""},
				"log -n 1 --format=%s refs/remotes/origin/main --":              {out: `{"uuid":"22222222-2222-4222-8222-222222222222","seq":"80"}`},
				"reset --hard refs/remotes/origin/main --":                      {out: "HEAD is now at 2222222"},
			},
			mockStorage:  &storage.MockManager{},
			expectedCode: errcode.ExitSuccess,
			checkExecuted: func(t *testing.T, executed []string, storageCalls []string) {
				assert.Contains(t, executed, "fetch --all --prune")
				assert.Contains(t, executed, "reset --hard refs/remotes/origin/main --")
			},
			checkStderr: func(t *testing.T, stderr string) {
				assert.Contains(t, stderr, "[git-drev] Newer revision found, dropping older (hard reset)\n")
				assert.NotContains(t, stderr, "[git-drev] Pushed revision metadata to 'origin/main'")
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			if tt.setupFS != nil {
				tt.setupFS(t, tempDir)
			}
			var stdout, stderr bytes.Buffer
			gitRunner := &mockGitRunner{responses: tt.mockGit}
			app := cli.NewApp(&stdout, &stderr, gitRunner)
			app.WorkingDir = tempDir
			if tt.mockStorage != nil {
				app.Storage = tt.mockStorage
			}
			if tt.mockHooks != nil {
				app.Hooks = tt.mockHooks
			}
			app.RootCmd.SetArgs(tt.args)

			err := app.Execute(context.Background())
			if tt.expectedCode == errcode.ExitSuccess {
				require.NoError(t, err)
				if tt.checkExecuted != nil {
					var storageCalls []string
					if tt.mockStorage != nil {
						storageCalls = tt.mockStorage.Calls
					}
					tt.checkExecuted(t, gitRunner.executed, storageCalls)
				}
				if tt.checkStderr != nil {
					tt.checkStderr(t, stderr.String())
				}
			} else {
				require.Error(t, err)
				var appErr *errcode.AppError
				require.True(t, errors.As(err, &appErr), "expected *errcode.AppError, got %T: %v", err, err)
				assert.Equal(t, tt.expectedCode, errcode.ExitCode(appErr))
				if tt.errSubstr != "" {
					assert.Contains(t, appErr.Error(), tt.errSubstr)
				}
			}
		})
	}
}

type watchBuffer struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	notify chan struct{}
}

func newWatchBuffer() *watchBuffer {
	return &watchBuffer{
		notify: make(chan struct{}, 1),
	}
}

func (w *watchBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	w.mu.Unlock()
	select {
	case w.notify <- struct{}{}:
	default:
	}
	return n, err
}

func (w *watchBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *watchBuffer) WaitFor(substr string, timeout time.Duration) bool {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		if strings.Contains(w.String(), substr) {
			return true
		}
		select {
		case <-w.notify:
		case <-deadline.C:
			return strings.Contains(w.String(), substr)
		}
	}
}

func TestPutCommand_TTYBaselineSpinnerFormatsShortUUIDWithEllipsis(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	gitDir := filepath.Join(tempDir, ".git")
	dataDir := filepath.Join(tempDir, "data")
	require.NoError(t, os.MkdirAll(dataDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, "file.txt"), []byte("hello"), 0o644))
	require.NoError(t, state.Save(gitDir, state.State{
		WorkDir:  "data",
		UUID:     "1afec2ea-4b75-49ff-bf02-c303eb6c6033",
		Complete: true,
	}))

	cfg := &domain.ProjectConfig{
		WorkDir: "data",
		Remote: domain.RemoteConfig{
			Host: "backup.example.com",
			Path: "/storage/myrepo",
		},
	}

	gitRunner := &mockGitRunner{
		responses: map[string]mockGitResponse{
			"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
			"symbolic-ref --quiet --short HEAD":                             {out: "main"},
			"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"1afec2ea-4b75-49ff-bf02-c303eb6c6033","seq":"50"}`},
			"rev-parse --git-dir":                                           {out: ".git"},
			"add --all":                                                     {out: ""},
			"reset -- data":                                                 {out: ""},
			"commit --allow-empty -m *":                                     {out: "[main 84bb88d] revision"},
			"rev-parse --verify --quiet HEAD^{commit}":                      {out: "84bb88d1234567890abcdef1234567890abcdef1"},
			"push --force-with-lease origin refs/heads/main":                {out: "Everything up-to-date"},
		},
	}
	insp := git.NewInspector(gitRunner)
	ops := git.NewOperations(gitRunner)

	stderr := newWatchBuffer()
	logger := term.New(term.Options{
		Stderr:      stderr,
		IsTTY:       true,
		NoColorFlag: true,
		WidthFunc:   func() (int, bool) { return 120, true },
	})

	stor := &storage.MockManager{
		CloneBaselineFn: func(ctx context.Context, host, basePath, srcUUID, dstUUID string) error {
			assert.True(t, stderr.WaitFor("Cloning baseline revision '1afec2ea-4b75...' on host 'backup.example.com' (", 2*time.Second),
				"expected baseline clone spinner with ellipsized two-segment UUID and no trailing ellipsis, got: %s", stderr.String())
			return nil
		},
	}

	var stdout bytes.Buffer
	_, err := cli.RunPut(context.Background(), insp, ops, stor, nil, cfg, logger, &stdout, stderr, cli.PutOptions{
		Sequence:  "100",
		CallerDir: tempDir,
	})
	require.NoError(t, err)
	assert.Contains(t, stderr.String(), "[git-drev] Committed revision metadata '84bb88d'")
}

func TestPutCommand_PreflightGuardsAndStateUpdates(t *testing.T) {
	t.Parallel()

	u1 := "11111111-1111-4111-8111-111111111111"
	u2 := "22222222-2222-4222-8222-222222222222"
	sha1 := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sha2 := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

	setupRepo := func(t *testing.T) (string, string) {
		t.Helper()
		repoRoot := t.TempDir()
		gitDir := filepath.Join(repoRoot, ".git")
		require.NoError(t, os.MkdirAll(gitDir, 0o755))
		dataDir := filepath.Join(repoRoot, "data")
		require.NoError(t, os.MkdirAll(dataDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dataDir, "file.txt"), []byte("payload"), 0o644))
		cfgContent := `
workdir: data
remote:
  host: backup.example.com
  path: /storage/myrepo
`
		require.NoError(t, os.WriteFile(filepath.Join(repoRoot, ".git-drev.yaml"), []byte(cfgContent), 0o644))
		return repoRoot, gitDir
	}

	t.Run("local workdir guard failure modes", func(t *testing.T) {
		tests := []struct {
			name       string
			setupState func(t *testing.T, gitDir string)
			errSubstr  string
			hintSubstr string
		}{
			{
				name: "corrupted state.json fails with ErrGitState",
				setupState: func(t *testing.T, gitDir string) {
					statePath := state.Path(gitDir)
					require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o755))
					require.NoError(t, os.WriteFile(statePath, []byte(`{corrupt`), 0o644))
				},
				errSubstr:  "Local workdir 'data' revision state is corrupted or unreadable",
				hintSubstr: `Run "git-drev get" to refresh workdir, or pass "--force" to upload anyway.`,
			},
			{
				name: "incomplete state fails with ErrGitState",
				setupState: func(t *testing.T, gitDir string) {
					require.NoError(t, state.Save(gitDir, state.State{
						WorkDir:  "data",
						UUID:     u1,
						Complete: false,
					}))
				},
				errSubstr:  "Local workdir 'data' has an incomplete download for revision '11111111-1111...'",
				hintSubstr: `Run "git-drev get" to finish downloading, or pass "--force" to upload anyway.`,
			},
			{
				name: "UUID mismatch fails with ErrGitState",
				setupState: func(t *testing.T, gitDir string) {
					require.NoError(t, state.Save(gitDir, state.State{
						WorkDir:  "data",
						UUID:     u2,
						Complete: true,
					}))
				},
				errSubstr:  "Local workdir 'data' is based on revision '22222222-2222...', but HEAD is '11111111-1111...'",
				hintSubstr: `Run "git-drev get" to download HEAD first, or pass "--force" to upload anyway.`,
			},
			{
				name: "workdir config mismatch fails with ErrGitState",
				setupState: func(t *testing.T, gitDir string) {
					require.NoError(t, state.Save(gitDir, state.State{
						WorkDir:  "other-data",
						UUID:     u1,
						Complete: true,
					}))
				},
				errSubstr:  "Local workdir 'data' has not been downloaded for HEAD revision '11111111-1111...'",
				hintSubstr: `Run "git-drev get" to download HEAD first, or pass "--force" to upload anyway.`,
			},
		}

		for _, tt := range tests {
			tt := tt
			t.Run(tt.name, func(t *testing.T) {
				repoRoot, gitDir := setupRepo(t)
				if tt.setupState != nil {
					tt.setupState(t, gitDir)
				}
				var stdout, stderr bytes.Buffer
				gitRunner := &mockGitRunner{
					responses: map[string]mockGitResponse{
						"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
						"symbolic-ref --quiet --short HEAD":                             {out: "main"},
						"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
						"rev-parse --git-dir":                                           {out: ".git"},
					},
				}
				stor := &storage.MockManager{
					CloneBaselineFn: func(ctx context.Context, host, basePath, srcUUID, dstUUID string) error {
						t.Fatal("CloneBaseline must not be called when workdir preflight fails")
						return nil
					},
					UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
						t.Fatal("Upload must not be called when workdir preflight fails")
						return nil
					},
				}
				app := cli.NewApp(&stdout, &stderr, gitRunner)
				app.WorkingDir = repoRoot
				app.Storage = stor
				app.RootCmd.SetArgs([]string{"put"})

				err := app.Execute(context.Background())
				require.Error(t, err)
				var appErr *errcode.AppError
				require.True(t, errors.As(err, &appErr))
				assert.Equal(t, errcode.ExitGitState, errcode.ExitCode(appErr))
				assert.Contains(t, appErr.Error(), tt.errSubstr)
				assert.Contains(t, appErr.Hint, tt.hintSubstr)
				assert.Empty(t, stor.Calls)
			})
		}
	})

	t.Run("missing state.json allows interactive put and bootstraps state", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: ".git"},
				"ls-remote --exit-code --heads origin refs/heads/main":          {out: sha1 + "\trefs/heads/main\n"},
				"rev-parse --verify --quiet HEAD^{commit}":                      {out: sha1},
				"add --all":                 {out: ""},
				"reset -- data":             {out: ""},
				"commit --allow-empty -m *": {out: "[main b1b2c3d] revision"},
				"push --force-with-lease origin refs/heads/main": {out: "ok"},
			},
		}
		var uploadedUUID string
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = repoRoot
		app.Storage = &storage.MockManager{
			UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
				uploadedUUID = req.UUID
				return nil
			},
		}
		app.RootCmd.SetArgs([]string{"put"})

		require.NoError(t, app.Execute(context.Background()))
		st, err := state.Load(gitDir)
		require.NoError(t, err)
		assert.True(t, st.Complete)
		assert.Equal(t, uploadedUUID, st.UUID)
	})

	t.Run("unborn HEAD skips workdir guard and updates state on push", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {err: &command.Error{ExitCode: 128, Category: errcode.ErrGitExec}},
				"rev-parse --git-dir":                                           {out: ".git"},
				"ls-remote --exit-code --heads origin refs/heads/main":          {err: &command.Error{ExitCode: 2, Category: errcode.ErrGitExec}},
				"add --all":                 {out: ""},
				"reset -- data":             {out: ""},
				"commit --allow-empty -m *": {out: "[main a1b2c3d] revision"},
				"rev-parse --verify --quiet HEAD^{commit}":       {out: sha1},
				"push --force-with-lease origin refs/heads/main": {out: "ok"},
			},
		}
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = repoRoot
		app.Storage = &storage.MockManager{}
		app.RootCmd.SetArgs([]string{"put"})

		require.NoError(t, app.Execute(context.Background()))
		st, err := state.Load(gitDir)
		require.NoError(t, err)
		assert.True(t, st.Complete)
		assert.Equal(t, "data", st.WorkDir)
		assert.NotEqual(t, domain.ZeroUUID, st.UUID)
	})

	t.Run("remote-ahead preflight guard and network handling", func(t *testing.T) {
		t.Run("blocks when origin/<branch> moved ahead without -s", func(t *testing.T) {
			repoRoot, gitDir := setupRepo(t)
			require.NoError(t, state.Save(gitDir, state.State{
				WorkDir:  "data",
				UUID:     u1,
				Complete: true,
			}))
			var stdout, stderr bytes.Buffer
			gitRunner := &mockGitRunner{
				responses: map[string]mockGitResponse{
					"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
					"symbolic-ref --quiet --short HEAD":                             {out: "main"},
					"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
					"rev-parse --git-dir":                                           {out: ".git"},
					"ls-remote --exit-code --heads origin refs/heads/main":          {out: sha2 + "\trefs/heads/main\n"},
					"rev-parse --verify --quiet HEAD^{commit}":                      {out: sha1},
				},
			}
			stor := &storage.MockManager{}
			app := cli.NewApp(&stdout, &stderr, gitRunner)
			app.WorkingDir = repoRoot
			app.Storage = stor
			app.RootCmd.SetArgs([]string{"put"})

			err := app.Execute(context.Background())
			require.Error(t, err)
			var appErr *errcode.AppError
			require.True(t, errors.As(err, &appErr))
			assert.Equal(t, errcode.ExitGitState, errcode.ExitCode(appErr))
			assert.Contains(t, appErr.Error(), "Remote branch 'origin/main' has moved ahead of local HEAD")
			assert.Contains(t, appErr.Hint, `Run "git-drev get --latest" to update to origin/main, or pass "--force" to upload anyway.`)
			assert.Empty(t, stor.Calls)
		})

		t.Run("propagates ls-remote error as ErrGitExec", func(t *testing.T) {
			repoRoot, gitDir := setupRepo(t)
			require.NoError(t, state.Save(gitDir, state.State{
				WorkDir:  "data",
				UUID:     u1,
				Complete: true,
			}))
			var stdout, stderr bytes.Buffer
			gitRunner := &mockGitRunner{
				responses: map[string]mockGitResponse{
					"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
					"symbolic-ref --quiet --short HEAD":                             {out: "main"},
					"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
					"rev-parse --git-dir":                                           {out: ".git"},
					"ls-remote --exit-code --heads origin refs/heads/main":          {err: &command.Error{ExitCode: 128, Category: errcode.ErrGitExec, Stderr: "fatal: could not read from remote"}},
				},
			}
			app := cli.NewApp(&stdout, &stderr, gitRunner)
			app.WorkingDir = repoRoot
			app.Storage = &storage.MockManager{}
			app.RootCmd.SetArgs([]string{"put"})

			err := app.Execute(context.Background())
			require.Error(t, err)
			assert.Equal(t, errcode.ExitGitExec, errcode.ExitCode(err))
		})

		t.Run("succeeds when remote hash matches HEAD and updates state to new UUID", func(t *testing.T) {
			repoRoot, gitDir := setupRepo(t)
			require.NoError(t, state.Save(gitDir, state.State{
				WorkDir:  "data",
				UUID:     u1,
				Complete: true,
			}))
			var stdout, stderr bytes.Buffer
			gitRunner := &mockGitRunner{
				responses: map[string]mockGitResponse{
					"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
					"symbolic-ref --quiet --short HEAD":                             {out: "main"},
					"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
					"rev-parse --git-dir":                                           {out: ".git"},
					"ls-remote --exit-code --heads origin refs/heads/main":          {out: sha1 + "\trefs/heads/main\n"},
					"rev-parse --verify --quiet HEAD^{commit}":                      {out: sha1},
					"add --all":                 {out: ""},
					"reset -- data":             {out: ""},
					"commit --allow-empty -m *": {out: "[main b1b2c3d] revision"},
					"push --force-with-lease origin refs/heads/main": {out: "ok"},
				},
			}
			var uploadedUUID string
			app := cli.NewApp(&stdout, &stderr, gitRunner)
			app.WorkingDir = repoRoot
			app.Storage = &storage.MockManager{
				UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
					uploadedUUID = req.UUID
					return nil
				},
			}
			app.RootCmd.SetArgs([]string{"put"})

			require.NoError(t, app.Execute(context.Background()))
			st, err := state.Load(gitDir)
			require.NoError(t, err)
			assert.True(t, st.Complete)
			assert.Equal(t, uploadedUUID, st.UUID)
			assert.NotEqual(t, u1, st.UUID)
		})
	})

	t.Run("force flag bypasses both local workdir and remote-ahead guards", func(t *testing.T) {
		for _, flag := range []string{"--force", "-f"} {
			flag := flag
			t.Run(flag, func(t *testing.T) {
				repoRoot, gitDir := setupRepo(t)
				require.NoError(t, state.Save(gitDir, state.State{
					WorkDir:  "data",
					UUID:     u2,
					Complete: false,
				}))
				var stdout, stderr bytes.Buffer
				gitRunner := &mockGitRunner{
					responses: map[string]mockGitResponse{
						"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
						"symbolic-ref --quiet --short HEAD":                             {out: "main"},
						"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
						"rev-parse --git-dir":                                           {out: ".git"},
						"add --all":                                                     {out: ""},
						"reset -- data":                                                 {out: ""},
						"commit --allow-empty -m *":                                     {out: "[main c1c2c3d] revision"},
						"rev-parse --verify --quiet HEAD^{commit}":                      {out: sha1},
						"push --force-with-lease origin refs/heads/main":                {out: "ok"},
					},
				}
				var uploadedUUID string
				app := cli.NewApp(&stdout, &stderr, gitRunner)
				app.WorkingDir = repoRoot
				app.Storage = &storage.MockManager{
					UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
						uploadedUUID = req.UUID
						return nil
					},
				}
				app.RootCmd.SetArgs([]string{"put", flag})

				require.NoError(t, app.Execute(context.Background()))
				for _, cmd := range gitRunner.executed {
					assert.False(t, strings.HasPrefix(cmd, "ls-remote"), "ls-remote must be skipped with %s", flag)
				}
				st, err := state.Load(gitDir)
				require.NoError(t, err)
				assert.True(t, st.Complete)
				assert.Equal(t, uploadedUUID, st.UUID)
			})
		}
	})

	t.Run("explicit custom source_directory bypasses workdir guard and leaves state untouched", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		customDir := filepath.Join(repoRoot, "custom-src")
		require.NoError(t, os.MkdirAll(customDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(customDir, "a.txt"), []byte("a"), 0o644))
		require.NoError(t, state.Save(gitDir, state.State{
			WorkDir:  "data",
			UUID:     u2,
			Complete: true,
		}))

		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
				"ls-remote --exit-code --heads origin refs/heads/main":          {out: sha1 + "\trefs/heads/main\n"},
				"rev-parse --verify --quiet HEAD^{commit}":                      {out: sha1},
				"add --all":                 {out: ""},
				"reset -- data":             {out: ""},
				"commit --allow-empty -m *": {out: "[main c1c2c3d] revision"},
				"push --force-with-lease origin refs/heads/main": {out: "ok"},
			},
		}
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = repoRoot
		app.Storage = &storage.MockManager{}
		app.RootCmd.SetArgs([]string{"put", customDir})

		require.NoError(t, app.Execute(context.Background()))
		st, err := state.Load(gitDir)
		require.NoError(t, err)
		assert.Equal(t, u2, st.UUID, "custom source directory put must leave state.json unchanged")
	})

	t.Run("explicit path resolving to configured workdir via GIT_PREFIX enforces guard and updates state", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		subDir := filepath.Join(repoRoot, "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o755))

		// Seed mismatched state (u2 while HEAD is u1) to verify relative path enforces Guard 1
		require.NoError(t, state.Save(gitDir, state.State{
			WorkDir:  "data",
			UUID:     u2,
			Complete: true,
		}))

		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\nsub/\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: ".git"},
			},
		}
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = subDir
		app.Storage = &storage.MockManager{}
		app.RootCmd.SetArgs([]string{"put", "../data/"})

		err := app.Execute(context.Background())
		require.Error(t, err)
		assert.Equal(t, errcode.ExitGitState, errcode.ExitCode(err))
		assert.Contains(t, err.Error(), "is based on revision")

		// Seed matching state and verify relative path updates state on success
		require.NoError(t, state.Save(gitDir, state.State{
			WorkDir:  "data",
			UUID:     u1,
			Complete: true,
		}))
		stdout.Reset()
		stderr.Reset()
		gitRunner2 := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\nsub/\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: ".git"},
				"ls-remote --exit-code --heads origin refs/heads/main":          {out: sha1 + "\trefs/heads/main\n"},
				"rev-parse --verify --quiet HEAD^{commit}":                      {out: sha1},
				"add --all":                 {out: ""},
				"reset -- data":             {out: ""},
				"commit --allow-empty -m *": {out: "[main c1c2c3d] revision"},
				"push --force-with-lease origin refs/heads/main": {out: "ok"},
			},
		}
		var uploadedUUID string
		app2 := cli.NewApp(&stdout, &stderr, gitRunner2)
		app2.WorkingDir = subDir
		app2.Storage = &storage.MockManager{
			UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
				uploadedUUID = req.UUID
				return nil
			},
		}
		app2.RootCmd.SetArgs([]string{"put", "../data/"})
		require.NoError(t, app2.Execute(context.Background()))

		st, loadErr := state.Load(gitDir)
		require.NoError(t, loadErr)
		assert.Equal(t, uploadedUUID, st.UUID)
	})

	t.Run("explicit -s bypasses both workdir and remote-ahead guards and leaves state unchanged on DroppedOlder", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		require.NoError(t, state.Save(gitDir, state.State{
			WorkDir:  "data",
			UUID:     u2,
			Complete: false,
		}))

		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"40"}`},
				"rev-parse --git-dir":                                           {out: ".git"},
				"add --all":                                                     {out: ""},
				"reset -- data":                                                 {out: ""},
				"commit --allow-empty -m *":                                     {out: "[main a1b2c3d] revision"},
				"rev-parse --verify --quiet HEAD^{commit}":                      {out: sha1},
				"push --force-with-lease origin refs/heads/main":                {err: &command.Error{Stderr: "stale info", ExitCode: 1, Category: errcode.ErrGitExec}},
				"config --local --get-all remote.origin.fetch":                  {out: git.WildcardFetchRefspec},
				"fetch --all --prune":                                           {out: ""},
				"log -n 1 --format=%s refs/remotes/origin/main --":              {out: `{"uuid":"` + u2 + `","seq":"80"}`},
				"reset --hard refs/remotes/origin/main --":                      {out: "HEAD is now at 2222222"},
			},
		}
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = repoRoot
		app.Storage = &storage.MockManager{}
		app.RootCmd.SetArgs([]string{"put", "-s", "50"})

		require.NoError(t, app.Execute(context.Background()))
		for _, cmd := range gitRunner.executed {
			assert.False(t, strings.HasPrefix(cmd, "ls-remote"), "ls-remote must not run when -s is passed")
		}
		st, err := state.Load(gitDir)
		require.NoError(t, err)
		assert.Equal(t, u2, st.UUID, "DroppedOlder must leave state.json unchanged")
		assert.False(t, st.Complete)
	})

	t.Run("explicit -s with missing state.json succeeds and writes state.json", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + u1 + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: ".git"},
				"add --all":                                                     {out: ""},
				"reset -- data":                                                 {out: ""},
				"commit --allow-empty -m *":                                     {out: "[main b1b2c3d] revision"},
				"rev-parse --verify --quiet HEAD^{commit}":                      {out: sha1},
				"push --force-with-lease origin refs/heads/main":                {out: "ok"},
			},
		}
		var uploadedUUID string
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = repoRoot
		app.Storage = &storage.MockManager{
			UploadFn: func(ctx context.Context, req storage.TransferRequest) error {
				uploadedUUID = req.UUID
				return nil
			},
		}
		app.RootCmd.SetArgs([]string{"put", "-s", "20"})

		require.NoError(t, app.Execute(context.Background()))
		for _, cmd := range gitRunner.executed {
			assert.False(t, strings.HasPrefix(cmd, "ls-remote"), "ls-remote must not run when -s is passed")
		}
		st, err := state.Load(gitDir)
		require.NoError(t, err)
		assert.True(t, st.Complete)
		assert.Equal(t, uploadedUUID, st.UUID)
	})
}
