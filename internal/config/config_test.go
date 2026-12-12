package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidLauncherName(t *testing.T) {
	for _, ok := range []string{"boxed", "my-box", "box.2", "b", "a_b"} {
		if err := ValidLauncherName(ok); err != nil {
			t.Errorf("%q should be valid: %v", ok, err)
		}
	}
	// An aiq command, and the words `aiq long` has to tell from a launcher.
	for _, bad := range []string{"status", "long", "claude", "codex", "list", "attach", "launcher", "auto", "asks", "convo"} {
		if err := ValidLauncherName(bad); err == nil {
			t.Errorf("%q must be refused: it would shadow a command", bad)
		}
	}
	for _, bad := range []string{"", "Boxed", "-box", "a b", "box/es", strings.Repeat("x", 65)} {
		if err := ValidLauncherName(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func writeConfig(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIQ_CONFIG", path)
}

// The key that wrapped every session of a provider is gone; a config still
// carrying it has to say so rather than silently doing nothing.
func TestLoadRejectsTheOldWrapperKey(t *testing.T) {
	writeConfig(t, "version = 2\n[providers.claude]\nwrapper = \"/bin/true\"\n")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "launcher add") {
		t.Fatalf("want a message pointing at launchers, got %v", err)
	}
}

func TestLoadValidatesLaunchers(t *testing.T) {
	writeConfig(t, "version = 2\n[launchers.boxed]\nprovider = \"claude\"\ncommand = \"/usr/local/bin/boxed\"\n")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	l, ok := c.Launcher("boxed")
	if !ok || l.Provider != "claude" || l.Command != "/usr/local/bin/boxed" {
		t.Fatalf("launcher not loaded: %+v", l)
	}

	for _, bad := range []string{
		"version = 2\n[launchers.boxed]\nprovider = \"gemini\"\ncommand = \"/bin/true\"\n",
		"version = 2\n[launchers.boxed]\nprovider = \"claude\"\n",
		"version = 2\n[launchers.status]\nprovider = \"claude\"\ncommand = \"/bin/true\"\n",
		"version = 2\n[launchers.boxed]\nprovider = \"claude\"\ncommand = \"/bin/true\"\ncredential = \"keyring\"\n",
	} {
		writeConfig(t, bad)
		if _, err := Load(); err == nil {
			t.Errorf("must be refused:\n%s", bad)
		}
	}
}

// A launcher named for a command added later still loads, so the config stays usable and
// the launcher can be removed; registering the name again is refused.
func TestLoadKeepsALauncherNamedForALaterCommand(t *testing.T) {
	writeConfig(t, "version = 2\n[launchers.asks]\nprovider = \"codex\"\ncommand = \"/bin/true\"\n")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Launcher("asks"); !ok {
		t.Fatal("launcher dropped")
	}
	delete(c.Launchers, "asks")
	if err := Save(c); err != nil {
		t.Fatal(err)
	}
	if ValidLauncherName("asks") == nil || ValidLauncherName("convo") == nil {
		t.Fatal("asks and convo must stay reserved for new launchers")
	}
}

func TestAutoProviders(t *testing.T) {
	writeConfig(t, "version = 2\n[auto]\nproviders = [\"claude\", \"codex\"]\n")
	c, err := Load()
	if err != nil || strings.Join(c.Auto.Providers, ",") != "claude,codex" {
		t.Fatalf("auto.providers not loaded: %+v %v", c.Auto, err)
	}
	writeConfig(t, "version = 2\n[auto]\nproviders = [\"claude\", \"gemini\"]\n")
	if _, err := Load(); err == nil {
		t.Error("an unknown provider in auto.providers must be refused")
	}

	if got, err := ParseProviders("codex, claude"); err != nil || strings.Join(got, ",") != "codex,claude" {
		t.Errorf("ParseProviders: %q %v", got, err)
	}
	for _, bad := range []string{"", "claude,", "gemini", "claude,claude"} {
		if _, err := ParseProviders(bad); err == nil {
			t.Errorf("ParseProviders(%q) accepted", bad)
		}
	}
}

// selection.prefer defaults to Codex and sets the default takeover order;
// an explicit long.fallback or an empty preference wins.
func TestSelectionPrefer(t *testing.T) {
	writeConfig(t, "version = 2\n")
	c, err := Load()
	if err != nil || strings.Join(c.Selection.Prefer, ",") != "codex" || strings.Join(c.Long.Fallback, ",") != "codex,claude,agy,copilot" {
		t.Fatalf("defaults: prefer %v, fallback %v, %v", c.Selection.Prefer, c.Long.Fallback, err)
	}
	if c.PreferRank("codex") != 0 || c.PreferRank("claude") != 1 || c.PreferRank("agy") != 1 {
		t.Errorf("ranks: codex %d, claude %d, agy %d", c.PreferRank("codex"), c.PreferRank("claude"), c.PreferRank("agy"))
	}
	writeConfig(t, "version = 2\n[selection]\nprefer = []\n[long]\nfallback = [\"agy\", \"claude\"]\n")
	if c, err = Load(); err != nil || len(c.Selection.Prefer) != 0 || c.PreferRank("codex") != c.PreferRank("claude") || strings.Join(c.Long.Fallback, ",") != "agy,claude" {
		t.Fatalf("explicit: prefer %v, fallback %v, %v", c.Selection.Prefer, c.Long.Fallback, err)
	}
	// Without long.fallback, the takeover order follows the file's preference.
	for prefer, want := range map[string]string{
		`["agy", "claude"]`: "agy,claude,codex,copilot",
		`[]`:                "claude,codex,agy,copilot",
	} {
		writeConfig(t, "version = 2\n[selection]\nprefer = "+prefer+"\n")
		if c, err = Load(); err != nil || strings.Join(c.Long.Fallback, ",") != want {
			t.Errorf("prefer = %s: fallback %v, %v; want %s", prefer, c.Long.Fallback, err, want)
		}
	}
	writeConfig(t, "version = 2\n[selection]\nprefer = [\"gemini\"]\n")
	if _, err := Load(); err == nil {
		t.Error("an unknown provider in selection.prefer must be refused")
	}
}
