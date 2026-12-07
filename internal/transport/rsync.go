package transport

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/bvarnai/git-drev/internal/command"
	"github.com/bvarnai/git-drev/internal/errcode"
)

// ExecRsyncRunner executes rsync commands using system binaries.
type ExecRsyncRunner struct{}

// NewRsyncRunner creates a new ExecRsyncRunner.
func NewRsyncRunner() *ExecRsyncRunner {
	return &ExecRsyncRunner{}
}

// BuildRsyncArgs constructs sanitized, deterministic rsync command arguments.
func BuildRsyncArgs(opts RsyncOptions) ([]string, error) {
	_, args, err := BuildRsyncCommand(opts, "")
	return args, err
}

// BuildRsyncCommand constructs the working directory and sanitized, deterministic
// rsync command arguments, translating Windows drive-qualified local paths into
// relative paths (from cwd when inside cwd, or via workDir otherwise) so POSIX
// rsync ports do not misinterpret `<drive>:` as a remote host specification.
func BuildRsyncCommand(opts RsyncOptions, cwd string) (workDir string, args []string, err error) {
	if opts.Host == "" {
		return "", nil, errcode.NewError(errcode.ErrConfig, "Remote host is not configured")
	}
	if opts.RemotePath == "" {
		return "", nil, errcode.NewError(errcode.ErrConfig, "Remote path is not configured")
	}
	if opts.LocalPath == "" {
		return "", nil, errcode.NewError(errcode.ErrUsage, "Local path is not specified")
	}

	args = []string{
		"-a",
		"--delete-during",
		"-e",
		"ssh -T",
	}

	if opts.Verbose {
		args = append(args, "-v")
	}
	if opts.Quiet {
		args = append(args, "-q")
	}
	if opts.Stats {
		args = append(args, "--stats")
	}

	if len(opts.ExtraArgs) > 0 {
		args = append(args, opts.ExtraArgs...)
	}

	workDir, localArg := resolveRsyncLocalPath(opts.LocalPath, cwd)
	remoteSpec := fmt.Sprintf("%s:%s", opts.Host, opts.RemotePath)

	if opts.IsUpload {
		args = append(args, localArg, remoteSpec)
	} else {
		args = append(args, remoteSpec, localArg)
	}

	return workDir, args, nil
}

func isWindowsDrivePath(p string) bool {
	if len(p) < 3 {
		return false
	}
	drive := p[0]
	isASCIIAlpha := (drive >= 'a' && drive <= 'z') || (drive >= 'A' && drive <= 'Z')
	return isASCIIAlpha && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

func normalizeWindowsDrivePath(p string) (string, bool) {
	if !isWindowsDrivePath(p) {
		return "", false
	}
	slashed := strings.ReplaceAll(p, "\\", "/")
	rest := path.Clean(slashed[2:])
	if !strings.HasPrefix(rest, "/") {
		rest = "/" + rest
	}
	return slashed[:2] + rest, true
}

func hasColonBeforeSlash(p string) bool {
	colonIdx := strings.IndexByte(p, ':')
	if colonIdx < 0 {
		return false
	}
	slashIdx := strings.IndexByte(p, '/')
	return slashIdx < 0 || colonIdx < slashIdx
}

func resolveRsyncLocalPath(localPath, cwd string) (workDir, rsyncPath string) {
	if cleanLocal, ok := normalizeWindowsDrivePath(localPath); ok {
		trailingSlash := strings.HasSuffix(localPath, "/") || strings.HasSuffix(localPath, "\\")
		suffix := ""
		if trailingSlash {
			suffix = "/"
		}

		if cleanCwd, cwdOK := normalizeWindowsDrivePath(cwd); cwdOK {
			if strings.EqualFold(cleanLocal, cleanCwd) && trailingSlash {
				return "", "./"
			}
			if strings.HasSuffix(cleanCwd, "/") {
				if len(cleanLocal) > len(cleanCwd) && strings.EqualFold(cleanLocal[:len(cleanCwd)], cleanCwd) {
					return "", "./" + cleanLocal[len(cleanCwd):] + suffix
				}
			} else if len(cleanLocal) > len(cleanCwd) &&
				strings.EqualFold(cleanLocal[:len(cleanCwd)], cleanCwd) &&
				cleanLocal[len(cleanCwd)] == '/' {
				return "", "./" + cleanLocal[len(cleanCwd)+1:] + suffix
			}
		}

		if trailingSlash || strings.HasSuffix(cleanLocal, "/") {
			return filepath.FromSlash(cleanLocal), "./"
		}

		parentRest := path.Dir(cleanLocal[2:])
		base := path.Base(cleanLocal[2:])
		return filepath.FromSlash(cleanLocal[:2] + parentRest), "./" + base
	}

	if hasColonBeforeSlash(localPath) {
		return "", "./" + localPath
	}

	return "", localPath
}

// Sync executes rsync according to opts.
func (r *ExecRsyncRunner) Sync(ctx context.Context, opts RsyncOptions) error {
	cwd, _ := os.Getwd() // Empty fallback safely runs rsync from resolved workDir with "./".
	workDir, args, err := BuildRsyncCommand(opts, cwd)
	if err != nil {
		return err
	}

	var stdout io.Writer
	if opts.Verbose || opts.Stats {
		if opts.Stdout != nil {
			stdout = opts.Stdout
		} else {
			stdout = os.Stdout
		}
	}

	_, err = command.Run(ctx, command.Request{
		Name:     "rsync",
		Args:     args,
		Dir:      workDir,
		Stdout:   stdout,
		Stderr:   opts.Stderr,
		Category: errcode.ErrTransport,
	})
	return err
}
