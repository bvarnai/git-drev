package term_test

import (
	"bytes"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bvarnai/git-drev/internal/term"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (n int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestSpinner_NonTTY(t *testing.T) {
	var stderr bytes.Buffer
	logger := term.New(term.Options{
		Stderr: &stderr,
		IsTTY:  false,
		Quiet:  false,
	})

	sp := logger.StartSpinner("Connecting to server")
	sp.Update("Still connecting")
	sp.Stop()

	out := stderr.String()
	assert.Contains(t, out, "[git-drev] Connecting to server")
	assert.NotContains(t, out, "\r\x1b[K")
	assert.NotContains(t, out, "Still connecting")
}

func TestSpinner_Quiet(t *testing.T) {
	var stderr bytes.Buffer
	logger := term.New(term.Options{
		Stderr: &stderr,
		IsTTY:  true,
		Quiet:  true,
	})

	sp := logger.StartSpinner("Connecting to server")
	sp.Update("Update")
	sp.Stop()

	assert.Empty(t, stderr.String())
}

func TestSpinner_TTY_Active(t *testing.T) {
	stderr := &safeBuffer{}
	logger := term.New(term.Options{
		Stderr:      stderr,
		IsTTY:       true,
		Quiet:       false,
		NoColorFlag: true,
	})

	sp := logger.StartSpinner("Processing task")
	time.Sleep(150 * time.Millisecond)
	sp.Update("Almost done")
	time.Sleep(150 * time.Millisecond)
	sp.Stop()

	out := stderr.String()
	assert.Contains(t, out, "[git-drev]")
	assert.Contains(t, out, "Processing task")
	assert.Contains(t, out, "Almost done")
	assert.Contains(t, out, "\r\x1b[K")
	assert.True(t, strings.HasSuffix(out, "\r\x1b[K"), "spinner must clear line on stop")
}

func TestSpinner_NilAndMultipleStop(t *testing.T) {
	var sp *term.Spinner
	assert.NotPanics(t, func() {
		sp.Update("noop")
		sp.Stop()
	})

	stderr := &safeBuffer{}
	logger := term.New(term.Options{
		Stderr: stderr,
		IsTTY:  true,
	})
	activeSp := logger.StartSpinner("Doing work")
	assert.NotPanics(t, func() {
		activeSp.Stop()
		activeSp.Stop()
	})
}

var ansiSGRPattern = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string {
	return ansiSGRPattern.ReplaceAllString(s, "")
}

func TestSpinner_TTY_TruncatesToTerminalWidth(t *testing.T) {
	msg := "Downloading directory revision 'e9d17103-29d6...' from host 'drs'"

	for _, tc := range []struct {
		name        string
		noColorFlag bool
		env         map[string]string
	}{
		{
			name:        "80-col no color",
			noColorFlag: true,
			env:         map[string]string{"COLUMNS": "80"},
		},
		{
			name:        "80-col color enabled",
			noColorFlag: false,
			env:         map[string]string{"COLUMNS": "80", "GIT_DREV_COLOR": "always"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stderr := &safeBuffer{}
			logger := term.New(term.Options{
				Stderr:      stderr,
				IsTTY:       true,
				NoColorFlag: tc.noColorFlag,
				EnvLookup:   mapEnv(tc.env),
			})

			sp := logger.StartSpinner(msg)
			time.Sleep(150 * time.Millisecond)
			sp.Stop()

			raw := stderr.String()
			frames := strings.Split(raw, "\r\x1b[K")
			renderedCount := 0
			for _, frame := range frames {
				if frame == "" {
					continue
				}
				renderedCount++
				plain := stripANSI(frame)
				cols := utf8.RuneCountInString(plain)
				assert.LessOrEqual(t, cols, 79, "rendered spinner frame exceeds 79 columns (%d): %q", cols, plain)
				assert.True(t, strings.HasPrefix(plain, term.Prefix+" "), "missing prefix in %q", plain)
				assert.True(t, strings.HasSuffix(plain, "... (0s)"), "expected truncated message and elapsed suffix in %q", plain)
				if !tc.noColorFlag {
					assert.Equal(t, 1, strings.Count(frame, "\x1b[36m"), "expected cyan opening escape in %q", frame)
					assert.Equal(t, 1, strings.Count(frame, "\x1b[0m"), "expected reset closing escape in %q", frame)
				}
			}
			assert.Greater(t, renderedCount, 0, "expected at least one rendered spinner frame")
		})
	}
}

func TestFormatSpinnerLine(t *testing.T) {
	t.Parallel()

	getMsg := "Downloading directory revision 'e9d17103-29d6...' from host 'drs'"
	putMsg := "Uploading directory revision 'e9d17103-29d6...' to host 'build-server-prod'"

	tests := []struct {
		name           string
		msg            string
		elapsed        int
		useColor       bool
		maxCols        int
		wantExactPlain string
		wantMaxCols    int
		wantContains   []string
		wantNoANSI     bool
	}{
		{
			name:           "wide terminal untruncated get no color",
			msg:            getMsg,
			elapsed:        0,
			useColor:       false,
			maxCols:        119,
			wantExactPlain: "[git-drev] ⠋ " + getMsg + " (0s)",
			wantMaxCols:    119,
		},
		{
			name:           "wide terminal untruncated put with color",
			msg:            putMsg,
			elapsed:        4,
			useColor:       true,
			maxCols:        119,
			wantExactPlain: "[git-drev] ⠋ " + putMsg + " (4s)",
			wantMaxCols:    119,
		},
		{
			name:         "80-col get no color",
			msg:          getMsg,
			elapsed:      0,
			useColor:     false,
			maxCols:      79,
			wantMaxCols:  79,
			wantContains: []string{"[git-drev] ⠋ ", "... (0s)"},
		},
		{
			name:         "80-col get with color",
			msg:          getMsg,
			elapsed:      0,
			useColor:     true,
			maxCols:      79,
			wantMaxCols:  79,
			wantContains: []string{"[git-drev] ", "... (0s)"},
		},
		{
			name:         "elapsed 9s at 80 cols",
			msg:          getMsg,
			elapsed:      9,
			useColor:     true,
			maxCols:      79,
			wantMaxCols:  79,
			wantContains: []string{"... (9s)"},
		},
		{
			name:         "elapsed 10s at 80 cols",
			msg:          getMsg,
			elapsed:      10,
			useColor:     true,
			maxCols:      79,
			wantMaxCols:  79,
			wantContains: []string{"... (10s)"},
		},
		{
			name:         "elapsed 100s at 80 cols",
			msg:          getMsg,
			elapsed:      100,
			useColor:     true,
			maxCols:      79,
			wantMaxCols:  79,
			wantContains: []string{"... (100s)"},
		},
		{
			name:         "narrow 40-col terminal",
			msg:          getMsg,
			elapsed:      12,
			useColor:     true,
			maxCols:      39,
			wantMaxCols:  39,
			wantContains: []string{"[git-drev] ", "... (12s)"},
		},
		{
			name:           "tight 19-col hard-truncates message without ellipsis",
			msg:            getMsg,
			elapsed:        0,
			useColor:       true,
			maxCols:        19,
			wantExactPlain: "[git-drev] ⠋ D (0s)",
			wantMaxCols:    19,
		},
		{
			name:           "ultra-narrow 17-col omits message",
			msg:            getMsg,
			elapsed:        0,
			useColor:       true,
			maxCols:        17,
			wantExactPlain: "[git-drev] ⠋ (0s)",
			wantMaxCols:    17,
		},
		{
			name:           "ultra-narrow 9-col plain fallback without ANSI",
			msg:            getMsg,
			elapsed:        0,
			useColor:       true,
			maxCols:        9,
			wantExactPlain: "[git-drev",
			wantMaxCols:    9,
			wantNoANSI:     true,
		},
		{
			name:        "zero maxCols returns empty",
			msg:         getMsg,
			elapsed:     0,
			useColor:    true,
			maxCols:     0,
			wantMaxCols: 0,
		},
		{
			name:        "negative maxCols returns empty",
			msg:         getMsg,
			elapsed:     0,
			useColor:    false,
			maxCols:     -5,
			wantMaxCols: 0,
		},
		{
			name:         "multi-byte UTF-8 message truncates cleanly by rune",
			msg:          "Downloading café naïve — 日本語 revision payload",
			elapsed:      3,
			useColor:     true,
			maxCols:      40,
			wantMaxCols:  40,
			wantContains: []string{"[git-drev] ", "... (3s)"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := term.FormatSpinnerLine(term.Prefix, "⠋", tc.msg, tc.elapsed, tc.useColor, tc.maxCols)
			assert.True(t, utf8.ValidString(got), "output is not valid UTF-8: %q", got)

			plain := stripANSI(got)
			cols := utf8.RuneCountInString(plain)
			assert.LessOrEqual(t, cols, tc.wantMaxCols, "visible width %d exceeds %d in %q", cols, tc.wantMaxCols, plain)

			if tc.maxCols <= 0 {
				assert.Empty(t, got)
				return
			}
			if tc.wantExactPlain != "" {
				assert.Equal(t, tc.wantExactPlain, plain)
			}
			for _, sub := range tc.wantContains {
				assert.Contains(t, plain, sub)
			}
			if tc.wantNoANSI {
				assert.Equal(t, plain, got)
			} else if tc.useColor {
				assert.Equal(t, 1, strings.Count(got, "\x1b[36m"), "unbalanced cyan escape in %q", got)
				assert.Equal(t, 1, strings.Count(got, "\x1b[0m"), "unbalanced reset escape in %q", got)
			}
		})
	}
}

func TestSpinner_TTY_DynamicResize(t *testing.T) {
	var width atomic.Int32
	width.Store(120)

	stderr := &safeBuffer{}
	logger := term.New(term.Options{
		Stderr:      stderr,
		IsTTY:       true,
		NoColorFlag: true,
		WidthFunc: func() (int, bool) {
			return int(width.Load()), true
		},
	})

	msg := "Downloading directory revision 'e9d17103-29d6...' from host 'drs'"
	sp := logger.StartSpinner(msg)
	time.Sleep(130 * time.Millisecond)

	width.Store(50)
	sp.Update("Uploading directory revision 'e9d17103-29d6...' to host 'build-host'")
	time.Sleep(160 * time.Millisecond)

	width.Store(120)
	time.Sleep(130 * time.Millisecond)
	sp.Stop()

	frames := strings.Split(stderr.String(), "\r\x1b[K")
	var sawFullDownload, sawTruncatedUpload, sawFullUpload bool
	for _, frame := range frames {
		if frame == "" {
			continue
		}
		plain := stripANSI(frame)
		cols := utf8.RuneCountInString(plain)
		require.LessOrEqual(t, cols, 119, "frame exceeded max width 120: %q", plain)

		if strings.Contains(plain, msg) {
			sawFullDownload = true
		}
		if strings.Contains(plain, "Uploading directory") {
			if cols <= 49 && strings.HasSuffix(plain, "... (0s)") {
				sawTruncatedUpload = true
			}
			if strings.Contains(plain, "host 'build-host'") {
				sawFullUpload = true
			}
		}
	}

	assert.True(t, sawFullDownload, "expected untruncated initial download frame at width 120")
	assert.True(t, sawTruncatedUpload, "expected truncated upload frame after resize to width 50")
	assert.True(t, sawFullUpload, "expected untruncated upload frame after resize back to width 120")
}
