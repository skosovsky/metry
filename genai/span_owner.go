package genai

import (
	"context"
	"errors"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

var (
	// ErrSpanPermission indicates a missing grant, a mismatch on an active
	// grant, or an unsupported tracer provider.
	ErrSpanPermission = errors.New("genai: missing or mismatched span permission")
	// ErrInactiveSpan means the owner span is no longer recording or was sampled out.
	ErrInactiveSpan = errors.New("genai: span is not recording")
)

// CacheObservation is host cache evidence. A miss is distinct from absent evidence.
type CacheObservation struct {
	Hit    bool
	Source string
}

// SpanEnrichment carries no policy, provider label, outcome or measurements.
type SpanEnrichment struct {
	Payload Payload
	Cache   *CacheObservation
}

// SpanEnricher grants access to one host span with the owner's policy.
// Keep it separate from propagated contexts. The zero value grants nothing.
type SpanEnricher struct {
	target trace.Span
	cfg    recorderConfig
}

// StartHostSpan replaces the host's tracer.Start at the consent boundary.
// The host owns the returned SDK span, including End. Only the separate
// capability permits enrichment. There is no grant for an arbitrary span.
func (t *Tracker) StartHostSpan(
	ctx context.Context,
	scope, name string,
	opts ...trace.SpanStartOption,
) (context.Context, trace.Span, *SpanEnricher, error) {
	t = t.forContext(ctx)
	if t == nil || t.provider == nil {
		return ctx, nil, nil, ErrProviderRequired
	}
	// Only the concrete SDK guarantees a fresh recording target here. A
	// caller-supplied tracer could simply return the parent's span.
	tp, ok := t.provider.SDK().TracerProvider.(*sdktrace.TracerProvider)
	if !ok || tp == nil {
		return ctx, nil, nil, ErrSpanPermission
	}
	tracer := tp.Tracer(scope)
	ctx, span := tracer.Start(ctx, name, opts...) //nolint:spancheck // Host ends span.
	grant := &SpanEnricher{target: span, cfg: t.cfg}
	return ctx, span, grant, nil //nolint:spancheck // Host ends span.
}

// Apply prepares a single write under the owner's policy. The owner must
// finish all calls before ending the span. Sanitizer panics propagate.
// For a non-nil target, inactivity of the bound span precedes identity checks.
func (g *SpanEnricher) Apply(target trace.Span, change SpanEnrichment) error {
	if g == nil || g.target == nil || target == nil {
		return ErrSpanPermission
	}
	if !g.target.IsRecording() {
		return ErrInactiveSpan
	}
	// Recording Go SDK spans have pointer identity. Matching IDs alone
	// would let a wrapper redirect SetAttributes.
	if g.target != target {
		return ErrSpanPermission
	}
	cfg := g.cfg
	attrs, err := buildPayloadAttributes(change.Payload, cfg)
	if err != nil {
		return err
	}
	// Unlike a new operation, a host span may already carry a true marker.
	for _, a := range attrs {
		key := payloadTruncationKey(string(a.Key))
		if key != "" && !slices.ContainsFunc(attrs, func(kv attribute.KeyValue) bool { return string(kv.Key) == key }) {
			attrs = append(attrs, attribute.Bool(key, false))
		}
	}
	if cache := change.Cache; cache != nil {
		attrs = append(
			attrs,
			attribute.Bool(CacheHit, cache.Hit),
			attribute.String(RetrievalSource, referenceWithConfig(cache.Source, cfg)),
		)
	}
	if !target.IsRecording() {
		return ErrInactiveSpan
	}
	if len(attrs) != 0 {
		target.SetAttributes(attrs...)
	}
	return nil
}
