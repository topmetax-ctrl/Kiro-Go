package billing

import "math"

// Usage is one request's token consumption split by billable kind. Input is
// the uncached part of the prompt only.
type Usage struct {
	Input        int64 `json:"input"`
	Output       int64 `json:"output"`
	CacheRead    int64 `json:"cacheRead"`
	CacheWrite5m int64 `json:"cacheWrite5m"`
	CacheWrite1h int64 `json:"cacheWrite1h"`
}

// UsageFromTotals converts the proxy's canonical usage figures into billable
// kinds. promptTotal INCLUDES the cache figures (every dialect the proxy
// parses is normalized that way). cacheWrite1h is the 1-hour subset of
// cacheWrite; the rest of cacheWrite, including writes whose tier the upstream
// did not report, is billed at the 5-minute rate, Anthropic's default TTL.
// Nil cache figures mean "not reported" and count as zero.
func UsageFromTotals(promptTotal, output int64, cacheRead, cacheWrite, cacheWrite1h *int64) Usage {
	cr := nonNeg(deref(cacheRead))
	cw := nonNeg(deref(cacheWrite))
	cw1 := nonNeg(deref(cacheWrite1h))
	if cw1 > cw {
		cw = cw1
	}
	return Usage{
		Input:        nonNeg(promptTotal - cr - cw),
		Output:       nonNeg(output),
		CacheRead:    cr,
		CacheWrite5m: cw - cw1,
		CacheWrite1h: cw1,
	}
}

// Charge is a priced request.
type Charge struct {
	// Model is the price row's primary model name (aliases resolve to it).
	Model   string  `json:"model"`
	Version int64   `json:"version"`
	Credits int64   `json:"credits"`
	Raw     float64 `json:"raw"`
}

// Quote prices actual usage. Credits are rounded up per request, so a ledger
// that sums integers never drifts and a request is never free by rounding.
func (b *Book) Quote(model string, u Usage) (Charge, error) {
	m, ok := b.Lookup(model)
	if !ok {
		return Charge{}, ErrNoPrice
	}
	raw := rawCredits(m.Multiplier, b.WeightsFor(m), u)
	return Charge{Model: m.Model, Version: b.Version, Credits: ceilCredits(raw), Raw: raw}, nil
}

// rawCredits is the one pricing formula, before rounding. Quote and Explain
// both use it, so an explanation can never disagree with a charge.
func rawCredits(multiplier float64, w PerKind, u Usage) float64 {
	return multiplier * (float64(nonNeg(u.Input))*w.Input +
		float64(nonNeg(u.Output))*w.Output +
		float64(nonNeg(u.CacheRead))*w.CacheRead +
		float64(nonNeg(u.CacheWrite5m))*w.CacheWrite5m +
		float64(nonNeg(u.CacheWrite1h))*w.CacheWrite1h)
}

// Token kinds as an Explanation names them.
const (
	KindInput        = "input"
	KindCacheRead    = "cacheRead"
	KindCacheWrite5m = "cacheWrite5m"
	KindCacheWrite1h = "cacheWrite1h"
	KindOutput       = "output"
)

// Line is one billable token kind of a priced request.
type Line struct {
	Kind   string  `json:"kind"`
	Tokens int64   `json:"tokens"`
	Weight float64 `json:"weight"`
	// Units is Tokens × Weight: the kind's credits before the model multiplier.
	Units float64 `json:"units"`
}

// Explanation is a charge shown step by step: each kind's tokens times its
// weight, the sum times the model multiplier (Raw), then rounded up (Credits).
// Lines lists only the kinds the request used, in a fixed order.
type Explanation struct {
	// Model is the price row's primary model name (aliases resolve to it).
	Model      string  `json:"model"`
	Version    int64   `json:"version"`
	Multiplier float64 `json:"multiplier"`
	Lines      []Line  `json:"lines"`
	Raw        float64 `json:"raw"`
	Credits    int64   `json:"credits"`
}

// Explain prices usage like Quote and also returns how the figure was reached.
// It is for read paths (usage history); the request path calls Quote.
func (b *Book) Explain(model string, u Usage) (Explanation, error) {
	m, ok := b.Lookup(model)
	if !ok {
		return Explanation{}, ErrNoPrice
	}
	w := b.WeightsFor(m)
	raw := rawCredits(m.Multiplier, w, u)
	ex := Explanation{Model: m.Model, Version: b.Version, Multiplier: m.Multiplier, Raw: raw, Credits: ceilCredits(raw), Lines: []Line{}}
	for _, k := range []struct {
		kind   string
		tokens int64
		weight float64
	}{
		{KindInput, u.Input, w.Input},
		{KindCacheRead, u.CacheRead, w.CacheRead},
		{KindCacheWrite5m, u.CacheWrite5m, w.CacheWrite5m},
		{KindCacheWrite1h, u.CacheWrite1h, w.CacheWrite1h},
		{KindOutput, u.Output, w.Output},
	} {
		if t := nonNeg(k.tokens); t > 0 {
			ex.Lines = append(ex.Lines, Line{Kind: k.kind, Tokens: t, Weight: k.weight, Units: float64(t) * k.weight})
		}
	}
	return ex, nil
}

// Estimate is the most a request can cost before it runs: every prompt token
// at the dearest prompt weight (a full 1-hour cache write costs more than a
// fresh read) plus the whole output budget. Strict quota reserves this much.
func (b *Book) Estimate(model string, promptTokens, maxOutput int64) (Charge, error) {
	m, ok := b.Lookup(model)
	if !ok {
		return Charge{}, ErrNoPrice
	}
	w := b.WeightsFor(m)
	raw := m.Multiplier * (float64(nonNeg(promptTokens))*w.maxPromptWeight() + float64(nonNeg(maxOutput))*w.Output)
	return Charge{Model: m.Model, Version: b.Version, Credits: ceilCredits(raw), Raw: raw}, nil
}

func ceilCredits(raw float64) int64 {
	if !(raw > 0) {
		return 0
	}
	// float64(math.MaxInt64) is 2^63. Converting anything at or above it to
	// int64 is undefined (it wraps negative on amd64), which would make a huge
	// estimate reserve nothing, so it saturates instead.
	if raw >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	// Absorb float noise so an exact integer product is not rounded up by one.
	return int64(math.Ceil(raw - 1e-9))
}

func deref(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func nonNeg(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}
