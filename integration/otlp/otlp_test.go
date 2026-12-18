//go:build integration

package otlp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	collectormetric "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	metricpb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/skosovsky/metry"
)

func TestIntegrationPublicAPI_ExportsTraceAndMetricOverOTLPHTTP(t *testing.T) {
	// Arrange.
	received := &semanticReceiver{}
	provider := transportProvider(t, http.HandlerFunc(received.serve))
	bag, err := baggage.Parse("untrusted=" + semanticSentinel)
	require.NoError(t, err)
	ctx := baggage.ContextWithBaggage(t.Context(), bag)
	calls, err := metry.NewMetricsRegistry(provider).NewCounter("integration_calls")
	require.NoError(t, err)

	// Act.
	spanCtx, end, err := provider.StartSpan(ctx, "integration", "actual-call")
	require.NoError(t, err)
	calls.Add(spanCtx, 1, metry.Labels{"operation": "actual-call"})
	end()
	require.NoError(t, provider.ForceFlush(ctx))

	// Assert.
	received.mu.Lock()
	defer received.mu.Unlock()
	require.Len(t, received.traces, 1)
	require.Len(t, received.metrics, 1)
	traces := &collectortrace.ExportTraceServiceRequest{}
	metrics := &collectormetric.ExportMetricsServiceRequest{}
	require.NoError(t, proto.Unmarshal(received.traces[0], traces))
	require.NoError(t, proto.Unmarshal(received.metrics[0], metrics))
	require.NotContains(t, traces.String(), semanticSentinel)
	require.NotContains(t, metrics.String(), semanticSentinel)
	require.Len(t, traces.GetResourceSpans(), 1)
	require.Len(t, metrics.GetResourceMetrics(), 1)
	rs, rm := traces.GetResourceSpans()[0], metrics.GetResourceMetrics()[0]
	require.Equal(t, resourceSchema, rs.GetSchemaUrl())
	require.Equal(t, resourceSchema, rm.GetSchemaUrl())
	require.True(t, proto.Equal(rs.GetResource(), rm.GetResource()))
	require.Equal(
		t,
		"external-consumer",
		wireAttribute(rs.GetResource().GetAttributes(), "service.name").GetStringValue(),
	)
	require.Len(t, rs.GetScopeSpans(), 1)
	ss := rs.GetScopeSpans()[0]
	require.Equal(t, "integration", ss.GetScope().GetName())
	require.Empty(t, ss.GetSchemaUrl())
	require.Len(t, ss.GetSpans(), 1)
	require.Equal(t, "actual-call", ss.GetSpans()[0].GetName())
	require.Equal(t, tracepb.Span_SPAN_KIND_INTERNAL, ss.GetSpans()[0].GetKind())
	require.Len(t, rm.GetScopeMetrics(), 1)
	assertCounter(t, rm.GetScopeMetrics()[0])
}

func assertCounter(t *testing.T, sm *metricpb.ScopeMetrics) {
	t.Helper()
	require.Equal(t, "metry/domain", sm.GetScope().GetName())
	require.Empty(t, sm.GetSchemaUrl())
	require.Len(t, sm.GetMetrics(), 1)
	metric := sm.GetMetrics()[0]
	require.Equal(t, "integration_calls", metric.GetName())
	require.Empty(t, metric.GetUnit())
	sum := metric.GetSum()
	require.True(t, sum.GetIsMonotonic())
	require.Equal(
		t,
		metricpb.AggregationTemporality_AGGREGATION_TEMPORALITY_CUMULATIVE,
		sum.GetAggregationTemporality(),
	)
	require.Len(t, sum.GetDataPoints(), 1)
	point := sum.GetDataPoints()[0]
	require.IsType(t, &metricpb.NumberDataPoint_AsInt{}, point.GetValue())
	require.Equal(t, int64(1), point.GetAsInt())
	require.Len(t, point.GetAttributes(), 1)
	require.Equal(t, "actual-call", wireAttribute(point.GetAttributes(), "operation").GetStringValue())
}

func TestIntegrationReceiverRefusal(t *testing.T) {
	for _, path := range []string{"/v1/traces", "/v1/metrics"} {
		t.Run(path, func(t *testing.T) {
			// Arrange.
			var rejected atomic.Bool
			p := transportProvider(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == path && rejected.CompareAndSwap(false, true) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/x-protobuf")
			}))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			calls, err := metry.NewMetricsRegistry(p).NewCounter("integration_calls")
			require.NoError(t, err)
			_, end, err := p.StartSpan(ctx, "integration", "refusal")
			require.NoError(t, err)
			calls.Add(ctx, 1, nil)
			end()

			// Act.
			err = p.ForceFlush(ctx)

			// Assert.
			require.True(t, rejected.Load())
			require.NoError(t, ctx.Err())
			require.ErrorContains(t, err, "400")
			if path == "/v1/traces" {
				require.ErrorContains(t, err, "tracer force flush")
			} else {
				require.ErrorContains(t, err, "meter force flush")
			}
		})
	}
}

// Keep fixture observations pending until the explicit flush. External SDK
// settings must not cause queue drops or background export before assertions.
func configureManualFlush(t *testing.T) {
	t.Helper()
	// Keep ambient exporter credentials, resource fields, SDK limits and
	// transport settings out of synthetic loopback requests. Restore on cleanup.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "OTEL_") {
			t.Setenv(key, "")
		}
	}
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_TIMEOUT", "3000")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_TIMEOUT", "3000")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE", "cumulative")
	t.Setenv("OTEL_EXPORTER_OTLP_METRICS_DEFAULT_HISTOGRAM_AGGREGATION", "explicit_bucket_histogram")
	t.Setenv("OTEL_BSP_MAX_QUEUE_SIZE", "2048")
	t.Setenv("OTEL_BSP_MAX_EXPORT_BATCH_SIZE", "512")
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "3600000")
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "3600000")
	t.Setenv("OTEL_BSP_EXPORT_TIMEOUT", "30000")
	t.Setenv("OTEL_METRIC_EXPORT_TIMEOUT", "30000")
}

func transportProvider(t *testing.T, h http.Handler) *metry.Provider {
	t.Helper()
	configureManualFlush(t)
	receiver := httptest.NewServer(h)
	t.Cleanup(receiver.Close)
	ctx := t.Context()
	endpoint := strings.TrimPrefix(receiver.URL, "http://")
	traces, err := otlptracehttp.New(
		ctx,
		otlptracehttp.WithEndpoint(endpoint),
		otlptracehttp.WithInsecure(),
		otlptracehttp.WithTimeout(3*time.Second),
		otlptracehttp.WithCompression(otlptracehttp.NoCompression),
		otlptracehttp.WithURLPath("/v1/traces"),
	)
	require.NoError(t, err)
	metrics, err := otlpmetrichttp.New(
		ctx,
		otlpmetrichttp.WithEndpoint(endpoint),
		otlpmetrichttp.WithInsecure(),
		otlpmetrichttp.WithTimeout(3*time.Second),
		otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression),
		otlpmetrichttp.WithURLPath("/v1/metrics"),
	)
	if err != nil {
		_ = traces.Shutdown(ctx)
	}
	require.NoError(t, err)
	p, err := metry.New(
		ctx,
		metry.WithServiceName("external-consumer"),
		metry.WithExporter(traces),
		metry.WithMetricExporter(metrics),
	)
	if err != nil {
		_ = traces.Shutdown(ctx)
		_ = metrics.Shutdown(ctx)
	}
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Shutdown(context.Background())) })
	return p
}
