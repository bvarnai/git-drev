package term_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/bvarnai/git-drev/internal/term"
)

func mapEnv(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestResolveColorPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		noColorFlag bool
		isTTY       bool
		env         map[string]string
		wantColor   bool
		wantInvalid string
	}{
		{
			name:      "default auto on TTY enables color",
			isTTY:     true,
			env:       map[string]string{},
			wantColor: true,
		},
		{
			name:      "default auto on non-TTY disables color",
			isTTY:     false,
			env:       map[string]string{},
			wantColor: false,
		},
		{
			name:        "--no-color flag disables color even when GIT_DREV_COLOR=always",
			noColorFlag: true,
			isTTY:       true,
			env:         map[string]string{"GIT_DREV_COLOR": "always"},
			wantColor:   false,
		},
		{
			name:      "NO_COLOR non-empty disables color in auto mode",
			isTTY:     true,
			env:       map[string]string{"NO_COLOR": "1"},
			wantColor: false,
		},
		{
			name:      "NO_COLOR empty string does not disable color on TTY",
			isTTY:     true,
			env:       map[string]string{"NO_COLOR": ""},
			wantColor: true,
		},
		{
			name:      "TERM=dumb disables color on TTY",
			isTTY:     true,
			env:       map[string]string{"TERM": "dumb"},
			wantColor: false,
		},
		{
			name:      "GIT_DREV_COLOR=always forces color on non-TTY and overrides NO_COLOR",
			isTTY:     false,
			env:       map[string]string{"GIT_DREV_COLOR": "ALWAYS", "NO_COLOR": "1"},
			wantColor: true,
		},
		{
			name:      "GIT_DREV_COLOR=never disables color on TTY",
			isTTY:     true,
			env:       map[string]string{"GIT_DREV_COLOR": "never"},
			wantColor: false,
		},
		{
			name:        "invalid GIT_DREV_COLOR warns and falls back to auto",
			isTTY:       true,
			env:         map[string]string{"GIT_DREV_COLOR": "rainbow"},
			wantColor:   true,
			wantInvalid: "rainbow",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotColor, gotInvalid := term.ResolveColorPolicy(tc.noColorFlag, tc.isTTY, mapEnv(tc.env))
			if gotColor != tc.wantColor {
				t.Errorf("ResolveColorPolicy() useColor = %v, want %v", gotColor, tc.wantColor)
			}
			if gotInvalid != tc.wantInvalid {
				t.Errorf("ResolveColorPolicy() invalidVal = %q, want %q", gotInvalid, tc.wantInvalid)
			}
		})
	}
}

func TestLoggerOutputFormatsAndQuiet(t *testing.T) {
	t.Parallel()

	t.Run("normal and verbose output", func(t *testing.T) {
		var buf bytes.Buffer
		logger := term.New(term.Options{
			Stderr:    &buf,
			Verbose:   true,
			Quiet:     false,
			IsTTY:     false,
			EnvLookup: mapEnv(nil),
		})

		logger.Infof("Checking branch '%s'", "main")
		logger.Debugf("Resolved target SHA '%s'", "abcdef1")
		logger.Warn("Something minor")
		logger.Hint("Use -v for details")
		logger.Error("Detached HEAD state detected, aborting")
		logger.HintAlways(`Use "git-drev select <branch>" to select a branch first.`)

		lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
		wantLines := []string{
			"[git-drev] Checking branch 'main'",
			"[git-drev] Resolved target SHA 'abcdef1'",
			"[git-drev] Warning: Something minor",
			"[git-drev] Hint: Use -v for details",
			"[git-drev] Error: Detached HEAD state detected, aborting",
			`[git-drev] Hint: Use "git-drev select <branch>" to select a branch first.`,
		}
		if len(lines) != len(wantLines) {
			t.Fatalf("got %d lines:\n%s\nwant %d lines:\n%s", len(lines), buf.String(), len(wantLines), strings.Join(wantLines, "\n"))
		}
		for i := range wantLines {
			if lines[i] != wantLines[i] {
				t.Errorf("line %d = %q, want %q", i, lines[i], wantLines[i])
			}
		}
	})

	t.Run("quiet mode suppresses Info and Hint but keeps Warn and Error", func(t *testing.T) {
		var buf bytes.Buffer
		logger := term.New(term.Options{
			Stderr:    &buf,
			Quiet:     true,
			IsTTY:     false,
			EnvLookup: mapEnv(nil),
		})

		logger.Info("suppressed info")
		logger.Hint("suppressed informational hint")
		logger.Error("fatal failure")

		got := buf.String()
		want := "[git-drev] Error: fatal failure\n"
		if got != want {
			t.Errorf("quiet logger output = %q, want %q", got, want)
		}
	})

	t.Run("invalid GIT_DREV_COLOR emits warning on construction", func(t *testing.T) {
		var buf bytes.Buffer
		_ = term.New(term.Options{
			Stderr:    &buf,
			IsTTY:     false,
			EnvLookup: mapEnv(map[string]string{"GIT_DREV_COLOR": "bogus"}),
		})
		if !strings.Contains(buf.String(), `[git-drev] Warning: Invalid GIT_DREV_COLOR value "bogus"`) {
			t.Errorf("expected warning in stderr, got %q", buf.String())
		}
	})

	t.Run("verbose false suppresses Debug output", func(t *testing.T) {
		var buf bytes.Buffer
		logger := term.New(term.Options{
			Stderr:    &buf,
			Verbose:   false,
			Quiet:     false,
			IsTTY:     false,
			EnvLookup: mapEnv(nil),
		})

		logger.Debug("invisible debug message")
		logger.Debugf("invisible %s", "debug")
		if buf.Len() != 0 {
			t.Errorf("expected no debug output when verbose=false, got %q", buf.String())
		}
	})

	t.Run("debug color output when color enabled", func(t *testing.T) {
		var buf bytes.Buffer
		logger := term.New(term.Options{
			Stderr:    &buf,
			Verbose:   true,
			Quiet:     false,
			IsTTY:     true,
			EnvLookup: mapEnv(map[string]string{"GIT_DREV_COLOR": "always"}),
		})

		logger.Debug("colored debug message")
		want := "[git-drev] \x1b[35mcolored debug message\x1b[0m\n"
		if buf.String() != want {
			t.Errorf("colored debug output = %q, want %q", buf.String(), want)
		}
	})
}

func TestTimer(t *testing.T) {
	t.Parallel()

	current := time.Date(2026, 10, 16, 10, 0, 0, 0, time.UTC)
	timer := term.StartTimerWithClock(func() time.Time {
		return current
	})

	current = current.Add(125 * time.Second)
	if got := timer.Elapsed(); got != 125*time.Second {
		t.Errorf("timer.Elapsed() = %v, want 125s", got)
	}
	if got := timer.String(); got != "Took 2 min 5 sec" {
		t.Errorf("timer.String() = %q, want %q", got, "Took 2 min 5 sec")
	}
	if got := term.FormatDuration(-5 * time.Second); got != "Took 0 min 0 sec" {
		t.Errorf("FormatDuration(-5s) = %q, want %q", got, "Took 0 min 0 sec")
	}
}

func TestLoggerOutAndErgonomics(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	logger := term.New(term.Options{
		Stdout:      &stdout,
		Stderr:      &stderr,
		NoColorFlag: false,
		IsTTY:       true,
		EnvLookup:   mapEnv(map[string]string{"COLUMNS": "60"}),
	})

	// Test Out
	logger.Out("Hello %s", "World")
	if got := stdout.String(); got != "Hello World\n" {
		t.Errorf("logger.Out = %q, want %q", got, "Hello World\n")
	}

	// Test Hyperlink with color enabled on TTY
	link := logger.Hyperlink("https://example.com", "Example")
	wantLink := "\033]8;;https://example.com\033\\Example\033]8;;\033\\"
	if link != wantLink {
		t.Errorf("logger.Hyperlink = %q, want %q", link, wantLink)
	}

	// Test Hyperlink with no color
	noColorLogger := term.New(term.Options{
		NoColorFlag: true,
	})
	if plain := noColorLogger.Hyperlink("https://example.com", "Example"); plain != "Example" {
		t.Errorf("noColorLogger.Hyperlink = %q, want %q", plain, "Example")
	}
	if plain := noColorLogger.Hyperlink("https://example.com", ""); plain != "https://example.com" {
		t.Errorf("noColorLogger.Hyperlink empty text = %q, want %q", plain, "https://example.com")
	}

	// Test Width
	if w := logger.Width(); w != 60 {
		t.Errorf("logger.Width() = %d, want 60", w)
	}
	defaultLogger := term.New(term.Options{
		EnvLookup: mapEnv(nil),
	})
	if w := defaultLogger.Width(); w != 80 {
		t.Errorf("defaultLogger.Width() = %d, want 80", w)
	}

	// Test WrapText
	wrapped := logger.WrapText("  * ", "    ", "The quick brown fox jumps over the lazy dog", 25)
	expectedWrapped := []string{
		"  * The quick brown fox",
		"    jumps over the lazy",
		"    dog",
	}
	if len(wrapped) != len(expectedWrapped) {
		t.Fatalf("WrapText produced %d lines, want %d: %v", len(wrapped), len(expectedWrapped), wrapped)
	}
	for i := range expectedWrapped {
		if wrapped[i] != expectedWrapped[i] {
			t.Errorf("WrapText[%d] = %q, want %q", i, wrapped[i], expectedWrapped[i])
		}
	}
}

func TestLogger_VariadicAndStreams(t *testing.T) {
	t.Parallel()

	var stdin bytes.Buffer
	var stdout, stderr bytes.Buffer

	logger := term.New(term.Options{
		Stdin:       &stdin,
		Stdout:      &stdout,
		Stderr:      &stderr,
		Verbose:     true,
		NoColorFlag: true,
	})

	if logger.Stderr() != &stderr {
		t.Errorf("logger.Stderr() did not return expected stderr writer")
	}
	if logger.Stdout() != &stdout {
		t.Errorf("logger.Stdout() did not return expected stdout writer")
	}

	logger.Info("info formatted: %s %d", "test", 42)
	logger.Debug("debug formatted: %s", "verbose")
	logger.Warn("warn formatted: %s", "caution")
	logger.Hint("hint formatted: %s", "tip")
	logger.Error("error formatted: %s", "failure")

	out := stderr.String()
	wantLines := []string{
		"[git-drev] info formatted: test 42",
		"[git-drev] debug formatted: verbose",
		"[git-drev] Warning: warn formatted: caution",
		"[git-drev] Hint: hint formatted: tip",
		"[git-drev] Error: error formatted: failure",
	}

	for _, want := range wantLines {
		if !strings.Contains(out, want) {
			t.Errorf("stderr missing %q, got:\n%s", want, out)
		}
	}

	if term.ColorEnvVar != "GIT_DREV_COLOR" {
		t.Errorf("term.ColorEnvVar = %q, want GIT_DREV_COLOR", term.ColorEnvVar)
	}
}

func TestLoggerWidthPrecedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		opts term.Options
		want int
	}{
		{
			name: "live TTY width takes precedence over COLUMNS",
			opts: term.Options{
				IsTTY:     true,
				WidthFunc: func() (int, bool) { return 112, true },
				EnvLookup: mapEnv(map[string]string{"COLUMNS": "60"}),
			},
			want: 112,
		},
		{
			name: "TTY falls back to COLUMNS when live probe fails",
			opts: term.Options{
				IsTTY:     true,
				WidthFunc: func() (int, bool) { return 0, false },
				EnvLookup: mapEnv(map[string]string{"COLUMNS": "60"}),
			},
			want: 60,
		},
		{
			name: "non-TTY ignores WidthFunc and uses COLUMNS",
			opts: term.Options{
				IsTTY:     false,
				WidthFunc: func() (int, bool) { return 112, true },
				EnvLookup: mapEnv(map[string]string{"COLUMNS": "60"}),
			},
			want: 60,
		},
		{
			name: "TTY with non-file stderr and no COLUMNS falls back to 80",
			opts: term.Options{
				Stderr:    &bytes.Buffer{},
				IsTTY:     true,
				EnvLookup: mapEnv(nil),
			},
			want: 80,
		},
		{
			name: "invalid non-numeric COLUMNS falls back to 80",
			opts: term.Options{
				IsTTY:     false,
				EnvLookup: mapEnv(map[string]string{"COLUMNS": "abc"}),
			},
			want: 80,
		},
		{
			name: "COLUMNS <= 20 falls back to 80",
			opts: term.Options{
				IsTTY:     false,
				EnvLookup: mapEnv(map[string]string{"COLUMNS": "10"}),
			},
			want: 80,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logger := term.New(tc.opts)
			if got := logger.Width(); got != tc.want {
				t.Errorf("logger.Width() = %d, want %d", got, tc.want)
			}
		})
	}
}
