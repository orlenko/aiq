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
	"github.com/orlenko/aiq/internal/tier"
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
	catalog := filepath.Join(root, "models.tsv")
	t.Setenv("CATALOG_TEST_FILE", catalog)
	fake := filepath.Join(root, "fake-agy")
	script := `#!/bin/sh
[ "$#" -eq 1 ] && [ "$1" = models ] && [ "$HOME" = "$CATALOG_TEST_HOME" ] || exit 90
[ -z "${GEMINI_API_KEY+x}" ] && [ -z "${GOOGLE_APPLICATION_CREDENTIALS+x}" ] || exit 91
printf 'Fetching available models...\n'
cat "$CATALOG_TEST_FILE"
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
	var defaults []string
	for _, model := range tier.Models["agy"] {
		if model != "" {
			defaults = append(defaults, model)
		}
	}
	target := defaults[len(defaults)-1]
	for _, tc := range []struct {
		name    string
		missing bool
	}{
		{name: "available"},
		{name: "missing exact ID", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rows strings.Builder
			for _, model := range defaults {
				if tc.missing && model == target {
					model += "-alternate"
				}
				rows.WriteString(model + "\tFixture model\n")
			}
			if err := os.WriteFile(catalog, []byte(rows.String()), 0600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command(bin, "account", "models", "agy/test").CombinedOutput()
			if (err != nil) != tc.missing {
				t.Fatalf("unexpected exit: %v: %s", err, out)
			}
			if got := string(out); !strings.Contains(got, target) ||
				strings.Contains(got, "unavailable") != tc.missing ||
				strings.Contains(got, "unrelated provider output") {
				t.Fatalf("unexpected catalog summary: %s", out)
			}
		})
	}
}
