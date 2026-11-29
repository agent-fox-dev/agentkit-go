package anthropic

import (
	"net/http"

	sdk "github.com/anthropics/anthropic-sdk-go"

	"github.com/agent-fox-dev/agentkit-go/internal/envlookup"
)

// sdkClient is the official SDK client a request goes through: the one the
// caller configured, or one Resolve builds from the environment.
//
// transport, when set, is the request's own round tripper. It goes beneath
// any deployment wrapping, so Vertex still authorizes a request it carries.
func (c *client) sdkClient(override map[string]string, transport http.RoundTripper) (*sdk.Client, deployment, Env, error) {
	// The Env a provider resolves through: the explicit Options settings, then
	// a request's own overrides, then Options.Getenv (os.Getenv when nil).
	env := envlookup.Env{Set: map[string]string{}, Override: override, Getenv: c.opts.Getenv}
	if c.opts.Client != nil {
		return c.opts.Client, deployment{source: SourceDirect}, env, nil
	}
	if c.opts.VertexProject != "" {
		// An explicit project selects Vertex whatever the environment says.
		env.Set[VertexEnableVar] = "1"
		env.Set[VertexProjectVar] = c.opts.VertexProject
	}
	if c.opts.VertexLocation != "" {
		env.Set[VertexRegionVar] = c.opts.VertexLocation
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
