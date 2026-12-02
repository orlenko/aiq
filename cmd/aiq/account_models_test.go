package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/paths"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/testenv"
)

func TestAccountAgyModels(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("AIQ_CONFIG", "")
	t.Setenv("AIQ_DATA_DIR", "")
	t.Setenv("GEMINI_API_KEY", "invented-key")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "invented-path")
	if err := paths.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(paths.AgyHomesDir(), "test")
	if err := os.Mkdir(overlay, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CATALOG_TEST_HOME", overlay)
	fake := filepath.Join(root, "fake-agy")
	script := `#!/bin/sh
[ "$#" -eq 1 ] && [ "$1" = models ] && [ "$HOME" = "$CATALOG_TEST_HOME" ] || exit 90
[ -z "${GEMINI_API_KEY+x}" ] && [ -z "${GOOGLE_APPLICATION_CREDENTIALS+x}" ] || exit 91
printf 'Fetching available models...\n'
printf 'gemini-4-neon-high\tGemini 4 Neon (High)\n'
printf 'claude-sonnet-5-5-high\tClaude Sonnet 5.5 (High)\n'
if [ "${CATALOG_TEST_MISSING:-}" = 1 ]; then
  printf 'gemini-4-hydrogen-medium\tGemini 4 Hydrogen (Medium)\n'
else
  printf 'gemini-4-hydrogen-high\tGemini 4 Hydrogen (High)\n'
fi
printf 'unrelated provider output\n' >&2
`
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Providers.Agy.Binary = fake
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	st, err := state.Open(paths.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	err = st.AddAccount(state.Account{ID: "agy/test", Provider: "agy", Name: "test", Enabled: true, Home: overlay})
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "aiq")
	if out, err := testenv.GoCommand("build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	for _, tc := range []struct {
		name, fixture string
		missing       bool
	}{
		{name: "available", fixture: "0"},
		{name: "missing exact ID", fixture: "1", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CATALOG_TEST_MISSING", tc.fixture)
			out, err := exec.Command(bin, "account", "models", "agy/test").CombinedOutput()
			if (err != nil) != tc.missing {
				t.Fatalf("unexpected exit: %v: %s", err, out)
			}
			if got := string(out); !strings.Contains(got, "gemini-4-hydrogen-high") ||
				strings.Contains(got, "unavailable") != tc.missing ||
				strings.Contains(got, "unrelated provider output") {
				t.Fatalf("unexpected catalog summary: %s", out)
			}
		})
	}
}
