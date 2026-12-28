package state_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bvarnai/git-drev/internal/errcode"
	"github.com/bvarnai/git-drev/internal/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeWorkDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "whitespace only", in: "   \t ", want: ""},
		{name: "simple", in: "data", want: "data"},
		{name: "trailing slash", in: "data/", want: "data"},
		{name: "dot prefix", in: "./data/", want: "data"},
		{name: "backslashes", in: `nested\data\`, want: "nested/data"},
		{name: "dot itself", in: ".", want: "."},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, state.NormalizeWorkDir(tt.in))
		})
	}
}

func TestSaveAndLoad(t *testing.T) {
	t.Parallel()

	validUUID := "550E8400-E29B-41D4-A716-446655440000"
	wantUUID := strings.ToLower(validUUID)

	t.Run("missing state returns ErrNotFound", func(t *testing.T) {
		gitDir := t.TempDir()
		_, err := state.Load(gitDir)
		require.Error(t, err)
		assert.ErrorIs(t, err, state.ErrNotFound)
	})

	t.Run("round-trip complete false and true with schema and normalization", func(t *testing.T) {
		gitDir := t.TempDir()

		err := state.Save(gitDir, state.State{
			WorkDir:  "./data/",
			UUID:     validUUID,
			Complete: false,
		})
		require.NoError(t, err)

		got, err := state.Load(gitDir)
		require.NoError(t, err)
		assert.Equal(t, state.CurrentVersion, got.Version)
		assert.Equal(t, "data", got.WorkDir)
		assert.Equal(t, wantUUID, got.UUID)
		assert.False(t, got.Complete)
		_, parseErr := time.Parse(time.RFC3339, got.UpdatedAt)
		assert.NoError(t, parseErr)

		// Verify raw JSON schema keys
		raw, err := os.ReadFile(state.Path(gitDir))
		require.NoError(t, err)
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(raw, &decoded))
		assert.Equal(t, float64(1), decoded["version"])
		assert.Equal(t, "data", decoded["workdir"])
		assert.Equal(t, wantUUID, decoded["uuid"])
		assert.Equal(t, false, decoded["complete"])
		_, hasStatus := decoded["status"]
		assert.False(t, hasStatus)
		assert.NotEmpty(t, decoded["updated_at"])

		// Overwrite atomically with complete=true and new UUID
		secondUUID := "11111111-1111-4111-8111-111111111111"
		err = state.Save(gitDir, state.State{
			WorkDir:   "data",
			UUID:      secondUUID,
			Complete:  true,
			UpdatedAt: "2026-12-28T12:00:00Z",
		})
		require.NoError(t, err)

		got, err = state.Load(gitDir)
		require.NoError(t, err)
		assert.Equal(t, secondUUID, got.UUID)
		assert.True(t, got.Complete)
		assert.Equal(t, "2026-12-28T12:00:00Z", got.UpdatedAt)

		// Ensure no leftover .tmp files exist in <git-dir>/drev
		entries, err := os.ReadDir(filepath.Join(gitDir, "drev"))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "state.json", entries[0].Name())
	})
}

func TestLoadValidationErrors(t *testing.T) {
	t.Parallel()

	validUUID := "550e8400-e29b-41d4-a716-446655440000"

	tests := []struct {
		name    string
		content string
	}{
		{name: "malformed json", content: `{"version":1,`},
		{name: "empty file", content: ``},
		{name: "unsupported version", content: `{"version":2,"workdir":"data","uuid":"` + validUUID + `","complete":true}`},
		{name: "missing workdir", content: `{"version":1,"workdir":"","uuid":"` + validUUID + `","complete":true}`},
		{name: "invalid uuid", content: `{"version":1,"workdir":"data","uuid":"not-a-uuid","complete":true}`},
		{name: "missing complete field", content: `{"version":1,"workdir":"data","uuid":"` + validUUID + `"}`},
		{name: "non-boolean complete field", content: `{"version":1,"workdir":"data","uuid":"` + validUUID + `","complete":"yes"}`},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			gitDir := t.TempDir()
			statePath := state.Path(gitDir)
			require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o755))
			require.NoError(t, os.WriteFile(statePath, []byte(tt.content), 0o644))

			_, err := state.Load(gitDir)
			require.Error(t, err)
			assert.ErrorIs(t, err, state.ErrCorrupt)
		})
	}

	t.Run("state path is a directory", func(t *testing.T) {
		gitDir := t.TempDir()
		require.NoError(t, os.MkdirAll(state.Path(gitDir), 0o755))

		_, err := state.Load(gitDir)
		require.Error(t, err)
		assert.False(t, errors.Is(err, state.ErrNotFound))
	})
}

func TestSaveValidationErrors(t *testing.T) {
	t.Parallel()

	validUUID := "550e8400-e29b-41d4-a716-446655440000"

	tests := []struct {
		name string
		st   state.State
	}{
		{
			name: "empty workdir",
			st:   state.State{WorkDir: "", UUID: validUUID, Complete: true},
		},
		{
			name: "invalid uuid",
			st:   state.State{WorkDir: "data", UUID: "bad", Complete: true},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			gitDir := t.TempDir()
			err := state.Save(gitDir, tt.st)
			require.Error(t, err)
			assert.ErrorIs(t, err, errcode.ErrRuntime)
		})
	}
}
