package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExitError(t *testing.T) {
	inner := errors.New("lock held")
	err := &ExitError{Code: ExitStop, Err: inner}
	if err.Error() != "lock held" {
		t.Fatalf("Error() = %q, want %q", err.Error(), "lock held")
	}
	if !errors.Is(err, inner) {
		t.Fatal("Unwrap() did not expose inner error")
	}
	if empty := (&ExitError{Code: ExitFail}).Error(); empty != "" {
		t.Fatalf("empty ExitError.Error() = %q, want empty", empty)
	}
}

func TestEnvClock(t *testing.T) {
	fixed := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env := &Env{Now: func() time.Time { return fixed }}
	if got := env.Clock(); !got.Equal(fixed) {
		t.Fatalf("Clock() = %v, want %v", got, fixed)
	}

	var defaultEnv Env
	if defaultEnv.Clock().IsZero() {
		t.Fatal("default Env.Clock() returned zero time")
	}
}

func TestEnvRoot(t *testing.T) {
	t.Run("uses explicit RootDir when valid", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "platform.toml"), []byte("[group]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		env := &Env{RootDir: root}
		got, err := env.Root()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != root {
			t.Fatalf("Root() = %q, want %q", got, root)
		}
	})

	t.Run("invalid RootDir returns ExitUsage", func(t *testing.T) {
		env := &Env{RootDir: t.TempDir()}
		_, err := env.Root()
		var ee *ExitError
		if !errors.As(err, &ee) || ee.Code != ExitUsage {
			t.Fatalf("Root() error = %v, want ExitError with code %d", err, ExitUsage)
		}
	})

	t.Run("falls back to UTA_ROOT and maps missing to ExitUsage", func(t *testing.T) {
		t.Setenv("UTA_ROOT", "")
		t.Chdir(t.TempDir())
		var env Env
		_, err := env.Root()
		var ee *ExitError
		if !errors.As(err, &ee) || ee.Code != ExitUsage {
			t.Fatalf("Root() error = %v, want ExitError with code %d", err, ExitUsage)
		}
	})
}

func TestWriteJSON(t *testing.T) {
	var buf bytes.Buffer
	err := WriteJSON(&buf, struct {
		Name string `json:"name"`
	}{Name: "uta"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "{\n  \"name\": \"uta\"\n}\n"
	if buf.String() != want {
		t.Fatalf("WriteJSON = %q, want %q", buf.String(), want)
	}
}
