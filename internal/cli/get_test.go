package cli_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bvarnai/git-drev/internal/cli"
	"github.com/bvarnai/git-drev/internal/command"
	"github.com/bvarnai/git-drev/internal/errcode"
	"github.com/bvarnai/git-drev/internal/git"
	"github.com/bvarnai/git-drev/internal/state"
	"github.com/bvarnai/git-drev/internal/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetCommand_UnitTable(t *testing.T) {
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

	validUUID := "550e8400-e29b-41d4-a716-446655440000"
	gitDirSuccess := filepath.Join(t.TempDir(), ".git")
	gitDirVerbose := filepath.Join(t.TempDir(), ".git")
	gitDirLatest := filepath.Join(t.TempDir(), ".git")

	tests := []struct {
		name          string
		args          []string
		mockGit       map[string]mockGitResponse
		mockStorage   *storage.MockManager
		expectedCode  int
		errSubstr     string
		checkExecuted func(t *testing.T, executed []string, storageCalls []string)
		checkStderr   func(t *testing.T, stderr string)
	}{
		{
			name:         "excess arguments returns usage error",
			args:         []string{"get", "dir1", "dir2"},
			expectedCode: errcode.ExitUsage,
			errSubstr:    "Too many arguments",
		},
		{
			name: "latest flag with detached HEAD returns ExitGitState/ErrDetachedHead",
			args: []string{"get", "-l"},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {err: &command.Error{ExitCode: 1, Category: errcode.ErrGitExec}},
			},
			expectedCode: errcode.ExitGitState,
			errSubstr:    "Cannot update detached HEAD to latest",
		},
		{
			name: "marker commit on branch returns ErrGitState",
			args: []string{"get"},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"00000000-0000-0000-0000-000000000000","marker":"true"}`},
			},
			expectedCode: errcode.ExitGitState,
			errSubstr:    "No revision committed yet on this branch",
		},
		{
			name: "remote revision not found returns ExitRemoteNotFound",
			args: []string{"get"},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + validUUID + `","seq":"10"}`},
			},
			mockStorage: &storage.MockManager{
				HasRevisionFn: func(ctx context.Context, host, basePath, uuid string) (bool, error) {
					return false, nil
				},
			},
			expectedCode: errcode.ExitRemoteNotFound,
			errSubstr:    "Unable to find revision '" + validUUID + "' on host 'backup.example.com'",
		},
		{
			name: "successful get synchronizes target directory",
			args: []string{"get"},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + validUUID + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: gitDirSuccess},
			},
			mockStorage: &storage.MockManager{
				HasRevisionFn: func(ctx context.Context, host, basePath, uuid string) (bool, error) {
					return true, nil
				},
				DownloadFn: func(ctx context.Context, req storage.TransferRequest) error {
					assert.Equal(t, "backup.example.com", req.Host)
					assert.Equal(t, "/storage/myrepo", req.BasePath)
					assert.Equal(t, validUUID, req.UUID)
					assert.True(t, filepath.IsAbs(req.LocalDir))
					return nil
				},
			},
			expectedCode: errcode.ExitSuccess,
			checkExecuted: func(t *testing.T, executed []string, storageCalls []string) {
				assert.Contains(t, storageCalls, "HasRevision backup.example.com /storage/myrepo "+validUUID)
				assert.Contains(t, storageCalls, "Download backup.example.com /storage/myrepo "+validUUID)
			},
			checkStderr: func(t *testing.T, stderr string) {
				assert.Contains(t, stderr, "[git-drev] Downloading directory revision '550e8400-e29b...' from host 'backup.example.com'\n")
				assert.Contains(t, stderr, "[git-drev] Downloaded directory revision '550e8400-e29b...' from host 'backup.example.com'\n")
			},
		},
		{
			name: "verbose get logs short UUID with ellipsis",
			args: []string{"get", "-v"},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + validUUID + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: gitDirVerbose},
			},
			mockStorage: &storage.MockManager{
				HasRevisionFn: func(ctx context.Context, host, basePath, uuid string) (bool, error) {
					return true, nil
				},
			},
			expectedCode: errcode.ExitSuccess,
			checkStderr: func(t *testing.T, stderr string) {
				assert.Contains(t, stderr, "[git-drev] Downloading directory revision '550e8400-e29b...' from host 'backup.example.com'\n")
				assert.Contains(t, stderr, "[git-drev] Downloaded directory revision '550e8400-e29b...' from host 'backup.example.com'\n")
			},
		},
		{
			name: "successful get with --latest updates branch first",
			args: []string{"get", "--latest"},
			mockGit: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + tempDir + "\n"},
				"symbolic-ref --quiet --short HEAD":                             {out: "main"},
				"config --local --get-all remote.origin.fetch":                  {out: git.WildcardFetchRefspec},
				"fetch --all --prune":                                           {out: ""},
				"show-ref --verify --quiet refs/remotes/origin/main":            {out: ""},
				"reset --hard refs/remotes/origin/main --":                      {out: "HEAD is now at 1234567"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + validUUID + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: gitDirLatest},
			},
			mockStorage: &storage.MockManager{
				HasRevisionFn: func(ctx context.Context, host, basePath, uuid string) (bool, error) {
					return true, nil
				},
			},
			expectedCode: errcode.ExitSuccess,
			checkExecuted: func(t *testing.T, executed []string, storageCalls []string) {
				assert.Contains(t, executed, "fetch --all --prune")
				assert.Contains(t, executed, "reset --hard refs/remotes/origin/main --")
			},
			checkStderr: func(t *testing.T, stderr string) {
				assert.NotContains(t, stderr, "[git-drev] Updating branch 'main' to 'origin/main' before getting revision")
				assert.Contains(t, stderr, "[git-drev] Updated branch 'main' to 'origin/main'\n")
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			gitRunner := &mockGitRunner{responses: tt.mockGit}
			app := cli.NewApp(&stdout, &stderr, gitRunner)
			app.WorkingDir = tempDir
			if tt.mockStorage != nil {
				app.Storage = tt.mockStorage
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

func TestGetCommand_StateLifecycle(t *testing.T) {
	t.Parallel()

	validUUID := "550e8400-e29b-41d4-a716-446655440000"

	setupRepo := func(t *testing.T) (string, string) {
		t.Helper()
		repoRoot := t.TempDir()
		gitDir := filepath.Join(repoRoot, ".git")
		require.NoError(t, os.MkdirAll(gitDir, 0o755))
		cfgContent := `
workdir: data
remote:
  host: backup.example.com
  path: /storage/myrepo
`
		require.NoError(t, os.WriteFile(filepath.Join(repoRoot, ".git-drev.yaml"), []byte(cfgContent), 0o644))
		return repoRoot, gitDir
	}

	t.Run("writes incomplete before download and synced after download", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + validUUID + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: ".git"},
			},
		}
		var completeDuringDownload bool
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = repoRoot
		app.Storage = &storage.MockManager{
			HasRevisionFn: func(ctx context.Context, host, basePath, uuid string) (bool, error) {
				return true, nil
			},
			DownloadFn: func(ctx context.Context, req storage.TransferRequest) error {
				st, err := state.Load(gitDir)
				require.NoError(t, err)
				completeDuringDownload = st.Complete
				assert.Equal(t, validUUID, st.UUID)
				assert.Equal(t, "data", st.WorkDir)
				return nil
			},
		}
		app.RootCmd.SetArgs([]string{"get"})

		require.NoError(t, app.Execute(context.Background()))
		assert.False(t, completeDuringDownload)

		st, err := state.Load(gitDir)
		require.NoError(t, err)
		assert.True(t, st.Complete)
		assert.Equal(t, validUUID, st.UUID)
		assert.Equal(t, "data", st.WorkDir)
	})

	t.Run("failed download leaves state as incomplete", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + validUUID + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: ".git"},
			},
		}
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = repoRoot
		app.Storage = &storage.MockManager{
			HasRevisionFn: func(ctx context.Context, host, basePath, uuid string) (bool, error) {
				return true, nil
			},
			DownloadFn: func(ctx context.Context, req storage.TransferRequest) error {
				return errcode.NewError(errcode.ErrTransport, "rsync aborted")
			},
		}
		app.RootCmd.SetArgs([]string{"get"})

		err := app.Execute(context.Background())
		require.Error(t, err)
		assert.ErrorIs(t, err, errcode.ErrTransport)

		st, loadErr := state.Load(gitDir)
		require.NoError(t, loadErr)
		assert.False(t, st.Complete)
		assert.Equal(t, validUUID, st.UUID)
	})

	t.Run("custom target directory does not create or modify state", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		customDir := filepath.Join(repoRoot, "custom-out")
		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\n"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + validUUID + `","seq":"10"}`},
			},
		}
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = repoRoot
		app.Storage = &storage.MockManager{
			HasRevisionFn: func(ctx context.Context, host, basePath, uuid string) (bool, error) {
				return true, nil
			},
		}
		app.RootCmd.SetArgs([]string{"get", customDir})

		require.NoError(t, app.Execute(context.Background()))
		_, err := state.Load(gitDir)
		assert.ErrorIs(t, err, state.ErrNotFound)
	})

	t.Run("explicit relative path resolving to configured workdir via GIT_PREFIX updates state", func(t *testing.T) {
		repoRoot, gitDir := setupRepo(t)
		subDir := filepath.Join(repoRoot, "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o755))

		var stdout, stderr bytes.Buffer
		gitRunner := &mockGitRunner{
			responses: map[string]mockGitResponse{
				"rev-parse --is-inside-work-tree --show-toplevel --show-prefix": {out: "true\n" + repoRoot + "\nsub/\n"},
				"log -n 1 --format=%s HEAD --":                                  {out: `{"uuid":"` + validUUID + `","seq":"10"}`},
				"rev-parse --git-dir":                                           {out: ".git"},
			},
		}
		app := cli.NewApp(&stdout, &stderr, gitRunner)
		app.WorkingDir = subDir
		app.Storage = &storage.MockManager{
			HasRevisionFn: func(ctx context.Context, host, basePath, uuid string) (bool, error) {
				return true, nil
			},
		}
		app.RootCmd.SetArgs([]string{"get", "../data/"})

		require.NoError(t, app.Execute(context.Background()))
		st, err := state.Load(gitDir)
		require.NoError(t, err)
		assert.True(t, st.Complete)
		assert.Equal(t, validUUID, st.UUID)
	})
}
