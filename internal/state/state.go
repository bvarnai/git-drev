// Package state persists local workdir revision state under <git-dir>/drev/state.json.
// It depends only on the Go standard library and internal/errcode.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/bvarnai/git-drev/internal/errcode"
)

// CurrentVersion is the schema version of state.json.
const CurrentVersion = 1

var (
	// ErrNotFound indicates <git-dir>/drev/state.json does not exist.
	ErrNotFound = errors.New("workdir state not found")

	// ErrCorrupt indicates <git-dir>/drev/state.json is malformed or failed schema validation.
	ErrCorrupt = errors.New("workdir state is corrupted")

	uuidStrictRegex = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// State represents the persisted revision state of the configured workdir.
type State struct {
	Version   int    `json:"version"`
	WorkDir   string `json:"workdir"`
	UUID      string `json:"uuid"`
	Complete  bool   `json:"complete"`
	UpdatedAt string `json:"updated_at"`
}

// Path returns the canonical state file path inside gitDir.
func Path(gitDir string) string {
	return filepath.Join(gitDir, "drev", "state.json")
}

// NormalizeWorkDir normalizes a relative workdir path for cross-platform state comparison.
func NormalizeWorkDir(workDir string) string {
	trimmed := strings.TrimSpace(workDir)
	if trimmed == "" {
		return ""
	}
	slashed := strings.ReplaceAll(trimmed, `\`, "/")
	return path.Clean(slashed)
}

func isValidUUID(s string) bool {
	return uuidStrictRegex.MatchString(s)
}

// Load reads and validates <git-dir>/drev/state.json.
// Missing state files return ErrNotFound; invalid JSON or schema violations return ErrCorrupt.
func Load(gitDir string) (State, error) {
	statePath := Path(gitDir)
	data, err := os.ReadFile(statePath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return State{}, ErrNotFound
		}
		return State{}, fmt.Errorf("read workdir state: %w", err)
	}

	var raw struct {
		Version   int    `json:"version"`
		WorkDir   string `json:"workdir"`
		UUID      string `json:"uuid"`
		Complete  *bool  `json:"complete"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return State{}, fmt.Errorf("%w: invalid json: %v", ErrCorrupt, err)
	}

	if raw.Version != CurrentVersion {
		return State{}, fmt.Errorf("%w: unsupported version %d", ErrCorrupt, raw.Version)
	}

	workDir := NormalizeWorkDir(raw.WorkDir)
	if workDir == "" {
		return State{}, fmt.Errorf("%w: missing workdir", ErrCorrupt)
	}

	uuid := strings.ToLower(strings.TrimSpace(raw.UUID))
	if !isValidUUID(uuid) {
		return State{}, fmt.Errorf("%w: invalid uuid %q", ErrCorrupt, uuid)
	}

	if raw.Complete == nil {
		return State{}, fmt.Errorf("%w: missing complete field", ErrCorrupt)
	}

	return State{
		Version:   raw.Version,
		WorkDir:   workDir,
		UUID:      uuid,
		Complete:  *raw.Complete,
		UpdatedAt: raw.UpdatedAt,
	}, nil
}

// Save atomically writes st to <git-dir>/drev/state.json.
func Save(gitDir string, st State) error {
	st.Version = CurrentVersion
	st.WorkDir = NormalizeWorkDir(st.WorkDir)
	if st.WorkDir == "" {
		return errcode.NewError(errcode.ErrRuntime, "Invalid workdir state: workdir cannot be empty")
	}

	st.UUID = strings.ToLower(strings.TrimSpace(st.UUID))
	if !isValidUUID(st.UUID) {
		return errcode.NewError(errcode.ErrRuntime, "Invalid workdir state: invalid uuid %q", st.UUID)
	}

	if strings.TrimSpace(st.UpdatedAt) == "" {
		st.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}

	payload, err := json.Marshal(st)
	if err != nil {
		return errcode.WrapError(errcode.ErrRuntime, err, "Failed to marshal workdir state")
	}
	payload = append(payload, '\n')

	statePath := Path(gitDir)
	stateDir := filepath.Dir(statePath)
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return errcode.WrapError(errcode.ErrRuntime, err, "Failed to create state directory '%s'", stateDir)
	}

	tmpFile, err := os.CreateTemp(stateDir, "state-*.json.tmp")
	if err != nil {
		return errcode.WrapError(errcode.ErrRuntime, err, "Failed to create temporary state file")
	}
	tmpPath := tmpFile.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(payload); err != nil {
		_ = tmpFile.Close()
		return errcode.WrapError(errcode.ErrRuntime, err, "Failed to write temporary state file")
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return errcode.WrapError(errcode.ErrRuntime, err, "Failed to flush temporary state file")
	}
	if err := tmpFile.Close(); err != nil {
		return errcode.WrapError(errcode.ErrRuntime, err, "Failed to close temporary state file")
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return errcode.WrapError(errcode.ErrRuntime, err, "Failed to set permissions on state file")
	}
	if err := os.Rename(tmpPath, statePath); err != nil {
		return errcode.WrapError(errcode.ErrRuntime, err, "Failed to replace state file '%s'", statePath)
	}
	renamed = true
	return nil
}
