package genai

import (
	"errors"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry"
)

var (
	// ErrProviderRequired is returned when NewTrackerFromProvider is called with a nil provider.
	ErrProviderRequired = errors.New("genai: provider is required")
)

// Tracker owns GenAI recorder config, metric instruments, and the tracer used for tool spans.
type Tracker struct {
	dimensions *metricDimensions
	cfg        recorderConfig
	metrics    *metricsHolder
	tracer     trace.Tracer
	provider   *metry.Provider
}

type metricsHolder struct {
	EmbeddingsInputTokenUsage      metric.Int64Histogram
	ClientInvokeAgentDuration      metric.Float64Histogram
	EmbeddingsDuration             metric.Float64Histogram
	InputTokenUsage                metric.Int64Histogram
	OutputTokenUsage               metric.Int64Histogram
	TokenComponentUsage            metric.Int64Histogram
	InferenceDuration              metric.Float64Histogram
	ObservedOperationDuration      metric.Float64Histogram
	InvokeAgentDuration            metric.Float64Histogram
	Cost                           metric.Float64Counter
	TTFT                           metric.Float64Histogram
	DerivedOutputTokensPerSecond   metric.Float64Histogram
	DerivedMeanOutputTokenInterval metric.Float64Histogram
	VideoSeconds                   metric.Float64Histogram
	VideoFrames                    metric.Int64Histogram
	ToolDuration                   metric.Float64Histogram
}

// NewTrackerFromProvider creates a GenAI tracker using the provider meter and tracer.
func NewTrackerFromProvider(p *metry.Provider, opts ...Option) (*Tracker, error) {
	if p == nil {
		return nil, ErrProviderRequired
	}
	cfg := buildRecorderConfig(opts...)
	if configErr := validateRecorderConfig(cfg); configErr != nil {
		return nil, configErr
	}
	deps := p.SDK()
	meter := deps.MeterProvider.Meter("metry/genai",
		metric.WithInstrumentationVersion("semconv-genai-0.1.0+metry-v1"),
		metric.WithSchemaURL("https://opentelemetry.io/schemas/semconv-genai-dev/0.1.0-dev"))
	tracer := deps.TracerProvider.Tracer("metry/genai",
		trace.WithInstrumentationVersion("semconv-genai-0.1.0+metry-v1"),
		trace.WithSchemaURL("https://opentelemetry.io/schemas/semconv-genai-dev/0.1.0-dev"))

	holder, err := newMetricsHolder(meter)
	if err != nil {
		return nil, err
	}

	return &Tracker{
		dimensions: newMetricDimensions(cfg.profile),
		cfg:        cfg,
		metrics:    holder,
		tracer:     tracer,
		provider:   p,
	}, nil
}

func validatePolicyDeclaration(cfg recorderConfig) error {
	var identity string
	switch cfg.PayloadPolicy().(type) {
	case rawPayloadPolicy:
		identity = profileRawPolicy
	case hashPayloadPolicy:
		identity = profileHashPolicy
	case redactPayloadPolicy:
		identity = profileRedactPolicy
	default:
		// Custom policies are declared and implemented by the host. Their
		// semantics cannot be inferred through the PayloadPolicy interface.
		return nil
	}
	if cfg.profile.PayloadPolicyID != identity {
		return invalidObservation("policy", "declaration_mismatch")
	}
	return nil
}

//nolint:funlen // Sequential OTel instrument registration; splitting would obscure error handling.
func newMetricsHolder(meter metric.Meter) (*metricsHolder, error) {
	tokens := metric.WithExplicitBucketBoundaries(
		1,
		4,
		16,
		64,
		256,
		1024,
		4096,
		16384,
		65536,
		262144,
		1048576,
		4194304,
		16777216,
		67108864,
	)
	client := metric.WithExplicitBucketBoundaries(
		0.01,
		0.02,
		0.04,
		0.08,
		0.16,
		0.32,
		0.64,
		1.28,
		2.56,
		5.12,
		10.24,
		20.48,
		40.96,
		81.92,
	)
	agent := metric.WithExplicitBucketBoundaries(
		0.1,
		0.2,
		0.4,
		0.8,
		1.6,
		3.2,
		6.4,
		12.8,
		25.6,
		51.2,
		102.4,
		204.8,
		409.6,
		900,
		1800,
		3600,
		7200,
		14400,
		43200,
		86400,
	)
	tokenUsage, err := meter.Int64Histogram(
		InputTokenUsageMetricName,
		metric.WithUnit("{token}"),
		metric.WithDescription("Input tokens per inference."),
		tokens,
	)
	if err != nil {
		return nil, err
	}
	outputTokenUsage, err := meter.Int64Histogram(
		OutputTokenUsageMetricName,
		metric.WithUnit("{token}"),
		metric.WithDescription("Output tokens per inference."),
		tokens,
	)
	if err != nil {
		return nil, err
	}
	embeddingTokens, err := meter.Int64Histogram(
		EmbeddingsInputTokenUsageMetricName,
		metric.WithUnit("{token}"),
		metric.WithDescription("Input tokens per embeddings operation."),
		tokens,
	)
	if err != nil {
		return nil, err
	}
	tokenComponentUsage, err := meter.Int64Histogram(
		TokenComponentUsageMetricName,
		metric.WithUnit("{token}"),
		metric.WithDescription("Token components per operation."),
		tokens,
	)
	if err != nil {
		return nil, err
	}
	observedOperationDuration, err := meter.Float64Histogram(
		ObservedOperationDurationMetricName,
		metric.WithUnit("s"),
		metric.WithDescription("Local, completed or custom operation duration."),
		client,
	)
	if err != nil {
		return nil, err
	}
	invocationDuration, err := meter.Float64Histogram(
		InvokeAgentDurationMetricName,
		metric.WithUnit("s"),
		metric.WithDescription("Local agent or workflow duration."),
		agent,
	)
	if err != nil {
		return nil, err
	}
	remoteAgent, err := meter.Float64Histogram(
		ClientInvokeAgentDurationMetricName,
		metric.WithUnit("s"),
		metric.WithDescription("Remote agent duration."),
		client,
	)
	if err != nil {
		return nil, err
	}
	operationDuration, err := meter.Float64Histogram(
		InferenceDurationMetricName,
		metric.WithUnit("s"),
		metric.WithDescription("Client inference duration."),
		client,
	)
	if err != nil {
		return nil, err
	}
	embeddings, err := meter.Float64Histogram(
		EmbeddingsDurationMetricName,
		metric.WithUnit("s"),
		metric.WithDescription("Client embeddings duration."),
		client,
	)
	if err != nil {
		return nil, err
	}
	cost, err := meter.Float64Counter(
		CostMetricName,
		metric.WithDescription("Custom GenAI cost counter."),
	)
	if err != nil {
		return nil, err
	}
	ttft, err := meter.Float64Histogram(
		TTFTMetricName,
		metric.WithUnit("s"),
		metric.WithDescription("Client-observed time to first token."),
		metric.WithExplicitBucketBoundaries(
			0.001,
			0.005,
			0.01,
			0.02,
			0.04,
			0.06,
			0.08,
			0.1,
			0.25,
			0.5,
			0.75,
			1.0,
			2.5,
			5.0,
			7.5,
			10.0,
		),
	)
	if err != nil {
		return nil, err
	}
	derivedOutputTokensPerSecond, err := meter.Float64Histogram(
		DerivedOutputTokensPerSecondMetricName,
		metric.WithUnit("{token}/s"),
		metric.WithDescription(
			"Derived output token rate: output_tokens / (duration - TTFT), not measured chunk throughput.",
		),
		metric.WithExplicitBucketBoundaries(0.25, 0.5, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512),
	)
	if err != nil {
		return nil, err
	}
	derivedMeanOutputTokenInterval, err := meter.Float64Histogram(
		DerivedMeanOutputTokenIntervalMetricName,
		metric.WithUnit("s"),
		metric.WithDescription(
			"Derived mean output token interval: (duration - TTFT) / (output_tokens - 1), not measured inter-chunk latency.",
		),
		metric.WithExplicitBucketBoundaries(0.01, 0.025, 0.05, 0.075, 0.1, 0.15, 0.2, 0.3, 0.4, 0.5, 0.75, 1.0, 2.5),
	)
	if err != nil {
		return nil, err
	}
	videoSeconds, err := meter.Float64Histogram(
		VideoSecondsMetricName,
		metric.WithUnit("s"),
		metric.WithDescription("Custom video duration per GenAI interaction."),
		metric.WithExplicitBucketBoundaries(0.25, 0.5, 1, 2, 4, 8, 16, 32, 64, 128, 256),
	)
	if err != nil {
		return nil, err
	}
	videoFrames, err := meter.Int64Histogram(
		VideoFramesMetricName,
		metric.WithUnit("{frame}"),
		metric.WithDescription("Custom video frame count per GenAI interaction."),
		metric.WithExplicitBucketBoundaries(1, 4, 16, 64, 256, 1024, 4096, 16384),
	)
	if err != nil {
		return nil, err
	}
	toolDuration, err := meter.Float64Histogram(
		ToolDurationMetricName,
		metric.WithUnit("s"),
		metric.WithDescription("Tool execution duration observed by metry."),
		client,
	)
	if err != nil {
		return nil, err
	}

	return &metricsHolder{
		EmbeddingsInputTokenUsage:      embeddingTokens,
		ClientInvokeAgentDuration:      remoteAgent,
		EmbeddingsDuration:             embeddings,
		InputTokenUsage:                tokenUsage,
		OutputTokenUsage:               outputTokenUsage,
		ObservedOperationDuration:      observedOperationDuration,
		InvokeAgentDuration:            invocationDuration,
		TokenComponentUsage:            tokenComponentUsage,
		InferenceDuration:              operationDuration,
		Cost:                           cost,
		TTFT:                           ttft,
		DerivedOutputTokensPerSecond:   derivedOutputTokensPerSecond,
		DerivedMeanOutputTokenInterval: derivedMeanOutputTokenInterval,
		VideoSeconds:                   videoSeconds,
		VideoFrames:                    videoFrames,
		ToolDuration:                   toolDuration,
	}, nil
}
