package provider

import (
	"strings"

	"github.com/agent-fox-dev/agentkit-go/core"
)

// This file is the cost arithmetic, shared by every wire API.
//
// It is shared because every trap in it produces a WRONG NUMBER rather than an
// error. A wrong number is invisible: it does not fail a test that asserts the
// request succeeded, it does not appear in a log, and its only symptom is that
// the loop's cost budget gate fires early or late. Four
// independent implementations of this would be four chances to be silently
// wrong about money, and no way to notice.

// ServiceTier is a service tier's post-hoc cost multiplier.
type ServiceTier struct {
	Name       string
	Multiplier float64 // 1 for standard, 0.5 flex, 2 priority
}

// HasPrice reports whether any of the model's prices is non-zero. A nil
// model has none.
func HasPrice(m *core.Model) bool {
	return m != nil && (m.InputCostPerMillion != 0 || m.OutputCostPerMillion != 0 ||
		m.CacheReadCostPerMillion != 0 || m.CacheWriteCostPerMillion != 0)
}

// ComputeCost prices a usage against a model's catalog row. Rates are USD per
// 1M tokens.
//
// Two subtleties:
//
//  1. InputTokens must already be NET of cache reads and writes. This
//     function does not subtract, because it cannot tell a net value from a
//     gross one, and subtracting an already-net value understates cost as
//     silently as not subtracting a gross one overstates it. The netting is
//     the DECODER's job, at the one place that knows the wire convention: the
//     OpenAI family reports prompt_tokens inclusive of cached tokens and must
//     subtract; Anthropic reports input_tokens exclusive of both and must not.
//
//  2. 1h cache writes bill at 2x BASE INPUT, not at the cache-write rate.
//     CacheWrite1hTokens is a SUBSET of CacheWriteTokens, so the 5-minute
//     portion is the difference. Treating them as separate addends
//     double-counts every 1h write.
func ComputeCost(m *core.Model, u core.Usage) float64 {
	if m == nil {
		return 0
	}
	const perM = 1_000_000.0

	cw5m := u.CacheWriteTokens - u.CacheWrite1hTokens
	if cw5m < 0 {
		// A provider reporting more 1h writes than total writes is reporting
		// something we do not model. Bill the whole amount at the 1h rate
		// rather than crediting the caller a negative charge.
		cw5m = 0
	}

	cost := m.InputCostPerMillion*float64(u.InputTokens) +
		m.OutputCostPerMillion*float64(u.OutputTokens) +
		m.CacheReadCostPerMillion*float64(u.CacheReadTokens) +
		m.CacheWriteCostPerMillion*float64(cw5m) +
		m.InputCostPerMillion*2*float64(u.CacheWrite1hTokens)

	return cost / perM
}

// KnownServiceTier resolves a tier NAME a response reported to its
// multiplier: flex 0.5x, priority 2x, and the standard tier 1x.
//
// It exists for the served-tier case: a flex request can be served at
// standard, and the response says so in service_tier. Pricing with the
// CONFIGURED tier then halves a bill the vendor charged in full, silently.
// The lookup is by name because the configured ServiceTier carries only the
// name the caller asked for and the multiplier for that one name.
func KnownServiceTier(name string) (ServiceTier, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "default", "standard", "auto":
		return ServiceTier{Name: name, Multiplier: 1}, true
	case "flex":
		return ServiceTier{Name: name, Multiplier: 0.5}, true
	case "priority":
		return ServiceTier{Name: name, Multiplier: 2}, true
	}
	return ServiceTier{}, false
}

// ApplyServiceTier applies a service tier's multiplier to a computed cost. It
// is a separate call rather than a parameter of ComputeCost because the
// multiplier applies POST-HOC to the whole computed cost, cache reads and
// writes included, and the tier that applies is the one the response says
// served it, known only once the response is in.
func ApplyServiceTier(cost float64, t ServiceTier) float64 {
	if t.Multiplier == 0 {
		return cost
	}
	return cost * t.Multiplier
}

// BillingModel picks the model to bill: the one that actually SERVED the
// request.
//
// served is the model id the response named. When it differs from the
// requested id, lookup resolves the served model's catalog row and that row's
// prices are used; billed reports what to record in Usage.BilledModel. When a
// later event names the requested model again, calling this again with that id
// reprices BACK — which is why cost is computed once at the end of a stream
// from the final name, never incrementally per event.
//
// lookup may return nil for an unknown served model. That case bills at the
// REQUESTED model's rates and still records the served name, which is the
// least-wrong option: the alternative is billing a fallback-served response at
// zero.
func BillingModel(requested *core.Model, served string, lookup func(string) *core.Model) (m *core.Model, billed string) {
	if served == "" || requested == nil || served == requested.ID {
		return requested, ""
	}
	if lookup != nil {
		if row := lookup(served); row != nil {
			return row, served
		}
	}
	return requested, served
}
