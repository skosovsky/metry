package genai

import (
	"slices"
	"sync"

	"go.opentelemetry.io/otel/attribute"
)

const (
	usageSourceKey            = "metry.usage.source"
	overflowKey               = "metry.dimension.overflow"
	provenanceCount           = 3
	componentTokenTypeCount   = 3
	semanticDimensionCapacity = 3
	outcomeCount              = 3
	localBoundaryCount        = 2 // local agent and workflow
)

// metricDimensions normalizes inputs only; the metric SDK owns aggregation/export.
// Its combination cache is bounded per instrument and per tracker.
type metricDimensions struct {
	mu           sync.Mutex
	budget       int
	errorClasses int
	allowed      map[string]map[string]struct{}
	combinations map[string]map[attribute.Distinct]struct{}
}

func newMetricDimensions(profile Profile) *metricDimensions {
	allowed := make(map[string]map[string]struct{}, len(profile.Dimensions))
	for _, dimension := range profile.Dimensions {
		values := make(map[string]struct{}, len(dimension.Values))
		for _, value := range dimension.Values {
			values[value] = struct{}{}
		}
		allowed[dimension.Key] = values
	}
	classes := allowed[ErrorType]
	errors := len(classes)
	if _, ok := classes[unknownProviderName]; !ok {
		errors++
	}
	return &metricDimensions{errorClasses: errors,
		mu:           sync.Mutex{},
		budget:       profile.SeriesBudget,
		allowed:      allowed,
		combinations: make(map[string]map[attribute.Distinct]struct{}),
	}
}

func (d *metricDimensions) normalize(instrument string, attrs []attribute.KeyValue) []attribute.KeyValue {
	normalized := make([]attribute.KeyValue, 0, len(attrs))
	semantic := make([]attribute.KeyValue, 0, semanticDimensionCapacity)
	for _, attr := range attrs {
		key := string(attr.Key)
		if fixedDimension(instrument, key) {
			semantic = append(semantic, attr)
		} else {
			attr = d.normalizeValue(attr)
			if key == ErrorType {
				semantic = append(semantic, attr)
			}
		}
		normalized = append(normalized, attr)
	}
	set := attribute.NewSet(normalized...)
	d.mu.Lock()
	defer d.mu.Unlock()
	seen := d.combinations[instrument]
	if seen == nil {
		seen = make(map[attribute.Distinct]struct{})
		d.combinations[instrument] = seen
	}
	if _, exists := seen[set.Equivalent()]; exists {
		return normalized
	}
	reserve := d.overflowReserve(instrument)
	if instrument == CostMetricName {
		reserve = max(1, len(d.allowed[CostCurrency])) * provenanceCount
	}
	if len(seen) < d.budget-reserve {
		seen[set.Equivalent()] = struct{}{}
		return normalized
	}
	return overflowAttributes(instrument, semantic)
}

func fixedDimension(instrument, key string) bool {
	switch key {
	case DerivedCalculationKey, InvocationKindKey, ExecutionLocalityKey, TokenType, usageSourceKey, OperationStatus:
		return true
	case CostCurrency:
		return instrument == CostMetricName
	case OperationName:
		return instrument == InvokeAgentDurationMetricName || instrument == ClientInvokeAgentDurationMetricName
	}
	return false
}

func (d *metricDimensions) normalizeValue(attr attribute.KeyValue) attribute.KeyValue {
	if _, ok := d.allowed[string(attr.Key)][attr.Value.String()]; ok {
		return attr
	}
	if attr.Value.Type() == attribute.INT64 {
		return attr.Key.Int(0)
	}
	return attr.Key.String(unknownProviderName)
}

func overflowAttributes(instrument string, attrs []attribute.KeyValue) []attribute.KeyValue {
	attrs = append(attrs, attribute.Bool(overflowKey, true))
	switch instrument {
	case InputTokenUsageMetricName,
		OutputTokenUsageMetricName,
		EmbeddingsInputTokenUsageMetricName,
		InferenceDurationMetricName,
		EmbeddingsDurationMetricName:
		operation := unknownProviderName
		if instrument == EmbeddingsDurationMetricName || instrument == EmbeddingsInputTokenUsageMetricName {
			operation = profileEmbeddingsOperation
		}
		return append(
			attrs,
			attribute.String(ProviderName, unknownProviderName),
			attribute.String(OperationName, operation),
		)
	case ToolDurationMetricName:
		return append(attrs, attribute.String(ToolName, unknownProviderName))
	case ClientInvokeAgentDurationMetricName:
		return append(
			attrs,
			attribute.String(AgentName, unknownProviderName),
			attribute.String(ProviderName, unknownProviderName),
		)
	case InvokeAgentDurationMetricName:
		return append(attrs, attribute.String(AgentName, unknownProviderName))
	}
	return attrs
}

func errorCapacity(values []string) int {
	if slices.Contains(values, unknownProviderName) {
		return len(values)
	}
	return len(values) + 1
}

// A failed operation may have any real source or an absent measurement.
func tokenReserve(classes int) int { return provenanceCount + classes*(provenanceCount+1) }

func (d *metricDimensions) overflowReserve(instrument string) int {
	switch instrument {
	case InputTokenUsageMetricName, OutputTokenUsageMetricName, EmbeddingsInputTokenUsageMetricName:
		return tokenReserve(d.errorClasses)
	case TokenComponentUsageMetricName:
		return componentTokenTypeCount * provenanceCount
	case CostMetricName, VideoSecondsMetricName, VideoFramesMetricName,
		DerivedOutputTokensPerSecondMetricName, DerivedMeanOutputTokenIntervalMetricName:
		return provenanceCount
	case ToolDurationMetricName,
		InferenceDurationMetricName,
		ObservedOperationDurationMetricName,
		EmbeddingsDurationMetricName,
		ClientInvokeAgentDurationMetricName:
		return outcomeCount - 1 + d.errorClasses
	case InvokeAgentDurationMetricName:
		return localBoundaryCount * (outcomeCount - 1 + d.errorClasses)
	default:
		return 1
	}
}

func (t *Tracker) boundedMetricAttributes(instrument string, attrs []attribute.KeyValue) []attribute.KeyValue {
	if t.dimensions == nil {
		return attrs
	}
	return t.dimensions.normalize(instrument, attrs)
}
