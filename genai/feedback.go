package genai

import (
	"context"
	"math"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/internal/async"
	"github.com/skosovsky/metry/internal/genaiwire"
)

// RecordAsyncFeedback records delayed user feedback as a new span linked to the original interaction.
func (t *Tracker) RecordAsyncFeedback(
	ctx context.Context,
	handle metry.AsyncHandle,
	score float64,
	feedbackText string,
	opts ...LinkedSpanOption,
) error {
	t = t.forContext(ctx)
	spanContext, err := genaiwire.AsyncSpanContext(handle)
	if err != nil {
		return ErrInvalidAsyncHandle
	}
	if !spanContext.IsValid() {
		return nil
	}
	if math.IsNaN(score) || math.IsInf(score, 0) || len(feedbackText) > maxPayloadInputBytes ||
		!utf8.ValidString(feedbackText) {
		return invalidObservation("feedback", "invalid_or_out_of_bounds")
	}

	if !t.cfg.rawReferences() {
		ctx = async.WithLinkedAttributeFilter(ctx, func(v attribute.KeyValue) attribute.KeyValue {
			if v.Key == OperationPurpose && v.Value.Type() == attribute.STRING {
				return attribute.String(
					OperationPurpose,
					metadataWithConfig(OperationPurpose, v.Value.AsString(), t.cfg),
				)
			}
			return v
		})
	}
	spanOpts := append([]LinkedSpanOption{
		metry.WithLinkedAttributes(metry.FloatAttribute(EvaluationScore, score)),
	}, opts...)
	// Run host sanitization before creating telemetry owned by this call.
	if t.cfg.RecordPayloads() && feedbackText != "" {
		feedbackText = sanitizeTextWithConfig(feedbackText, t.cfg)
		feedbackText = truncateContextWithLimit(feedbackText, t.cfg.EventTextByteLimit())
	}

	return handle.RecordLinkedSpan(ctx, t.provider, "user_feedback", func(w metry.LinkedSpanWriter) error {
		if t.cfg.RecordPayloads() && feedbackText != "" {
			w.SetAttributes(
				metry.StringAttribute(
					EvaluationExplanation,
					feedbackText,
				),
			)
		}
		return nil
	}, spanOpts...)
}
