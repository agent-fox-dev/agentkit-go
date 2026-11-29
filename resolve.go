package agentkit

import (
	"slices"

	"github.com/agent-fox-dev/agentkit-go/catalog"
	"github.com/agent-fox-dev/agentkit-go/core"
	"github.com/agent-fox-dev/agentkit-go/internal/envlookup"
	"github.com/agent-fox-dev/agentkit-go/provider/anthropic"
	"github.com/agent-fox-dev/agentkit-go/provider/ollama"
	"github.com/agent-fox-dev/agentkit-go/provider/openrouter"
)

// Resolution is what a Config resolves to: the provider, the model and the
// effort an agent runs with, and the client it calls. Resolve returns one
// without building an agent, and Agent.Resolution reports the one an agent was
// built with.
type Resolution struct {
	// Provider is the canonical provider name: one of catalog.Providers.
	Provider string
	// Tier is the tier Config.Model named, or empty when it named a model id.
	Tier catalog.Tier
	// Model is the catalog row, or the provider's fallback row for an id the
	// catalog does not list. Model.ID is the id the vendor receives.
	Model core.Model
	// Effort is the effort requested, normalized: the explicit one, else the
	// tier's, else empty, which sends none.
	Effort Effort
	// Listed reports whether Model is a catalog row and not a fallback.
	Listed bool
	// Client is the client a run calls: Config.Client when it was set, else the
	// one built for Provider.
	Client core.ProviderClient
}

// Resolve turns the selection fields of cfg (Client, Provider, Model, Effort,
// Env and Getenv) into what New would run: the catalog's choice for the
// provider, model and effort, and the client to call.
//
// It makes no request and keeps no state, and every call builds a new client.
// It reads no variable itself: with Config.Client nil, the chosen provider's
// own constructor looks up that provider's credential and endpoint (Env first,
// then Getenv, or the process environment when Getenv is nil; an empty value is
// unset), and no other provider's code runs. A credential that is missing, or
// an endpoint the provider cannot use, is an error here, before any run. A
// host that cannot be reached is not: that is found by the first request.
//
// The errors of catalog.Select and of the provider's constructor are returned
// unchanged, so errors.Is matches catalog.ErrUnknownProvider, catalog.ErrNoModel,
// catalog.ErrUnknownEffort, openrouter.ErrNoAPIKey and anthropic.ErrNoCredentials,
// and the message names the value or the variable. The catalog's are returned
// even when Config.Client is set, which Resolve then returns as it is, reading
// no variable.
func Resolve(cfg Config) (Resolution, error) {
	sel, err := catalog.Select(cfg.Provider, cfg.Model, cfg.Effort)
	if err != nil {
		return Resolution{}, err
	}
	res := Resolution{Provider: sel.Provider, Tier: sel.Tier, Model: sel.Model,
		Effort: sel.Effort, Listed: sel.Listed, Client: cfg.Client}
	if res.Client != nil {
		return res, nil
	}
	if res.Client, err = buildClient(sel, cfg); err != nil {
		return Resolution{}, err
	}
	return res, nil
}

// wiring is what the root package knows of one provider.
type wiring struct {
	// build builds the provider's client from the cfg's variables, and returns
	// the constructor's error as it is.
	build func(m core.Model, cfg Config) (core.ProviderClient, error)
	// api is the API constant of the package build builds from; a run on such
	// a client reports it.
	api core.API
	// zeroCostUnknown reports whether a turn that cost nothing on a row with no
	// price is one whose cost no one could say, given whether the vendor
	// reported a cost of its own. Nil means zero is the price.
	zeroCostUnknown func(vendorReported bool) bool
}

// providers is the wiring of every catalog provider. Anthropic reports no
// cost of its own, so a row with no price is all there is to go on;
// OpenRouter's reported cost is authoritative, so only a response that left it
// out is unknown; on Ollama, which runs on the embedder's hardware, zero is
// the price.
var providers = map[string]wiring{
	catalog.ProviderAnthropic: {
		build: func(m core.Model, cfg Config) (core.ProviderClient, error) {
			// The provider resolves its deployment on every request, so a
			// credential that is missing is only found on the first one.
			// Resolving once here, over the same lookup, finds it at
			// construction instead; the SDK client it builds is not kept, and
			// the provider is built from the variables, as an embedder's own
			// would be.
			if _, _, err := anthropic.Resolve(envlookup.Env{Set: cfg.Env, Getenv: cfg.Getenv}); err != nil {
				return nil, err
			}
			return anthropic.Provider(m, anthropic.Options{Env: cfg.Env, Getenv: cfg.Getenv}), nil
		},
		api:             anthropic.API,
		zeroCostUnknown: func(bool) bool { return true },
	},
	catalog.ProviderOpenRouter: {
		build: func(m core.Model, cfg Config) (core.ProviderClient, error) {
			return openrouter.New(m, openrouter.Options{Env: cfg.Env, Getenv: cfg.Getenv})
		},
		api:             openrouter.API,
		zeroCostUnknown: func(vendorReported bool) bool { return !vendorReported },
	},
	catalog.ProviderOllama: {
		build: func(m core.Model, cfg Config) (core.ProviderClient, error) {
			c, err := ollama.New(m, ollama.Options{Env: cfg.Env, Getenv: cfg.Getenv})
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		api: ollama.API,
	},
}

// wiringOf is the wiring of the named provider; a name the catalog does not
// list gets Anthropic's client.
func wiringOf(provider string) wiring {
	if w, ok := providers[provider]; ok {
		return w
	}
	return providers[catalog.ProviderAnthropic]
}

// buildClient builds the client of the selected provider from the cfg's
// variables, and returns the constructor's error as it is.
func buildClient(sel catalog.Selection, cfg Config) (core.ProviderClient, error) {
	return wiringOf(sel.Provider).build(sel.Model, cfg)
}

// providerAPI is the API constant of the package buildClient builds a client
// from for the named provider; a run on such a client reports it.
func providerAPI(provider string) core.API { return wiringOf(provider).api }

// cloneModel returns m sharing nothing with it: the effort map, the values it
// points to and the capability bytes are copied.
func cloneModel(m core.Model) core.Model {
	if m.Efforts != nil {
		efforts := make(map[core.Effort]*string, len(m.Efforts))
		for k, v := range m.Efforts {
			if v != nil {
				s := *v
				v = &s
			}
			efforts[k] = v
		}
		m.Efforts = efforts
	}
	m.Compat = slices.Clone(m.Compat)
	return m
}
