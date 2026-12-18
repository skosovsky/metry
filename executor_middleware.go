package metry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry/diagnostic"
	"github.com/skosovsky/metry/internal/traceutil"
)

const executorTracerName = "github.com/skosovsky/metry/middleware/executor"

const (
	executorMeterName          = executorTracerName
	executorDurationMetricName = "executor_operation_duration"
	executorCallsMetricName    = "executor_operation_calls"
)

// ExecutorWrapOption configures ExecutorWrap.
type ExecutorWrapOption func(*executorWrapConfig)

type executorWrapConfig struct {
	logger   *slog.Logger
	logStart bool
	logError bool
	policy   diagnostic.Policy
}

func defaultExecutorWrapConfig() executorWrapConfig {
	return executorWrapConfig{
		logger:   nil,
		policy:   diagnostic.Policy{},
		logStart: false,
		logError: true,
	}
}

// WithExecutorLogger sets the slog logger used for optional start and error/panic logs.
func WithExecutorLogger(l *slog.Logger) ExecutorWrapOption {
	return func(c *executorWrapConfig) {
		c.logger = l
	}
}

// WithExecutorLogStart enables an Info log at the beginning of each invocation (requires WithExecutorLogger).
func WithExecutorLogStart(v bool) ExecutorWrapOption {
	return func(c *executorWrapConfig) {
		c.logStart = v
	}
}

// WithExecutorLogError enables Error logs when next returns an error or panics (requires WithExecutorLogger). Default is true.
func WithExecutorLogError(v bool) ExecutorWrapOption {
	return func(c *executorWrapConfig) {
		c.logError = v
	}
}

var (
	// ErrNilExecutor indicates a missing next function.
	ErrNilExecutor = errors.New("metry: executor is nil")
	// ErrNilExecutorOption indicates a nil option supplied to [ExecutorWrap].
	ErrNilExecutorOption = errors.New("metry: executor option is nil")
)

// ExecutorWrap instruments next with a span, metrics, and optional logs.
// Setup errors return a nil function without calling next. Instrument
// registration may be retried by calling ExecutorWrap again.
func ExecutorWrap[Req, Res any](
	provider *Provider,
	operationName string,
	next func(context.Context, Req) (Res, error),
	opts ...ExecutorWrapOption,
) (func(context.Context, Req) (Res, error), error) {
	if provider == nil {
		return nil, ErrNilProvider
	}
	if next == nil {
		return nil, ErrNilExecutor
	}

	cfg := defaultExecutorWrapConfig()
	for _, o := range opts {
		if o == nil {
			return nil, ErrNilExecutorOption
		}
		o(&cfg)
	}

	cfg.policy = provider.DiagnosticPolicy()
	instr, err := provider.executorInstruments()
	if err != nil {
		return nil, err
	}
	tracer := provider.tracerProvider().Tracer(executorTracerName)
	if nilDependency(tracer) {
		return nil, fmt.Errorf("metry: executor tracer: %w", ErrInvalidSDKDependencies)
	}

	return func(ctx context.Context, req Req) (Res, error) {
		ctx, span := tracer.Start(ctx, operationName)
		// A directly deferred SDK End can recover and export the raw panic.
		// A closure ends the span once without observing that value.
		defer func() { span.End() }()

		if cfg.logStart && cfg.logger != nil {
			args := []any{slog.String("operation", operationName)}
			args = append(args, executorTraceSlogFields(span)...)
			cfg.logger.InfoContext(ctx, "executor start", args...)
		}

		start := time.Now()

		var res Res
		var runErr error
		defer func() {
			dur := time.Since(start).Seconds()
			if r := recover(); r != nil {
				recordExecutorPanicOutcome(ctx, span, instr, operationName, dur, r, cfg)
				panic(r)
			}
			recordExecutorReturnOutcome(ctx, span, instr, operationName, dur, runErr, cfg)
		}()

		res, runErr = next(ctx, req)
		return res, runErr
	}, nil
}

func recordExecutorPanicOutcome(
	ctx context.Context,
	span trace.Span,
	instr *executorInstruments,
	operationName string,
	dur float64,
	r any,
	cfg executorWrapConfig,
) {
	result := cfg.policy.Panic(r)
	traceutil.RecordDiagnostic(span, result)
	instr.record(ctx, operationName, "panic", dur)
	if cfg.logError && cfg.logger != nil {
		args := []any{
			slog.String("operation", operationName),
			slog.String("panic", result.Message),
		}
		args = append(args, executorTraceSlogFields(span)...)
		cfg.logger.ErrorContext(ctx, "executor panic", args...)
	}
}

func recordExecutorReturnOutcome(
	ctx context.Context,
	span trace.Span,
	instr *executorInstruments,
	operationName string,
	dur float64,
	err error,
	cfg executorWrapConfig,
) {
	status := "success"
	if err != nil {
		status = "error"
		result := cfg.policy.Error(err)
		traceutil.RecordDiagnostic(span, result)
		if cfg.logError && cfg.logger != nil {
			args := []any{
				slog.String("operation", operationName),
				slog.String("err", result.Message),
			}
			args = append(args, executorTraceSlogFields(span)...)
			cfg.logger.ErrorContext(ctx, "executor error", args...)
		}
	} else {
		traceutil.SpanOK(span)
	}
	instr.record(ctx, operationName, status, dur)
}

func executorTraceSlogFields(span trace.Span) []any {
	sc := span.SpanContext()
	if !sc.IsValid() || !sc.HasTraceID() {
		return nil
	}
	return []any{slog.String("trace_id", sc.TraceID().String())}
}

const (
	// ExecutorDurationMetricName is the histogram instrument name used by ExecutorWrap.
	ExecutorDurationMetricName = executorDurationMetricName
	// ExecutorCallsMetricName is the counter instrument name used by ExecutorWrap.
	ExecutorCallsMetricName = executorCallsMetricName
)

type executorInstruments struct {
	duration metric.Float64Histogram
	calls    metric.Int64Counter
}

func newExecutorInstruments(m metric.Meter) (*executorInstruments, error) {
	if nilDependency(m) {
		return nil, fmt.Errorf("metry: executor meter: %w", ErrInvalidSDKDependencies)
	}
	hist, err := m.Float64Histogram(
		executorDurationMetricName,
		metric.WithDescription("Duration of wrapped executor operations in seconds."),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, fmt.Errorf("metry: histogram %s: %w", executorDurationMetricName, err)
	}
	if nilDependency(hist) {
		return nil, fmt.Errorf("metry: histogram %s: %w", executorDurationMetricName, ErrInvalidSDKDependencies)
	}
	cnt, err := m.Int64Counter(
		executorCallsMetricName,
		metric.WithDescription("Number of wrapped executor operation invocations."),
	)
	if err != nil {
		return nil, fmt.Errorf("metry: counter %s: %w", executorCallsMetricName, err)
	}
	if nilDependency(cnt) {
		return nil, fmt.Errorf("metry: counter %s: %w", executorCallsMetricName, ErrInvalidSDKDependencies)
	}
	return &executorInstruments{duration: hist, calls: cnt}, nil
}

func (p *Provider) executorInstruments() (*executorInstruments, error) {
	p.executorMu.Lock()
	defer p.executorMu.Unlock()
	if p.executorMetrics != nil {
		return p.executorMetrics, nil
	}
	instruments, err := newExecutorInstruments(p.meterProvider().Meter(executorMeterName))
	if err != nil {
		return nil, err
	}
	p.executorMetrics = instruments
	return instruments, nil
}

func (i *executorInstruments) record(ctx context.Context, operation, status string, durationSec float64) {
	attrs := []attribute.KeyValue{
		attribute.String("operation", operation),
		attribute.String("status", status),
	}
	i.duration.Record(ctx, durationSec, metric.WithAttributes(attrs...))
	i.calls.Add(ctx, 1, metric.WithAttributes(attrs...))
}
