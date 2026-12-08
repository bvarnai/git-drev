package transport_test

import (
	"path/filepath"
	"testing"

	"github.com/bvarnai/git-drev/internal/errcode"
	"github.com/bvarnai/git-drev/internal/transport"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPOSIXEscape(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input string
		want  string
	}{
		{"", "''"},
		{"simple", "'simple'"},
		{"path/with/slashes", "'path/with/slashes'"},
		{"path with spaces", "'path with spaces'"},
		{"it's a path", "'it'\\''s a path'"},
		{`"double quotes"`, `'"double quotes"'`},
		{"$VAR; rm -rf /", "'$VAR; rm -rf /'"},
	}

	for _, tt := range tests {
		got := transport.POSIXEscape(tt.input)
		assert.Equal(t, tt.want, got, "POSIXEscape(%q)", tt.input)
	}
}

func TestTokenizeOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		input       string
		want        []string
		expectError bool
	}{
		{
			name:  "empty string returns nil",
			input: "",
			want:  nil,
		},
		{
			name:  "whitespace only returns nil",
			input: "   \t\n  ",
			want:  nil,
		},
		{
			name:  "simple tokens",
			input: "-v --stats --delete",
			want:  []string{"-v", "--stats", "--delete"},
		},
		{
			name:  "tokens with double quotes preserving spaces",
			input: `--exclude="*.tmp" --exclude="foo bar"`,
			want:  []string{`--exclude=*.tmp`, `--exclude=foo bar`},
		},
		{
			name:  "tokens with single quotes preserving globs and characters",
			input: `--filter='- *.log' --bwlimit=1000`,
			want:  []string{`--filter=- *.log`, `--bwlimit=1000`},
		},
		{
			name:        "unclosed double quote returns ErrUsage",
			input:       `--exclude="unclosed`,
			expectError: true,
		},
		{
			name:        "unclosed single quote returns ErrUsage",
			input:       `--exclude='unclosed`,
			expectError: true,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := transport.TokenizeOptions(tt.input)
			if tt.expectError {
				require.Error(t, err)
				assert.Equal(t, errcode.ExitUsage, errcode.ExitCode(err))
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			}
		})
	}
}

func TestBuildRsyncArgs(t *testing.T) {
	t.Parallel()

	t.Run("validation of required fields", func(t *testing.T) {
		_, err := transport.BuildRsyncArgs(transport.RsyncOptions{Host: "", RemotePath: "/path", LocalPath: "/local"})
		require.Error(t, err)
		assert.Equal(t, errcode.ExitConfig, errcode.ExitCode(err))

		_, err = transport.BuildRsyncArgs(transport.RsyncOptions{Host: "host", RemotePath: "", LocalPath: "/local"})
		require.Error(t, err)
		assert.Equal(t, errcode.ExitConfig, errcode.ExitCode(err))

		_, err = transport.BuildRsyncArgs(transport.RsyncOptions{Host: "host", RemotePath: "/path", LocalPath: ""})
		require.Error(t, err)
		assert.Equal(t, errcode.ExitUsage, errcode.ExitCode(err))
	})

	t.Run("Rsync upload argument construction", func(t *testing.T) {
		opts := transport.RsyncOptions{
			Host:       "backup.example.com",
			RemotePath: "/storage/repo/uuid/",
			LocalPath:  "/work/data/",
			IsUpload:   true,
			Verbose:    true,
			Stats:      true,
			ExtraArgs:  []string{`--exclude=*.tmp`, `--bwlimit=5000`},
		}
		args, err := transport.BuildRsyncArgs(opts)
		require.NoError(t, err)

		expected := []string{
			"-a",
			"--delete-during",
			"-e",
			"ssh -T",
			"-v",
			"--stats",
			`--exclude=*.tmp`,
			`--bwlimit=5000`,
			"/work/data/",
			"backup.example.com:/storage/repo/uuid/",
		}
		assert.Equal(t, expected, args)
	})

	t.Run("Rsync download argument construction with quiet", func(t *testing.T) {
		opts := transport.RsyncOptions{
			Host:       "backup.example.com",
			RemotePath: "/storage/repo/uuid/",
			LocalPath:  "/work/data/",
			IsUpload:   false,
			Quiet:      true,
		}
		args, err := transport.BuildRsyncArgs(opts)
		require.NoError(t, err)

		expected := []string{
			"-a",
			"--delete-during",
			"-e",
			"ssh -T",
			"-q",
			"backup.example.com:/storage/repo/uuid/",
			"/work/data/",
		}
		assert.Equal(t, expected, args)
	})
}

func TestBuildRsyncCommand(t *testing.T) {
	t.Parallel()

	t.Run("validation of required fields", func(t *testing.T) {
		_, _, err := transport.BuildRsyncCommand(transport.RsyncOptions{Host: "", RemotePath: "/path", LocalPath: "/local"}, "")
		require.Error(t, err)
		assert.Equal(t, errcode.ExitConfig, errcode.ExitCode(err))

		_, _, err = transport.BuildRsyncCommand(transport.RsyncOptions{Host: "host", RemotePath: "", LocalPath: "/local"}, "")
		require.Error(t, err)
		assert.Equal(t, errcode.ExitConfig, errcode.ExitCode(err))

		_, _, err = transport.BuildRsyncCommand(transport.RsyncOptions{Host: "host", RemotePath: "/path", LocalPath: ""}, "")
		require.Error(t, err)
		assert.Equal(t, errcode.ExitUsage, errcode.ExitCode(err))
	})

	tests := []struct {
		name        string
		opts        transport.RsyncOptions
		cwd         string
		wantWorkDir string
		wantArgs    []string
	}{
		{
			name: "POSIX absolute upload",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "/work/data/",
				IsUpload:   true,
			},
			cwd:         "/work",
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "/work/data/", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "POSIX absolute download",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "/work/data/",
				IsUpload:   false,
			},
			cwd:         "/work",
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "drs:/volume1/repo/uuid/", "/work/data/"},
		},
		{
			name: "POSIX absolute path containing colon after slash",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "/tmp/foo:bar/",
				IsUpload:   true,
			},
			cwd:         "/tmp",
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "/tmp/foo:bar/", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "POSIX relative path with colon before slash",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "foo:bar/",
				IsUpload:   true,
			},
			cwd:         "/work",
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./foo:bar/", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "POSIX single-letter relative path with colon before slash",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "a:b/",
				IsUpload:   true,
			},
			cwd:         "/work",
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./a:b/", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows drive path inside cwd for upload with mixed case and backslashes",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/storage_drs/data/tools-windows/f92d9b16/",
				LocalPath:  "c:/users/bvarnai/workspace/tools/data/",
				IsUpload:   true,
				Verbose:    true,
			},
			cwd:         `C:\Users\bvarnai\workspace\tools`,
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "-v", "./data/", "drs:/volume1/storage_drs/data/tools-windows/f92d9b16/"},
		},
		{
			name: "Windows drive path inside cwd for download with nested path and spaces",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/storage_drs/data/tools-windows/f92d9b16/",
				LocalPath:  "C:/Users/bvarnai/workspace/tools/sub/My Data/",
				IsUpload:   false,
			},
			cwd:         `C:\Users\bvarnai\workspace\tools\`,
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "drs:/volume1/storage_drs/data/tools-windows/f92d9b16/", "./sub/My Data/"},
		},
		{
			name: "Windows drive path equal to cwd with trailing slash",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "C:/Users/bvarnai/workspace/tools/",
				IsUpload:   true,
			},
			cwd:         `C:\Users\bvarnai\workspace\tools`,
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows drive path under drive root cwd",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "C:/data/",
				IsUpload:   true,
			},
			cwd:         `C:\`,
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./data/", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows drive path outside cwd sibling directory",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "C:/work/other-data/",
				IsUpload:   true,
			},
			cwd:         `C:\work\tools`,
			wantWorkDir: filepath.FromSlash("C:/work/other-data"),
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows drive path prefix-boundary trap",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "C:/work/tools-2/",
				IsUpload:   false,
			},
			cwd:         `C:\work\tools`,
			wantWorkDir: filepath.FromSlash("C:/work/tools-2"),
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "drs:/volume1/repo/uuid/", "./"},
		},
		{
			name: "Windows drive path cross-drive",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "D:/builds/out/",
				IsUpload:   true,
			},
			cwd:         `C:\work\tools`,
			wantWorkDir: filepath.FromSlash("D:/builds/out"),
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows drive path with empty cwd",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "C:/Users/bvarnai/workspace/tools/data/",
				IsUpload:   true,
			},
			cwd:         "",
			wantWorkDir: filepath.FromSlash("C:/Users/bvarnai/workspace/tools/data"),
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows drive root with different cwd",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "C:/",
				IsUpload:   true,
			},
			cwd:         `D:\work`,
			wantWorkDir: filepath.FromSlash("C:/"),
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows drive path without trailing slash outside cwd",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "C:/Users/me/data",
				IsUpload:   true,
			},
			cwd:         `D:\work`,
			wantWorkDir: filepath.FromSlash("C:/Users/me"),
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./data", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows top-level drive path without trailing slash outside cwd",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "C:/data",
				IsUpload:   true,
			},
			cwd:         `D:\work`,
			wantWorkDir: filepath.FromSlash("C:/"),
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "./data", "drs:/volume1/repo/uuid/"},
		},
		{
			name: "Windows UNC path",
			opts: transport.RsyncOptions{
				Host:       "drs",
				RemotePath: "/volume1/repo/uuid/",
				LocalPath:  "//server/share/data/",
				IsUpload:   true,
			},
			cwd:         `C:\work`,
			wantWorkDir: "",
			wantArgs:    []string{"-a", "--delete-during", "-e", "ssh -T", "//server/share/data/", "drs:/volume1/repo/uuid/"},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotDir, gotArgs, err := transport.BuildRsyncCommand(tt.opts, tt.cwd)
			require.NoError(t, err)
			assert.Equal(t, tt.wantWorkDir, gotDir)
			assert.Equal(t, tt.wantArgs, gotArgs)
		})
	}
}
