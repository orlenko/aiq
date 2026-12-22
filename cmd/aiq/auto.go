package main

import (
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/longrun"
	"github.com/orlenko/aiq/internal/selector"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/tier"
)

// modelFlags translates shared controls only after a provider is chosen.
func modelFlags(provider string, f runFlags) (runFlags, error) {
	if !tier.Known(provider) {
		return f, fmt.Errorf("no model tiers for provider %q", provider)
	}
	model, level := "", ""
	if f.modelTier != nil {
		if f.modelScope != "" {
			return f, fmt.Errorf("--model-tier determines quota scope; omit --model-scope")
		}
		if !tier.Has(provider, *f.modelTier) {
			return f, fmt.Errorf("%s has no tier-%d model", provider, *f.modelTier)
		}
		model = tier.Models[provider][*f.modelTier]
		// Explicitly override the user's default scoped cap for this model.
		f.modelScope = tier.Scopes[provider][*f.modelTier]
	}
	nativeEffort := false
	// A second model/effort could make quota selection disagree with execution.
	for i, arg := range f.rest {
		if arg == "--" {
			break
		}
		if f.modelTier != nil && (arg == "--model" || arg == "-m" || strings.HasPrefix(arg, "--model=") || strings.HasPrefix(arg, "-m=")) {
			return f, fmt.Errorf("use either --model-tier or a native model option")
		}
		if arg == "--effort" || strings.HasPrefix(arg, "--effort=") {
			nativeEffort = true
		}
		if provider == "codex" {
			var value string
			switch {
			case (arg == "-c" || arg == "--config") && i+1 < len(f.rest):
				value = f.rest[i+1]
			case strings.HasPrefix(arg, "--config="):
				value = strings.TrimPrefix(arg, "--config=")
			case strings.HasPrefix(arg, "-c") && len(arg) > 2:
				value = strings.TrimPrefix(arg[2:], "=")
			}
			key, _, _ := strings.Cut(value, "=")
			if f.modelTier != nil && strings.TrimSpace(key) == "model" {
				return f, fmt.Errorf("native config conflicts with --model-tier")
			}
			if strings.TrimSpace(key) == "model_reasoning_effort" {
				nativeEffort = true
			}
		}
	}
	if nativeEffort && f.effort > 0 {
		return f, fmt.Errorf("use either numeric --effort or a native effort option")
	}
	if f.modelTier != nil && f.effort == 0 && !nativeEffort {
		f.effort = tier.DefaultEffort[*f.modelTier]
	}
	if f.effort > 0 {
		level = tier.Efforts[provider][f.effort-1]
	}
	prefix := longrun.ModelArgs(provider, model, level)
	if provider == "codex" && len(f.rest) > 0 && (f.rest[0] == "exec" || f.rest[0] == "e") {
		f.rest = append(append([]string{f.rest[0]}, prefix...), f.rest[1:]...)
	} else {
		f.rest = append(prefix, f.rest...)
	}
	return f, nil
}

type autoRequest struct {
	print     bool
	prompt    string
	hasPrompt bool
}

func parseAutoFlags(args []string) (runFlags, autoRequest, error) {
	var r autoRequest
	var options []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-p" || arg == "--print":
			if r.hasPrompt || i+1 == len(args) {
				return runFlags{}, r, fmt.Errorf("auto -p requires one prompt")
			}
			i++
			r.print, r.hasPrompt, r.prompt = true, true, args[i]
		case arg == "--yolo":
			// Accepted for compatibility; auto always enables permission bypass.
		case arg == "--":
			if r.hasPrompt || len(args[i+1:]) != 1 {
				return runFlags{}, r, fmt.Errorf("auto accepts one literal prompt after --")
			}
			r.hasPrompt, r.prompt = true, args[i+1]
			i = len(args)
		default:
			options = append(options, arg)
			// Preserve option values, even if they resemble a portable flag.
			switch arg {
			case "--model-tier", "--effort", "--mode", "--wait", "--account", "--launcher", "--model-scope", "--providers":
				if i+1 < len(args) {
					i++
					options = append(options, args[i])
				}
			}
		}
	}
	f := parseRunFlags(options)
	if f.flagsErr != nil {
		return f, r, f.flagsErr
	}
	if len(f.rest) > 0 {
		return f, r, fmt.Errorf("unsupported auto argument %q; use -p for a task, or select a provider for native options", f.rest[0])
	}
	if f.account != "" || f.launcher != "" || f.next || f.takeover != 0 || f.fallback != "" || f.resumeSession != "" || f.nudge != "" || f.modelScope != "" {
		return f, r, fmt.Errorf("auto supports --model-tier, --effort, --providers, --mode, --wait, --inherit-auth-env, -p, and --yolo; account, launcher, and session controls require a provider")
	}
	// A takeover replays the launch arguments, so a first prompt would be
	// sent again to every successor.
	if f.long && r.hasPrompt {
		return f, r, fmt.Errorf("a long auto session takes no prompt; type it in the session")
	}
	if os.Getenv("AIQ_BYPASS") == "1" {
		return f, r, fmt.Errorf("auto requires routing; unset AIQ_BYPASS or select a provider")
	}
	return f, r, nil
}

// Apply defaults once, before ranking, so retries use the same tier.
func (r autoRequest) applyDefaults(f *runFlags, worker config.Worker) {
	if f.modelTier == nil {
		n := tier.Default
		if r.print {
			n = worker.ModelTier
		}
		f.modelTier = &n
	}
	if f.effort == 0 {
		f.effort = tier.DefaultEffort[*f.modelTier]
	}
}

// args is the CLI command line auto composes: the worker verb when -p was
// given, the permission bypass, and the prompt. Claude and Codex take the
// prompt after --; Antigravity and Copilot take it as the value of -p, and
// Copilot takes an interactive session's first prompt as the value of -i.
func (r autoRequest) args(provider string) []string {
	var args []string
	if provider == "copilot" && r.hasPrompt && !r.print {
		return []string{bypassFlag(provider), "-i", r.prompt}
	}
	if r.print {
		if provider == "agy" || provider == "copilot" {
			return append([]string{bypassFlag(provider)}, workerArgs(provider, r.prompt)...)
		}
		args = append(args, workerArgs(provider, "")[:1]...)
	}
	args = append(args, bypassFlag(provider))
	if r.hasPrompt {
		args = append(args, "--", r.prompt)
	}
	return args
}

// Rank each provider with its model scope, then compare across pools: cost
// class first, then the preferred providers (selection.prefer, earlier
// entries first), then the quota score, so within a provider the most
// perishable eligible quota is spent first. A nearly spent account (Low)
// gets no preference: it competes on score like an unlisted provider's. The
// requested tier is kept on every retry.
func rankAuto(policies map[string]selector.Policy, candidates []selector.Candidate, prefer []string) []selector.Ranked {
	preference := func(r selector.Ranked) int {
		provider, _, _ := strings.Cut(r.ID, "/")
		if i := slices.Index(prefer, provider); i >= 0 && !r.Low {
			return i
		}
		return len(prefer)
	}
	var ranked []selector.Ranked
	byID := map[string]selector.Candidate{}
	for provider, policy := range policies {
		var cands []selector.Candidate
		for _, c := range candidates {
			if strings.HasPrefix(c.ID, provider+"/") {
				cands = append(cands, c)
				byID[c.ID] = c
			}
		}
		ranked = append(ranked, selector.Rank(policy, cands)...)
	}
	cost := selector.CostOrder(ranked)
	sort.Slice(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if a.Eligible != b.Eligible {
			return a.Eligible
		}
		if ca, cb := cost(a), cost(b); ca != cb {
			return ca < cb
		}
		if a.BelowFloor != b.BelowFloor {
			return b.BelowFloor
		}
		ca, cb := byID[a.ID], byID[b.ID]
		provider, _, _ := strings.Cut(a.ID, "/")
		if policies[provider].Mode == state.ModeWorker {
			guarded := func(c selector.Candidate) bool { return c.InteractiveLeases > 0 && c.ResetCredits == 0 }
			if guarded(ca) != guarded(cb) {
				return !guarded(ca)
			}
		}
		if a.ResetCreditReady != b.ResetCreditReady {
			return a.ResetCreditReady
		}
		// Among accounts that can take the session, the provider preference
		// outranks the score. Ineligible ones are only listed, by score.
		if pa, pb := preference(a), preference(b); a.Eligible && pa != pb {
			return pa < pb
		}
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if ca.Priority != cb.Priority {
			return ca.Priority < cb.Priority
		}
		if ca.LastSelectedAt != cb.LastSelectedAt {
			return ca.LastSelectedAt < cb.LastSelectedAt
		}
		return a.ID < b.ID
	})
	return ranked
}

// autoProviders are the pools auto may use: --providers, else
// auto.providers from the config, else every provider.
func (a *app) autoProviders(f runFlags) []string {
	if f.providers != nil {
		return f.providers
	}
	if len(a.cfg.Auto.Providers) > 0 {
		return a.cfg.Auto.Providers
	}
	return config.Providers
}

// autoLongFallback is a long auto session's takeover order, kept to the
// pools auto was allowed to choose from.
func (a *app) autoLongFallback(provider string, f runFlags) string {
	allowed := a.autoProviders(f)
	var order []string
	for _, p := range strings.Split(a.longFallback(provider), ",") {
		if slices.Contains(allowed, p) {
			order = append(order, p)
		}
	}
	return strings.Join(order, ",")
}

// Use the same policy and candidates to see whether preference changed the
// winner. This keeps higher-priority rules (cost, floors, credits) intact.
func describeAutoPick(pick selector.Ranked, policies map[string]selector.Policy, candidates []selector.Candidate, prefer []string) string {
	if len(prefer) != 0 {
		without := rankAuto(policies, candidates, nil)
		if len(without) > 0 && without[0].ID != pick.ID {
			return "preferred provider"
		}
	}
	return describeRankedPick(pick)
}

func (a *app) selectAutoAccount(mode string, f runFlags, tried map[string]bool, nativePlan bool) (state.Account, []string, string, error) {
	now := time.Now()
	policies := map[string]selector.Policy{}
	var candidates []selector.Candidate
	var notes []string
	available, registered, tierless := 0, 0, 0
	loginProblems := map[string]bool{}
	allowed := a.autoProviders(f)
	for _, provider := range allowed {
		if _, err := a.binary(provider); err != nil {
			notes = append(notes, "Skipping "+provider+": "+err.Error())
			continue
		}
		if !tier.Has(provider, *f.modelTier) {
			notes = append(notes, fmt.Sprintf("Skipping %s: no tier-%d model", provider, *f.modelTier))
			tierless++
			continue
		}
		available++
		cands, err := a.pool.Candidates(provider)
		if err != nil {
			return state.Account{}, notes, "", err
		}
		registered += len(cands)
		for _, c := range cands {
			if !tried[c.ID] {
				candidates = append(candidates, c)
				if c.Enabled && (!c.HasCredential || c.Unavailable != "") {
					loginProblems[c.ID] = true
				}
			}
		}
		mf := f
		mf.modelScope = "" // the selected tier, not AIQ_MODEL_SCOPE, binds auto
		mf, err = modelFlags(provider, mf)
		if err != nil {
			return state.Account{}, notes, "", err
		}
		policyMode := mode
		if policyMode == state.ModeLong {
			policyMode = state.ModeInteractive
		}
		policy := a.pool.Policy(provider, policyMode, now)
		policy.ModelScope = mf.modelScope
		if mode == state.ModeLong {
			policy.FloorPct = a.cfg.Long.DrainPct
		}
		policies[provider] = policy
	}
	if available == 0 && tierless > 0 {
		return state.Account{}, notes, "", configErr("bad-flags", "no tier-%d model on %s", *f.modelTier, joinOr(allowed))
	}
	if available == 0 {
		return state.Account{}, notes, "", configErr("no-binary", "none of %s is available", joinOr(allowed))
	}
	if registered == 0 {
		return state.Account{}, notes, "", configErr("no-accounts", "no accounts registered for available providers")
	}
	token := "pool-exhausted"
	canWaitForQuota := false
	for _, r := range rankAuto(policies, candidates, a.cfg.Selection.Prefer) {
		if r.Eligible {
			acc, err := a.st.GetAccount(r.ID)
			if err != nil {
				return state.Account{}, notes, "", err
			}
			if nativePlan {
				if a.pool.UnreadableLogin(acc, now) != "" {
					loginProblems[acc.ID] = true
					continue
				}
				return acc, notes, "", nil
			}
			a.st.TouchSelected(acc.ID, now.Unix())
			return acc, notes, describeAutoPick(r, policies, candidates, a.cfg.Selection.Prefer), nil
		}
		if strings.HasPrefix(r.Reason, "at worker cap") {
			token = "at-worker-cap"
		}
		if !loginProblems[r.ID] && r.Reason != "disabled" {
			canWaitForQuota = true
		}
		notes = append(notes, fmt.Sprintf("Skipping %s — %s", r.ID, r.Reason))
	}
	if nativePlan && len(loginProblems) > 0 && !canWaitForQuota {
		return state.Account{}, nil, "", configErr("login-unavailable", "no usable sign-in on %s", joinOr(allowed))
	}
	if nativePlan && len(candidates) > 0 && !canWaitForQuota {
		return state.Account{}, nil, "", configErr("no-accounts", "no enabled accounts on %s", joinOr(allowed))
	}
	return state.Account{}, notes, "", poolDry(token, "no eligible account on %s for model tier %d", joinOr(allowed), *f.modelTier)
}
