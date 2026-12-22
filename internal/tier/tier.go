// Package tier maps aiq's portable model tiers and effort levels to each
// provider's own names, so a choice made for one CLI can be restated for
// another.
package tier

// Models lists each provider's model for tiers 0 to 3. Tiers 0 and 1
// share a model on Claude, Codex and Antigravity. Their default efforts
// differ where supported. Of reads a shared model as tier 1.
// An empty name means the provider is skipped for that tier.
//
// Claude Code's aliases follow the current family (Opus and Sonnet 5.6,
// Haiku 5.5 on 2026-12-21). The others name versions,
// checked on 2026-10-10 against `codex`'s model list, `agy models` and
// `copilot help config` (Codex again on 2026-11-17, Antigravity's CLI
// catalog on 2026-11-30). gpt-6.3-astra was added on 2026-12-12, checked
// against the model catalog built into codex-cli 0.177.3: it needs
// codex-cli 0.177.0 or later, and 6.3 has no Sol, Terra or Luna. Update
// them when a newer model of a class ships.
var Models = map[string][4]string{
	"claude": {"opus", "opus", "sonnet", "haiku"},
	"codex":  {"gpt-6.3-astra", "gpt-6.3-astra", "gpt-6.1-terra", "gpt-6-luna"},
	// Antigravity retires 3.8 Flash without offering Flash-Lite in the CLI.
	"agy": {"gemini-4-carbon-high", "gemini-4-carbon-high", "gemini-4-hydrogen-high", ""},
	// Copilot offers no model newer than these.
	"copilot": {"gpt-6-astra", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna"},
}

// Default is the interactive and long-session auto tier.
const Default = 1

// Legacy maps models a table once named to their tier, so sessions started
// on them keep their class and are moved to the current model when they
// are restarted. An Antigravity entry names the model without its effort
// suffix when it comes in several levels.
var Legacy = map[string]map[string]int{
	"codex": {
		"gpt-6-astra": 0, "gpt-6.2-astra": 0,
		"gpt-5.6-sol": 1, "gpt-6-sol": 1, "gpt-6.1-sol": 1, "gpt-6.2-sol": 1,
		"gpt-5.6-terra": 2,
		"gpt-5.6-luna":  3,
	},
	"agy": {
		"claude-opus-4-6-thinking": 2, "claude-opus-5-5": 1, "claude-sonnet-5-5": 2,
		"gemini-4-argon": 1, "gemini-4-neon": 1, "gemini-3.8-flash": 3,
	},
}

// DefaultEffort gives each tier its portable level when none was requested.
var DefaultEffort = [4]int{4, 3, 3, 2} // xhigh, high, high, medium

// Scopes are the quota-scope names of the tiers, where they differ from the
// model name. Antigravity's tier models all draw on the account's main
// windows (no scope).
var Scopes = map[string][4]string{
	"claude":  Models["claude"],
	"codex":   {"astra", "astra", "terra", "luna"},
	"agy":     {},
	"copilot": Models["copilot"],
}

// Efforts lists effort levels 1 to 6 as each provider spells them. The
// upper levels map to xhigh in Antigravity, subject to model support.
var Efforts = map[string][6]string{
	"claude":  {"low", "medium", "high", "xhigh", "max", "ultracode"},
	"codex":   {"low", "medium", "high", "xhigh", "max", "ultra"},
	"agy":     {"low", "medium", "high", "xhigh", "xhigh", "xhigh"},
	"copilot": {"low", "medium", "high", "xhigh", "max", "max"},
}

// Has reports whether the provider has a model at tier n.
func Has(provider string, n int) bool {
	return n >= 0 && n < 4 && Models[provider][n] != ""
}

// Of returns the tier of a provider's model, current or legacy, or -1. A
// model that fills both tier 0 and the default tier reads as the default:
// most sessions on it were started without a tier, and a move to another
// provider should not raise them to its frontier model.
func Of(provider, model string) int {
	if model == "" {
		return -1
	}
	// Fable remains a native choice. It translates as tier 0 but is
	// deliberately absent from Legacy so a Claude restart keeps Fable.
	if provider == "claude" && model == "fable" {
		return 0
	}
	if Models[provider][Default] == model {
		return Default
	}
	for i, m := range Models[provider] {
		if m == model {
			return i
		}
	}
	if n, ok := Legacy[provider][model]; ok {
		return n
	}
	return -1
}

// Current returns the model that replaces a legacy one, or model itself.
// Antigravity's suffixed names go through longrun, which keeps their level.
func Current(provider, model string) string {
	if n, ok := Legacy[provider][model]; ok && Has(provider, n) {
		return Models[provider][n]
	}
	return model
}

// EffortOf returns the 1-based effort level of a provider's spelling, or 0.
func EffortOf(provider, level string) int {
	for i, l := range Efforts[provider] {
		if l == level {
			return i + 1
		}
	}
	return 0
}

// Known reports whether the provider has a tier table.
func Known(provider string) bool {
	_, ok := Models[provider]
	return ok
}
