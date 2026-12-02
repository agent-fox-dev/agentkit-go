package anthropic

import (
	"net/http"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"

	"github.com/agent-fox-dev/agentkit-go/internal/envlookup"
)

// sdkClient is the official SDK client a request goes through: the one the
// caller configured, or one Resolve builds from the environment.
//
// transport, when set, is the request's own round tripper. It goes beneath
// any deployment wrapping, so Vertex still authorizes a request it carries.
func (c *client) sdkClient(override map[string]string, transport http.RoundTripper) (*sdk.Client, deployment, Env, error) {
	env := c.env(override)
	if c.opts.Client != nil {
		return c.opts.Client, deployment{source: SourceDirect}, env, nil
	}
	ro := resolveOptions{httpClient: c.opts.HTTPClient, tokenSource: c.opts.VertexTokenSource,
		maxRetries: c.opts.MaxRetries, betas: c.opts.Betas, baseURL: c.opts.BaseURL}
	if transport != nil {
		ro.httpClient = &http.Client{Transport: transport}
	}
	sc, d, err := resolve(env, ro)
	if c.opts.VertexProject != "" && d.source == SourceVertex {
		// The option reached resolve under the variable's name; the project
		// is the option's, and a note naming the variable would mislead.
		d.projectVar = "Options.VertexProject"
	}
	return sc, d, env, err
}

// env is the Env a provider resolves through: the explicit Options settings,
// then a request's own overrides, then Options.Getenv (os.Getenv when nil).
func (c *client) env(override map[string]string) envlookup.Env {
	env := envlookup.Env{Set: map[string]string{}, Override: override, Getenv: c.opts.Getenv}
	if c.opts.VertexProject != "" {
		// An explicit project selects Vertex whatever the environment says.
		env.Set[VertexEnableVar] = "1"
		env.Set[VertexProjectVar] = c.opts.VertexProject
	}
	if c.opts.VertexLocation != "" {
		env.Set[VertexRegionVar] = c.opts.VertexLocation
	}
	return env
}

// target is where a request will go, as far as the provider can tell before
// the SDK client is built: the deployment, and whether it is the Anthropic
// API itself. A caller's own Client and a base URL override are not: either
// may be a gateway, which need not take what the API takes.
func (c *client) target() (Source, bool) {
	if c.opts.Client != nil {
		return SourceDirect, false
	}
	env := c.env(c.opts.Env)
	switch {
	case flagOn(env, VertexEnableVar):
		return SourceVertex, false
	case flagOn(env, BedrockEnableVar):
		return SourceBedrock, false
	}
	return SourceDirect, c.opts.BaseURL == "" && get(env, BaseURLVar) == ""
}
