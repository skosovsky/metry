package async

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
)

// LinkedAttributeFilter applies to start attributes before the SDK sampler
// sees the linked span. The calling instrumentation owns the policy.
type LinkedAttributeFilter func(attribute.KeyValue) attribute.KeyValue

type filterKey struct{}

func WithLinkedAttributeFilter(ctx context.Context, filter LinkedAttributeFilter) context.Context {
	return context.WithValue(ctx, filterKey{}, filter)
}

func LinkedFilter(ctx context.Context) LinkedAttributeFilter {
	if ctx == nil {
		return nil
	}
	filter, _ := ctx.Value(filterKey{}).(LinkedAttributeFilter)
	return filter
}
