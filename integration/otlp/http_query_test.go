//go:build integration

package otlp_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	collectormetric "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/testutil"
)

const auditMarker = "AUDIT_MARKER"
const traceHeader = "00-0123456789abcdef0123456789abcdef-1234567890abcdef-01"

type queryCase struct {
	target, body   string
	status         int
	cancel, panics bool
}

func TestIntegrationHTTPQuery(t *testing.T) {
	cases := []queryCase{
		{target: "/start?q=AUDIT_MARKER", status: 200},
		{target: "/start?q=first&q=AUDIT%5FMARKER&empty=&flag", status: 503},
		{target: "/start?", status: 204},
		{target: "/start?q=AUDIT_MARKER", body: "payload", status: 201},
		{target: "/start?q=AUDIT_MARKER", status: 499, cancel: true},
		{target: "/start?q=AUDIT_MARKER", panics: true},
	}
	for i, tc := range cases {
		for _, borrowed := range []bool{false, true} {
			for _, custom := range []bool{false, true} {
				for _, wire := range []bool{false, true} {
					t.Run(
						fmt.Sprintf("case%d/borrowed=%t/custom=%t/wire=%t", i, borrowed, custom, wire),
						func(t *testing.T) {
							checkHTTPQuery(t, tc, borrowed, custom, wire)
						},
					)
				}
			}
		}
	}
}

func checkHTTPQuery(t *testing.T, tc queryCase, borrowed, custom, wire bool) {
	t.Helper()
	// Arrange.
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "3600000")
	out := tracetest.NewInMemoryExporter()
	metrics := testutil.NewInMemoryMetricExporter()
	var spans sdktrace.SpanExporter = out
	var meter sdkmetric.Exporter = metrics
	receiver := &semanticReceiver{}
	if wire {
		spans, meter = queryExporters(t, receiver)
	}
	p := queryProvider(t, borrowed, spans, meter)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	method := http.MethodGet
	if tc.body != "" {
		method = http.MethodPost
	}
	r := httptest.NewRequestWithContext(ctx, method, tc.target, strings.NewReader(tc.body))
	r.Header.Set("Traceparent", traceHeader)
	parent := trace.SpanContextFromContext(propagation.TraceContext{}.Extract(ctx, propagation.HeaderCarrier(r.Header)))
	require.True(t, parent.IsValid())
	original := *r.URL
	var logs bytes.Buffer
	failure := errors.New(auditMarker)
	handler := queryHandler(t, p, tc, &logs, cancel, failure, custom)
	w := httptest.NewRecorder()

	// Act.
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		handler.ServeHTTP(w, r)
	}()
	require.NoError(t, p.FlushDependencies(t.Context()))

	// Assert.
	require.Equal(t, original, *r.URL)
	require.Equal(t, tc.target, r.RequestURI)
	require.Contains(t, logs.String(), "handled")
	assertCleanQuery(t, logs.String())
	if tc.panics {
		require.Same(t, failure, recovered)
	} else {
		require.Nil(t, recovered)
		require.Equal(t, tc.status, w.Code)
	}
	want := "server"
	if custom && !tc.panics {
		want = "server /{action}"
	}
	if wire {
		assertWireQuery(t, receiver, parent, want, tc)
		return
	}
	got := out.GetSpans()
	require.Len(t, got, 1)
	span := got[0]
	require.Equal(t, want, span.Name)
	require.Equal(t, trace.SpanKindServer, span.SpanKind)
	require.Equal(t, parent.TraceID(), span.SpanContext.TraceID())
	require.Equal(t, parent.SpanID(), span.Parent.SpanID())
	assertCleanQuery(t, fmt.Sprint(span.Name, span.Attributes, span.Events, span.Links, span.Status))
	if tc.panics {
		require.Len(t, span.Events, 1)
	} else {
		require.Equal(t, int64(tc.status), testutil.SpanStubInt64Attr(t, span, "http.response.status_code"))
	}
	rm := metrics.LastResourceMetrics()
	require.NotNil(t, rm)
	require.NotEmpty(t, rm.ScopeMetrics)
	assertQueryMeasurements(t, fmt.Sprint(rm.ScopeMetrics), tc)
}

func queryHandler(
	t *testing.T,
	p *metry.Provider,
	tc queryCase,
	logs *bytes.Buffer,
	cancel context.CancelFunc,
	failure error,
	custom bool,
) http.Handler {
	t.Helper()
	logger := slog.New(metry.ContextHandler{Handler: slog.NewJSONHandler(logs, nil)})
	calls, err := p.SDK().MeterProvider.Meter("fixture").Int64Counter("host.calls")
	require.NoError(t, err)
	mux := http.NewServeMux()
	mux.HandleFunc("/{action}", func(w http.ResponseWriter, r *http.Request) {
		parsed, parseErr := url.ParseRequestURI(tc.target)
		assert.NoError(t, parseErr)
		assert.Equal(t, parsed.Query(), r.URL.Query())
		assert.Equal(t, parsed.RawQuery, r.URL.RawQuery)
		assert.Equal(t, parsed.ForceQuery, r.URL.ForceQuery)
		assert.Equal(t, tc.target, r.RequestURI)
		assert.Equal(t, "start", r.PathValue("action"))
		body, readErr := io.ReadAll(r.Body)
		assert.NoError(t, readErr)
		assert.Equal(t, tc.body, string(body))
		assert.True(t, trace.SpanContextFromContext(r.Context()).IsSampled())
		calls.Add(r.Context(), 1)
		logger.InfoContext(r.Context(), "handled")
		if tc.panics {
			panic(failure)
		}
		if tc.cancel {
			cancel()
			assert.ErrorIs(t, r.Context().Err(), context.Canceled)
		}
		w.WriteHeader(tc.status)
	})
	var opts []metry.HTTPHandlerOption
	if custom {
		opts = append(opts, metry.WithHTTPSpanNameFormatter(func(op string, r *http.Request) string {
			require.Equal(t, "/start", r.RequestURI)
			require.False(t, r.URL.ForceQuery)
			require.Empty(t, r.URL.RawQuery)
			return strings.TrimSpace(op + " " + r.Pattern)
		}))
	}
	return metry.HTTPHandler(p, mux, "server", opts...)
}

func queryProvider(
	t *testing.T,
	borrowed bool,
	spans sdktrace.SpanExporter,
	metrics sdkmetric.Exporter,
) *metry.Provider {
	t.Helper()
	if !borrowed {
		p, err := metry.New(
			t.Context(),
			metry.WithServiceName("query"),
			metry.WithExporter(spans),
			metry.WithMetricExporter(metrics),
		)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, p.Shutdown(context.Background())) })
		return p
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics)))
	t.Cleanup(func() {
		require.NoError(t, tp.Shutdown(context.Background()))
		require.NoError(t, mp.Shutdown(context.Background()))
	})
	p, err := metry.FromSDK(
		metry.SDKDependencies{TracerProvider: tp, MeterProvider: mp, Propagator: propagation.TraceContext{}},
	)
	require.NoError(t, err)
	return p
}

func queryExporters(t *testing.T, receiver *semanticReceiver) (sdktrace.SpanExporter, sdkmetric.Exporter) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(receiver.serve))
	t.Cleanup(server.Close)
	endpoint := strings.TrimPrefix(server.URL, "http://")
	traces, err := otlptracehttp.New(
		t.Context(),
		otlptracehttp.WithEndpoint(endpoint),
		otlptracehttp.WithInsecure(),
		otlptracehttp.WithCompression(otlptracehttp.NoCompression),
		otlptracehttp.WithURLPath("/v1/traces"),
	)
	require.NoError(t, err)
	metrics, err := otlpmetrichttp.New(
		t.Context(),
		otlpmetrichttp.WithEndpoint(endpoint),
		otlpmetrichttp.WithInsecure(),
		otlpmetrichttp.WithCompression(otlpmetrichttp.NoCompression),
		otlpmetrichttp.WithURLPath("/v1/metrics"),
	)
	require.NoError(t, err)
	return traces, metrics
}

func assertCleanQuery(t *testing.T, data string) {
	t.Helper()
	require.NotContains(t, data, "url.query")
	require.NotContains(t, data, auditMarker)
	require.NotContains(t, data, "AUDIT%5FMARKER")
}

func assertQueryMeasurements(t *testing.T, data string, tc queryCase) {
	t.Helper()
	assertCleanQuery(t, data)
	require.Contains(t, data, "host.calls")
	if !tc.panics {
		require.Contains(t, data, "http.server.request.duration")
		require.Contains(t, data, "/{action}")
	}
}

func assertWireQuery(t *testing.T, out *semanticReceiver, parent trace.SpanContext, want string, tc queryCase) {
	t.Helper()
	out.mu.Lock()
	defer out.mu.Unlock()
	var spans []*tracepb.Span
	for _, raw := range out.traces {
		req := &collectortrace.ExportTraceServiceRequest{}
		require.NoError(t, proto.Unmarshal(raw, req))
		assertCleanQuery(t, req.String())
		for _, rs := range req.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				spans = append(spans, ss.GetSpans()...)
			}
		}
	}
	require.Len(t, spans, 1)
	span := spans[0]
	require.Equal(t, tracepb.Span_SPAN_KIND_SERVER, span.GetKind())
	require.Equal(t, want, span.GetName())
	tid, sid := parent.TraceID(), parent.SpanID()
	require.Equal(t, tid[:], span.GetTraceId())
	require.Equal(t, sid[:], span.GetParentSpanId())
	if tc.panics {
		require.Len(t, span.GetEvents(), 1)
	} else {
		require.Equal(
			t,
			int64(tc.status),
			wireAttribute(span.GetAttributes(), "http.response.status_code").GetIntValue(),
		)
	}
	var measurements strings.Builder
	for _, raw := range out.metrics {
		req := &collectormetric.ExportMetricsServiceRequest{}
		require.NoError(t, proto.Unmarshal(raw, req))
		measurements.WriteString(req.String())
	}
	assertQueryMeasurements(t, measurements.String(), tc)
}
