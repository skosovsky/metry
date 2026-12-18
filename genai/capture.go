package genai

import "context"

type captureKey struct{}
type captureLimits uint8

const (
	noBodies captureLimits = 1 << iota
	noRawReferences
)

// WithoutPayloads disables GenAI body capture and retrieval document lists
// for this branch. It does not change the tracker's identifier policy.
func WithoutPayloads(ctx context.Context) context.Context {
	return context.WithValue(ctx, captureKey{}, limitsFrom(ctx)|noBodies)
}

// WithoutRawReferences protects span references and machine labels in this
// branch. Combine with WithoutPayloads to exclude free text and embedded IDs.
func WithoutRawReferences(ctx context.Context) context.Context {
	return context.WithValue(ctx, captureKey{}, limitsFrom(ctx)|noRawReferences)
}

func limitsFrom(ctx context.Context) captureLimits {
	if ctx == nil {
		return 0
	}
	limits, _ := ctx.Value(captureKey{}).(captureLimits)
	return limits
}

// Each recording keeps its own immutable view, sharing only the underlying
// SDK, immutable options and the synchronized series budget.
func (t *Tracker) forContext(ctx context.Context) *Tracker {
	if t == nil {
		return nil
	}
	limits := limitsFrom(ctx)
	if limits&^t.cfg.limits == 0 {
		return t
	}
	local := *t
	local.cfg.limits |= limits
	return &local
}

func (c recorderConfig) rawReferences() bool {
	_, raw := c.PayloadPolicy().(rawPayloadPolicy)
	return raw && c.limits&noRawReferences == 0
}
