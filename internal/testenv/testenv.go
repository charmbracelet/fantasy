// Package testenv reads API keys for live tests from the environment or
// the module's .env file, and keeps go test -tags live recording.
package testenv

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Live makes -tags live mean FANTASY_RECORD=1 for the rest of t, so the
// in-repo habit of recording with go test -tags live keeps working while
// fantasytest itself only reads the variable. Call it before anything
// asks fantasytest.Recording.
func Live(t testing.TB) {
	if liveTag && os.Getenv("FANTASY_RECORD") == "" {
		t.Setenv("FANTASY_RECORD", "1")
	}
}

// LiveKey returns the value of name when recording, skipping t when it
// is unset, and "" otherwise: replays need no key.
func LiveKey(t testing.TB, name string) string {
	t.Helper()
	if os.Getenv("FANTASY_RECORD") != "1" {
		return ""
	}
	return Key(t, name)
}

// Key returns the value of name from the environment, falling back to
// the .env file at the module root. It skips t when the key is missing.
func Key(t testing.TB, name string) string {
	t.Helper()
	if v := os.Getenv(name); v != "" {
		return v
	}
	if v := dotenv(name); v != "" {
		return v
	}
	t.Skipf("%s not set", name)
	return ""
}

// Lookup is Key without the skip: "" when name is set nowhere.
func Lookup(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return dotenv(name)
}

func dotenv(name string) string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
	f, err := os.Open(filepath.Join(dir, ".env"))
	if err != nil {
		return ""
	}
	defer f.Close() //nolint:errcheck // opened for reading
	s := bufio.NewScanner(f)
	for s.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(s.Text()), "=")
		if ok && strings.TrimSpace(k) == name {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
