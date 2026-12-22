package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/orlenko/aiq/internal/config"
	"github.com/orlenko/aiq/internal/provider/agy"
	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/tier"
)

// nativeRoute is aiq's account decision before a caller opens its own native
// transport. No prompt, environment, path to the account home or credential
// travels over this interface. The caller launches the named account exactly.
type nativeRoute struct {
	Version int    `json:"version"`
	Error   string `json:"error,omitempty"`

	Provider string `json:"provider,omitempty"`
	Account  string `json:"account,omitempty"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
	Scope    string `json:"scope,omitempty"`
}

func cmdRoute(args []string) error {
	route, err := planNativeRoute(args)
	if err != nil {
		route.Error = refusalToken(err)
		if route.Error == "" {
			route.Error = "unavailable"
		}
	}
	route.Version = 1
	if writeErr := json.NewEncoder(os.Stdout).Encode(route); writeErr != nil {
		return writeErr
	}
	return err
}

func planNativeRoute(args []string) (nativeRoute, error) {
	var supported []string
	excluded := map[string]bool{}
	for len(args) > 0 {
		if len(args) < 2 {
			return nativeRoute{}, configErr("bad-flags", "route requires a value for each option")
		}
		option, value := args[0], args[1]
		args = args[2:]
		switch option {
		case "--supported":
			var err error
			supported, err = config.ParseProviders(value)
			if err != nil {
				return nativeRoute{}, configErr("bad-flags", "--supported: %v", err)
			}
		case "--exclude":
			provider, name, ok := strings.Cut(value, "/")
			if !ok || !knownProvider(provider) || name == "" {
				return nativeRoute{}, configErr("bad-flags", "--exclude expects provider/account")
			}
			excluded[value] = true
		default:
			return nativeRoute{}, configErr("bad-flags", "route accepts --supported and --exclude")
		}
	}
	flags, request, err := parseAutoFlags(nil)
	if err != nil {
		return nativeRoute{}, configErr("bad-flags", "%v", err)
	}
	a, err := openApp()
	if err != nil {
		return nativeRoute{}, err
	}
	defer a.close()
	request.applyDefaults(&flags, a.cfg.Worker)
	if supported != nil {
		for _, provider := range a.autoProviders(flags) {
			if slices.Contains(supported, provider) {
				flags.providers = append(flags.providers, provider)
			}
		}
		if len(flags.providers) == 0 {
			return nativeRoute{}, configErr("no-provider", "none of the client's providers is enabled for auto routing")
		}
	}
	account, _, _, err := a.selectAutoAccount(state.ModeInteractive, flags, excluded, true)
	if err != nil {
		return nativeRoute{}, err
	}
	provider := account.Provider
	model := tier.Models[provider][*flags.modelTier]
	effort := tier.Efforts[provider][flags.effort-1]
	if provider == "agy" {
		// ACP takes the catalog id, which already includes the thought level.
		model = agy.ModelArgs(model, effort)[1]
		effort = ""
	}
	return nativeRoute{Provider: provider, Account: account.ID, Model: model, Effort: effort, Scope: tier.Scopes[provider][*flags.modelTier]}, nil
}
