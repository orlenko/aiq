package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/proc"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/testenv"
	"github.com/orlenko/aiq/internal/tier"
)

func TestNativeRouteUsesAvailablePoolAndBindsTheLaunch(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
	t.Setenv("AIQ_DATA_DIR", root)
	t.Setenv("AIQ_BYPASS", "")
	cfg := config.Default()
	cfg.Daemon.Listen = "127.0.0.1:1"
	cfg.Auto.Providers = []string{"claude", "codex", "agy"}
	fake := filepath.Join(root, "fake-agent")
	script := "#!/bin/sh\nprintf '%s\n' \"$AIQ_PROVIDER/$AIQ_ACCOUNT\" \"$@\"\n"
	if err := os.WriteFile(fake, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg.Providers.Claude.Binary = fake
	cfg.Providers.Codex.Binary = fake
	cfg.Providers.Agy.Binary = fake
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "aiq")
	build := testenv.GoCommand("build", "-o", binary, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	st, err := state.Open(filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, provider := range cfg.Auto.Providers {
		if err := st.AddAccount(state.Account{ID: provider + "/invented", Provider: provider, Name: "invented", Enabled: true, Native: true, Home: root}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetCLILogin("claude/invented", false, "", time.Now()); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) *exec.Cmd {
		c := exec.Command(binary, args...)
		c.Dir = root
		c.Env = proc.SanitizeEnv(os.Environ(), "AIQ_BYPASS", "AIQ_MODE", "AIQ_WAIT", "AIQ_ACCOUNT", "AIQ_DEPTH", chainVar)
		return c
	}
	route := func(wantExit int, args ...string) nativeRoute {
		t.Helper()
		out, err := run(append([]string{"route"}, args...)...).Output()
		code := 0
		if failure, ok := err.(*exec.ExitError); ok {
			code = failure.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		var plan nativeRoute
		if e := json.Unmarshal(out, &plan); e != nil || plan.Version != 1 || code != wantExit {
			t.Fatalf("route returned %s, exit %d, parse %v", out, code, e)
		}
		return plan
	}

	if got := route(78, "--supported", "claude"); got.Error != "login-unavailable" {
		t.Fatalf("expired login classified as %+v", got)
	}
	plan := route(0, "--supported", "claude,codex")
	if plan.Provider != "codex" || plan.Account != "codex/invented" || plan.Model != tier.Models["codex"][1] || plan.Scope != "sol" {
		t.Fatalf("wrong route: %+v", plan)
	}
	account, err := st.GetAccount(plan.Account)
	if err != nil || account.LastSelectedAt != 0 {
		t.Fatalf("planning recorded a launch: %+v, %v", account, err)
	}
	argv := []string{"run", plan.Provider, "--mode", "interactive", "--account", plan.Account, "--model-scope", plan.Scope,
		"--", "exec", "--json", "--model", plan.Model, "-"}
	out, err := run(argv...).Output()
	if err != nil || !strings.Contains(string(out), "codex/invented\nexec\n--json\n--model\n"+plan.Model+"\n-\n") {
		t.Fatalf("bound launch: %v: %s", err, out)
	}
	if got := route(0, "--exclude", plan.Account); got.Provider != "agy" || got.Effort != "" || got.Model != tier.Models["agy"][1] {
		t.Fatalf("failed account was not dropped or found wrong agy tier: %+v", got)
	}
	now := time.Now()
	if err := st.UpsertWindow(state.Window{AccountID: plan.Account, Key: "weekly", Kind: state.KindWeekly,
		UsedPct: 100, ResetsAt: now.Add(time.Hour).Unix(), ObservedAt: now.Unix()}); err != nil {
		t.Fatal(err)
	}
	if got := route(75, "--supported", "claude,codex"); got.Error != "pool-exhausted" {
		t.Fatalf("quota classified as %+v", got)
	}
	if got := route(78, "--supported", "copilot"); got.Error != "no-provider" {
		t.Fatalf("provider intersection: %+v", got)
	}
}
