package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/proc"
	"github.com/orlenko/aiq/internal/selector"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/testenv"
	"github.com/orlenko/aiq/internal/tier"
)

func TestAutoArguments(t *testing.T) {
	for tr := 0; tr <= 3; tr++ {
		for effort := 1; effort <= 6; effort++ {
			f, r, err := parseAutoFlags([]string{"-p", "do this 'thing'\n--effort", "--model-tier", fmt.Sprint(tr), "--effort=" + fmt.Sprint(effort)})
			if err != nil {
				t.Fatal(err)
			}
			for _, provider := range []string{"claude", "codex", "agy", "copilot"} {
				f.rest = r.args(provider)
				got, err := modelFlags(provider, f)
				if !tier.Has(provider, tr) {
					if err == nil {
						t.Fatalf("%s tier %d: accepted a tier it has no model for: %q", provider, tr, got.rest)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				level := []string{"low", "medium", "high", "xhigh", "max", "ultra"}[effort-1]
				var want []string
				switch provider {
				case "claude":
					if effort == 6 {
						level = "ultracode"
					}
					want = []string{"--model", tier.Models[provider][tr], "--effort", level, "-p", "--dangerously-skip-permissions", "--", r.prompt}
				case "copilot":
					if effort == 6 {
						level = "max"
					}
					want = []string{"--model", tier.Models[provider][tr], "--effort", level, "--yolo", "-p", r.prompt}
				case "agy":
					if effort > 3 {
						level = "xhigh"
						if tr < 2 { // Carbon tops out at high
							level = "high"
						}
					}
					// The level is the model name's suffix.
					model := strings.TrimSuffix(tier.Models[provider][tr], "-high") + "-" + level
					want = []string{"--model", model, "--dangerously-skip-permissions", "-p", r.prompt}
				default:
					want = []string{"exec", "--model", tier.Models[provider][tr], "-c", "model_reasoning_effort=" + level, "--yolo", "--", r.prompt}
				}
				if !reflect.DeepEqual(got.rest, want) {
					t.Fatalf("%s tier %d effort %d: %q != %q", provider, tr, effort, got.rest, want)
				}
			}
		}
	}
	f, r, err := parseAutoFlags(nil)
	r.applyDefaults(&f, config.Default().Worker)
	if err != nil || *f.modelTier != 1 || f.effort != 3 || r.print {
		t.Fatalf("defaults: %+v %+v %v", f, r, err)
	}
	f, _, err = parseAutoFlags([]string{"--providers", "codex,claude", "-p", "x"})
	if err != nil || strings.Join(f.providers, ",") != "codex,claude" {
		t.Fatalf("--providers: %q %v", f.providers, err)
	}
	if f, _, err = parseAutoFlags([]string{"--providers=codex"}); err != nil || strings.Join(f.providers, ",") != "codex" {
		t.Fatalf("--providers=: %q %v", f.providers, err)
	}
	for _, args := range [][]string{
		{"--providers"}, {"--providers", "gemini"}, {"--providers="}, {"--providers", "claude,claude"},
		{"--model-tier", "4"}, {"--model-tier=-1"}, {"--model-tier"},
		{"--effort", "0"}, {"--effort=7"}, {"--effort=high"}, {"--effort"},
		{"-p"}, {"-p", "a", "-p", "b"}, {"--account", "test"},
		{"--launcher", "test"}, {"--long", "--", "task"}, {"--long", "-p", "task"}, {"--model-scope", "fable"}, {"--unknown"},
	} {
		if _, _, err := parseAutoFlags(args); err == nil {
			t.Errorf("accepted invalid args %q", args)
		}
	}
}

func TestAutoImplicitYolo(t *testing.T) {
	for _, input := range [][]string{nil, {"--yolo"}} {
		_, request, err := parseAutoFlags(input)
		if err != nil {
			t.Fatal(err)
		}
		for provider, flag := range map[string]string{"claude": "--dangerously-skip-permissions", "codex": "--yolo"} {
			if got := request.args(provider); !reflect.DeepEqual(got, []string{flag}) {
				t.Fatalf("%s interactive args: %q", provider, got)
			}
		}
	}
}

func TestModelFlagsExplicitProviders(t *testing.T) {
	for _, provider := range []string{"claude", "codex"} {
		f := parseRunFlags([]string{"--model-tier=0", "--effort", "6", "--", "--", "--model=literal prompt"})
		got, err := modelFlags(provider, f)
		if err != nil || got.modelScope != map[string]string{"claude": "opus", "codex": "astra"}[provider] {
			t.Fatalf("%+v %v", got, err)
		}
		for _, rest := range [][]string{{"--model", "other"}, {"--model=other"}, {"--effort", "low"}} {
			f.rest = rest
			if _, err := modelFlags(provider, f); err == nil {
				t.Errorf("accepted conflicting %q", rest)
			}
		}
	}
}

func TestModelFlagsAgyTiers(t *testing.T) {
	for _, c := range []struct {
		tier, effort int
		model        string
	}{
		{0, 2, "gemini-4-carbon-medium"},
		{0, 4, "gemini-4-carbon-high"},
		{1, 2, "gemini-4-carbon-medium"},
		{1, 3, "gemini-4-carbon-high"},
		{1, 4, "gemini-4-carbon-high"},
		{2, 3, "gemini-4-hydrogen-high"},
		{2, 6, "gemini-4-hydrogen-xhigh"},
	} {
		n := c.tier
		f, err := modelFlags("agy", runFlags{modelTier: &n, effort: c.effort})
		if err != nil {
			t.Fatalf("tier %d: %v", c.tier, err)
		}
		if got := strings.Join(f.rest, " "); got != "--model "+c.model {
			t.Errorf("tier %d effort %d: args %q, want --model %s", c.tier, c.effort, got, c.model)
		}
		if f.modelScope != "" {
			t.Errorf("tier %d: scope %q, want shared quota", c.tier, f.modelScope)
		}
	}
	n := 3
	if _, err := modelFlags("agy", runFlags{modelTier: &n}); err == nil {
		t.Error("accepted unsupported Antigravity tier 3")
	}
}

// An explicit tier replaces the scope of the provider's default model: with
// Antigravity set up for a Claude default and its "3p" quota spent, the
// Gemini tiers still launch and the default is refused.
func TestExplicitAgyTierOverridesDefaultScope(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "aiq")
	if out, err := testenv.GoCommand("build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	for _, tt := range []struct {
		name  string
		flags []string
		want  string // the model the fake agy must receive; "" when refused
	}{
		{"tier 0", []string{"--model-tier", "0", "--effort", "3"}, "gemini-4-carbon-high"},
		{"tier 1", []string{"--model-tier", "1", "--effort", "3"}, "gemini-4-carbon-high"},
		{"tier 2", []string{"--model-tier", "2", "--effort", "3"}, "gemini-4-hydrogen-high"},
		{"no tier", nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
			t.Setenv("AIQ_DATA_DIR", root)
			fake := filepath.Join(root, "fake-agy")
			if err := os.WriteFile(fake, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			cfg := config.Default()
			cfg.Daemon.Listen = "127.0.0.1:1"
			cfg.Worker.Retry = false
			cfg.Worker.WaitForSlotSeconds = 0
			cfg.Providers.Agy.Binary = fake
			cfg.Providers.Agy.ModelScope = "3p"
			if err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			st, err := state.Open(filepath.Join(root, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.AddAccount(state.Account{ID: "agy/test", Provider: "agy", Name: "test", Enabled: true, Native: true, Home: root}); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			for _, w := range []state.Window{
				{AccountID: "agy/test", Key: "gemini:weekly", Label: "Weekly", Kind: state.KindWeekly, UsedPct: 1, ResetsAt: now.Add(time.Hour).Unix(), ObservedAt: now.Unix()},
				{AccountID: "agy/test", Key: "3p:weekly", Label: "3p weekly", Kind: state.KindWeekly, Scope: "3p", UsedPct: 100, ResetsAt: now.Add(time.Hour).Unix(), ObservedAt: now.Unix()},
			} {
				if err := st.UpsertWindow(w); err != nil {
					t.Fatal(err)
				}
			}
			args := append([]string{"run", "agy", "--mode", "worker"}, tt.flags...)
			cmd := exec.Command(bin, append(args, "--", "-p", "do this thing")...)
			cmd.Env = proc.SanitizeEnv(os.Environ(), "AIQ_BYPASS", "AIQ_MODE", "AIQ_WAIT", "AIQ_ACCOUNT", "AIQ_DEPTH", "AIQ_MODEL_SCOPE", chainVar)
			out, err := cmd.CombinedOutput()
			if tt.want == "" {
				if err == nil {
					t.Fatalf("launched with 3p spent: %s", out)
				}
				return
			}
			if err != nil || !strings.Contains(string(out), tt.want) {
				t.Fatalf("err=%v, want model %s: %s", err, tt.want, out)
			}
		})
	}
}

func TestAutoRanking(t *testing.T) {
	now := time.Now()
	policies := map[string]selector.Policy{}
	for _, p := range []string{"claude", "codex"} {
		policies[p] = selector.Policy{Now: now, Mode: state.ModeWorker, MaxWorkers: 1, ModelScope: map[string]string{"claude": "fable", "codex": "astra"}[p]}
	}
	window := func(scope string, used float64) state.Window {
		return state.Window{Scope: scope, Kind: state.KindWeekly, UsedPct: used, ResetsAt: now.Add(time.Hour).Unix(), ObservedAt: now.Unix()}
	}
	cands := []selector.Candidate{
		{ID: "claude/a", Enabled: true, HasCredential: true, Windows: []state.Window{window("", 0), window("Fable", 100)}},
		{ID: "codex/b", Enabled: true, HasCredential: true, Windows: []state.Window{window("", 50)}},
	}
	if got := rankAuto(policies, cands, nil); got[0].ID != "codex/b" || !got[0].Eligible {
		t.Fatalf("Fable cap ignored: %+v", got)
	}
	p := policies["claude"]
	p.ModelScope = "opus"
	policies["claude"] = p
	if got := rankAuto(policies, cands, nil); got[0].ID != "claude/a" {
		t.Fatalf("Opus bound by Fable cap: %+v", got)
	}
	cands[0].WorkerLeases = 1
	if got := rankAuto(policies, cands, nil); got[0].ID != "codex/b" {
		t.Fatalf("worker cap ignored: %+v", got)
	}
	cands[1].CooldownUntil = now.Add(time.Hour).Unix()
	for _, got := range rankAuto(policies, cands, nil) {
		if got.Eligible {
			t.Fatalf("exhausted pool: %+v", got)
		}
	}
}

// Copilot, with no telemetry, scores a neutral 5, and Antigravity a fresh
// account's high score; both still go after a nearly spent plan account
// and after extra usage, because they are last-resort providers.
func TestAutoRankingLastResortGoesLast(t *testing.T) {
	now := time.Now()
	policies := map[string]selector.Policy{}
	for _, p := range []string{"claude", "codex", "agy", "copilot"} {
		policies[p] = selector.Policy{Now: now, Mode: state.ModeWorker, StaleAfter: 15 * time.Minute}
	}
	weekly := func(used float64, resetIn time.Duration) []state.Window {
		return []state.Window{{Kind: state.KindWeekly, UsedPct: used, ResetsAt: now.Add(resetIn).Unix(), ObservedAt: now.Unix()}}
	}
	cands := []selector.Candidate{
		{ID: "copilot/main", Enabled: true, HasCredential: true, LastResort: 2},
		{ID: "agy/main", Enabled: true, HasCredential: true, LastResort: 1, Windows: weekly(0, 2*time.Hour)},
		{ID: "claude/extra", Enabled: true, HasCredential: true, Windows: weekly(100, 50*time.Hour), ExtraUsage: "CAD 1.00 prepaid left"},
		{ID: "codex/low", Enabled: true, HasCredential: true, Windows: weekly(90, 100*time.Hour)},
	}
	var got []string
	for _, r := range rankAuto(policies, cands, nil) {
		got = append(got, r.ID)
	}
	if strings.Join(got, " ") != "codex/low claude/extra agy/main copilot/main" {
		t.Fatalf("order: %v", got)
	}
}

// A preferred provider's account goes first while it can take the session,
// whatever the scores; cost class, the long drain floor and eligibility
// still come before the preference.
func TestAutoRankingPrefersConfiguredProvider(t *testing.T) {
	now := time.Now()
	prefer := []string{"codex"}
	policies := map[string]selector.Policy{}
	for _, p := range []string{"claude", "codex", "agy"} {
		policies[p] = selector.Policy{Now: now, Mode: state.ModeInteractive, SwitchPct: 95, StaleAfter: 15 * time.Minute, WeeklyWeight: 5, FloorPct: 4}
	}
	weekly := func(used float64, resetIn time.Duration) []state.Window {
		return []state.Window{{Kind: state.KindWeekly, UsedPct: used, ResetsAt: now.Add(resetIn).Unix(), ObservedAt: now.Unix()}}
	}
	order := func(cands []selector.Candidate, prefer []string) string {
		var ids []string
		for _, r := range rankAuto(policies, cands, prefer) {
			ids = append(ids, r.ID)
		}
		return strings.Join(ids, " ")
	}
	// Claude's week ends in an hour with everything unspent, so it outscores Codex.
	cands := []selector.Candidate{
		{ID: "claude/soon", Enabled: true, HasCredential: true, Windows: weekly(0, time.Hour)},
		{ID: "agy/main", Enabled: true, HasCredential: true, Windows: weekly(0, 2*time.Hour)},
		{ID: "codex/slow", Enabled: true, HasCredential: true, Windows: weekly(50, 6*24*time.Hour)},
	}
	if got := order(cands, config.Default().Selection.Prefer); got != "claude/soon codex/slow agy/main" {
		t.Fatalf("default preference: %s", got)
	}
	if got := order(cands, nil); got != "claude/soon agy/main codex/slow" {
		t.Fatalf("by score alone: %s", got)
	}
	if got := order(cands, prefer); got != "codex/slow claude/soon agy/main" {
		t.Fatalf("with the preference: %s", got)
	}
	for _, tc := range []struct {
		prefer   []string
		decisive bool
	}{
		{nil, false},
		{prefer, true},
		{[]string{"claude"}, false},
		{[]string{"agy", "codex"}, true},
	} {
		pick := rankAuto(policies, cands, tc.prefer)[0]
		reason := describeAutoPick(pick, policies, cands, tc.prefer)
		if (reason == "preferred provider") != tc.decisive {
			t.Errorf("preference %v chose %s with reason %q", tc.prefer, pick.ID, reason)
		}
	}
	// At the long drain floor the session would be moved straight off it.
	cands[2].Windows = weekly(97, 6*24*time.Hour)
	if got := order(cands, prefer); got != "claude/soon agy/main codex/slow" {
		t.Fatalf("preferred account below the floor: %s", got)
	}
	// An interactive pick past switch_pct is nearly spent too: no preference,
	// so it competes on score, as it would with no preference set.
	for p, pol := range policies {
		pol.FloorPct = 0
		policies[p] = pol
	}
	if got, want := order(cands, prefer), order(cands, nil); got != want || strings.HasPrefix(got, "codex/") {
		t.Fatalf("nearly spent preferred account: %s, by score %s", got, want)
	}
	cands[2].Windows = weekly(90, 6*24*time.Hour)
	if got := order(cands, prefer); got != "codex/slow claude/soon agy/main" {
		t.Fatalf("preferred account with quota to spare: %s", got)
	}
	// A reset credit that is ready to be earned still goes first.
	credit := selector.Candidate{ID: "claude/credit", Enabled: true, HasCredential: true, Windows: weekly(98, 4*24*time.Hour), ResetCredits: 1, ResetCreditExpiry: now.Add(6 * time.Hour).Unix()}
	if got := rankAuto(policies, append([]selector.Candidate{credit}, cands...), prefer); got[0].ID != "claude/credit" || !got[0].ResetCreditReady || got[1].ID != "codex/slow" {
		t.Fatalf("ready reset credit against the preference: %+v", got)
	}
	cands[2].Windows = weekly(100, 6*24*time.Hour)
	if got := rankAuto(policies, cands, prefer); got[0].ID != "claude/soon" || got[2].Eligible {
		t.Fatalf("spent preferred account: %+v", got)
	}
	// A last resort stays last, preferred or not.
	cands[2] = selector.Candidate{ID: "codex/slow", Enabled: true, HasCredential: true, LastResort: 1, Windows: weekly(50, 6*24*time.Hour)}
	if got := order(cands, prefer); got != "claude/soon agy/main codex/slow" {
		t.Fatalf("preferred last resort: %s", got)
	}
}

func TestAutoRankingDrainsReadyResetCredit(t *testing.T) {
	now := time.Now()
	policies := map[string]selector.Policy{}
	for _, provider := range []string{"claude", "codex"} {
		policies[provider] = selector.Policy{
			Now: now, Mode: state.ModeInteractive, SwitchPct: 95,
			StaleAfter: 15 * time.Minute, WeeklyWeight: 5,
		}
	}
	weekly := func(used float64, resetIn time.Duration) state.Window {
		return state.Window{Kind: state.KindWeekly, UsedPct: used, ResetsAt: now.Add(resetIn).Unix(), ObservedAt: now.Unix()}
	}
	cands := []selector.Candidate{
		{ID: "claude/fresh", Enabled: true, HasCredential: true, Windows: []state.Window{weekly(2, 7*24*time.Hour)}},
		{ID: "codex/credit", Enabled: true, HasCredential: true, Windows: []state.Window{weekly(98, 4*24*time.Hour)}, ResetCredits: 1, ResetCreditExpiry: now.Add(30 * 24 * time.Hour).Unix()},
	}
	got := rankAuto(policies, cands, nil)
	if got[0].ID != "codex/credit" || !got[0].ResetCreditReady {
		t.Fatalf("auto should drain the redeemable credit first: %+v", got)
	}
}

func TestAutoEndToEnd(t *testing.T) {
	// Real CLI, database, worker trampoline, leases and retries; only the AI
	// executables are fakes. No accounts, credentials or quota outside temp dirs.
	dir := t.TempDir()
	bin := filepath.Join(dir, "aiq")
	build := testenv.GoCommand("build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	for _, tt := range []struct {
		name                  string
		claudeUsed, codexUsed float64
		rejectClaude          bool
		want                  string
		code                  int
		configProviders       []string // auto.providers
		flagProviders         string   // --providers
		useDefaults           bool
	}{
		{"claude available", 0, 100, false, "claude", 0, nil, "", false},
		{"codex available", 100, 0, false, "codex", 0, nil, "", false},
		{"both dry", 100, 100, false, "", 75, nil, "", false},
		{"retry across providers", 0, 50, true, "codex", 0, nil, "", false},
		{"flag leaves out the emptier pool", 0, 50, false, "codex", 0, nil, "codex", false},
		{"config leaves out the emptier pool", 0, 50, false, "codex", 0, []string{"codex"}, "", false},
		{"flag overrides config", 50, 0, false, "claude", 0, []string{"codex"}, "claude", false},
		{"no retry outside the set", 0, 50, true, "", 75, nil, "claude", false},
		{"default worker retries on Terra", 0, 50, true, "codex", 0, nil, "", true},
		{"default worker prefers Sonnet", 50, 0, false, "claude", 0, nil, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv("AIQ_CONFIG", filepath.Join(root, "config.toml"))
			t.Setenv("AIQ_DATA_DIR", root)
			cfg := config.Default()
			cfg.Daemon.Listen = "127.0.0.1:1"
			cfg.Worker.Retry = true
			cfg.Worker.WaitForSlotSeconds = 0
			cfg.Auto.Providers = tt.configProviders
			for _, p := range []string{"claude", "codex"} {
				path := filepath.Join(root, "fake-"+p)
				script := "#!/bin/sh\nprintf '%s\\n' \"$AIQ_PROVIDER/$AIQ_ACCOUNT\" \"$@\"\n"
				if p == "claude" && tt.rejectClaude {
					script = "#!/bin/sh\nprintf 'hit your usage limit\\n' >&2\nexit 1\n"
				}
				if err := os.WriteFile(path, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				if p == "claude" {
					cfg.Providers.Claude.Binary = path
				} else {
					cfg.Providers.Codex.Binary = path
				}
			}
			if err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			st, err := state.Open(filepath.Join(root, "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			for _, p := range []string{"claude", "codex"} {
				id := p + "/test"
				if err := st.AddAccount(state.Account{ID: id, Provider: p, Name: "test", Enabled: true, Native: true, Home: root}); err != nil {
					t.Fatal(err)
				}
				used := tt.claudeUsed
				if p == "codex" {
					used = tt.codexUsed
				}
				if err := st.UpsertWindow(state.Window{AccountID: id, Key: "weekly", Kind: state.KindWeekly, UsedPct: used, ResetsAt: time.Now().Add(time.Hour).Unix(), ObservedAt: time.Now().Unix()}); err != nil {
					t.Fatal(err)
				}
			}
			args := []string{"run", "auto", "-p", "do this thing"}
			if !tt.useDefaults {
				args = append(args, "--model-tier", "0", "--effort", "6")
			}
			if tt.flagProviders != "" {
				args = append(args, "--providers", tt.flagProviders)
			}
			cmd := exec.Command(bin, args...)
			cmd.Env = proc.SanitizeEnv(os.Environ(), "AIQ_BYPASS", "AIQ_MODE", "AIQ_WAIT", "AIQ_ACCOUNT", "AIQ_DEPTH", chainVar)
			out, err := cmd.CombinedOutput()
			code := 0
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			if code != tt.code {
				t.Fatalf("exit %d want %d: %s", code, tt.code, out)
			}
			if tt.want != "" {
				f, r, _ := parseAutoFlags(args[2:])
				r.applyDefaults(&f, cfg.Worker)
				if tt.useDefaults {
					model := map[string]string{"codex": "gpt-6.1-terra\n-c\nmodel_reasoning_effort=high", "claude": "sonnet\n--effort\nhigh"}
					if !strings.Contains(string(out), model[tt.want]) {
						t.Fatalf("lost the worker tier: %s", out)
					}
				}
				f.rest = r.args(tt.want)
				f, _ = modelFlags(tt.want, f)
				want := tt.want + "/test\n" + strings.Join(f.rest, "\n") + "\n"
				if !strings.Contains(string(out), want) {
					t.Fatalf("output %s lacks %q", out, want)
				}
			}
			leases, err := st.ListLeases()
			if err != nil || len(leases) != 0 {
				t.Fatalf("leaked worker lease: %+v %v", leases, err)
			}
		})
	}
}

// A long auto session moves only between the pools auto could choose from.
func TestAutoLongFallbackKeepsToTheProviders(t *testing.T) {
	cfg := config.Default()
	a := &app{cfg: cfg}
	if got := a.autoLongFallback("claude", runFlags{}); got != "claude,claude,codex,agy,copilot" {
		t.Errorf("no limit: %s", got)
	}
	if got := a.autoLongFallback("claude", runFlags{providers: []string{"claude", "codex"}}); got != "claude,claude,codex" {
		t.Errorf("flag: %s", got)
	}
	cfg.Auto.Providers = []string{"codex"}
	if got := a.autoLongFallback("codex", runFlags{}); got != "codex,codex" {
		t.Errorf("config: %s", got)
	}
}

func TestAutoTierDefaults(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		worker int
		want   string
	}{
		{nil, 3, "--model opus --effort high"},
		{[]string{"--long"}, 0, "--model opus --effort high"},
		{[]string{"--", "message"}, 2, "--model opus --effort high"},
		{[]string{"-p", "task"}, 2, "--model sonnet --effort high"},
		{[]string{"--print", "task"}, 0, "--model opus --effort xhigh"},
		{[]string{"-p", "task"}, 3, "--model haiku --effort medium"},
		{[]string{"-p", "task", "--model-tier=0"}, 3, "--model opus --effort xhigh"},
		{[]string{"-p", "task", "--effort=1"}, 2, "--model sonnet --effort low"},
	} {
		f, r, err := parseAutoFlags(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		r.applyDefaults(&f, config.Worker{ModelTier: tc.worker})
		got, err := modelFlags("claude", f)
		if err != nil || strings.Join(got.rest, " ") != tc.want {
			t.Errorf("%v, worker %d: got %v, %v", tc.args, tc.worker, got.rest, err)
		}
	}
}

func TestModelFlagsTierEffort(t *testing.T) {
	for _, tc := range []struct{ provider, input, want string }{
		{"claude", "", ""},
		{"claude", "-- --model fable", "--model fable"},
		{"claude", "--model-tier=0", "--model opus --effort xhigh"},
		{"claude", "--model-tier=0 -- --effort low", "--model opus --effort low"},
		{"claude", "--model-tier=3 -- --effort=high", "--model haiku --effort=high"},
		{"codex", "--model-tier=3", "--model gpt-6-luna -c model_reasoning_effort=medium"},
		{"codex", "--model-tier=1 -- -c model_reasoning_effort=low", "--model gpt-6.3-astra -c model_reasoning_effort=low"},
		{"codex", "--model-tier=0 -- --config=model_reasoning_effort=low", "--model gpt-6.3-astra --config=model_reasoning_effort=low"},
		{"agy", "--model-tier=0", "--model gemini-4-carbon-high"},
	} {
		got, err := modelFlags(tc.provider, parseRunFlags(strings.Fields(tc.input)))
		if err != nil || strings.Join(got.rest, " ") != tc.want {
			t.Errorf("%s %s: got %v, %v", tc.provider, tc.input, got.rest, err)
		}
	}
}
