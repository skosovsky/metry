package metry_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/diagnostic"
)

func TestHTTPPanicPrivacyBeforeTwoExporters(t *testing.T) {
	for _, mode := range []string{"default", "sanitized", "raw", "failure", "panic_callback", "small", "failure_small"} {
		for _, nested := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/executor=%t", mode, nested), func(t *testing.T) {
				checkHTTPPanicPrivacy(t, mode, nested)
			})
		}
	}
}

func checkHTTPPanicPrivacy(t *testing.T, mode string, nested bool) {
	t.Helper()
	policy, err := diagnostic.NewPolicy(executorDiagnosticConfig(mode))
	require.NoError(t, err)
	sinks := []*tracetest.InMemoryExporter{tracetest.NewInMemoryExporter(), tracetest.NewInMemoryExporter()}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(sinks[0]), sdktrace.WithSyncer(sinks[1]))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
	provider, err := metry.FromSDK(
		metry.SDKDependencies{
			TracerProvider: tp,
			MeterProvider:  noop.NewMeterProvider(),
			Propagator:     propagation.TraceContext{},
		},
		metry.WithSDKDiagnosticPolicy(policy),
	)
	require.NoError(t, err)
	formats := 0
	original := &privacyPanic{&formats}
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(original) })
	if nested {
		executor, executorErr := metry.ExecutorWrap(
			provider,
			"executor",
			func(context.Context, int) (int, error) { panic(original) },
		)
		require.NoError(t, executorErr)
		next = func(_ http.ResponseWriter, r *http.Request) { _, _ = executor(r.Context(), 0) }
	}
	handler := metry.HTTPHandler(provider, next, "http")
	func() {
		defer func() { require.Same(t, original, recover()) }()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://example.test/", nil))
	}()
	if mode == "default" || mode == "small" {
		require.Zero(t, formats)
	}
	want := 1
	if nested {
		want = 2
	}
	for _, sink := range sinks {
		spans := sink.GetSpans()
		require.Len(t, spans, want)
		for _, span := range spans {
			evidence := fmt.Sprint(span.Status, span.Events)
			if mode == "raw" {
				require.Contains(t, evidence, "SENTINEL_SECRET")
			} else {
				require.NotContains(t, evidence, "SENTINEL_SECRET")
			}
			require.Len(t, span.Events, 1)
			checkExecutorSmallBudget(t, mode, span)
		}
	}
}

func assertHTTPQueryAbsent(t *testing.T, span tracetest.SpanStub) {
	t.Helper()
	data := fmt.Sprint(span.Name, span.Attributes, span.Events, span.Links, span.Status)
	require.NotContains(t, data, "AUDIT_MARKER")
	require.NotContains(t, data, "url.query")
}

func TestHTTPQueryFormatter(t *testing.T) {
	// Arrange.
	p, err := metry.New(t.Context(), metry.WithServiceName("formatter"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Shutdown(context.Background())) })
	req := httptest.NewRequest(http.MethodPost, "/start?q=AUDIT_MARKER", strings.NewReader("q=AUDIT_MARKER"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	require.NoError(t, req.ParseForm())
	forms := req.Form
	original := req.URL
	var patterns, actions []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{action}", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, forms, r.Form)
		assert.Equal(t, "AUDIT_MARKER", r.PostForm.Get("q"))
		assert.Equal(t, "/start?q=AUDIT_MARKER", r.RequestURI)
		assert.Equal(t, "start", r.PathValue("action"))
		w.WriteHeader(http.StatusCreated)
	})
	h := metry.HTTPHandler(p, mux, "op", metry.WithHTTPSpanNameFormatter(func(op string, r *http.Request) string {
		patterns = append(patterns, r.Pattern)
		actions = append(actions, r.PathValue("action"))
		require.Empty(t, r.URL.RawQuery)
		require.False(t, r.URL.ForceQuery)
		require.Equal(t, "/start", r.RequestURI)
		require.Nil(t, r.Form)
		require.Nil(t, r.PostForm)
		require.Nil(t, r.MultipartForm)
		require.Nil(t, r.Body)
		require.Nil(t, r.GetBody)
		return op + r.Pattern
	}))
	w := httptest.NewRecorder()

	// Act.
	h.ServeHTTP(w, req)

	// Assert.
	require.Equal(t, http.StatusCreated, w.Code)
	require.Equal(t, []string{"", "POST /{action}"}, patterns)
	require.Equal(t, []string{"", "start"}, actions)
	require.Same(t, original, req.URL)
	require.Equal(t, "q=AUDIT_MARKER", original.RawQuery)
}

type countingHTTPProvider struct {
	trace.TracerProvider

	ends *atomic.Int32
}

func (p countingHTTPProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return countingHTTPTracer{p.TracerProvider.Tracer(name, opts...), p.ends}
}

type countingHTTPTracer struct {
	trace.Tracer

	ends *atomic.Int32
}

func (tr countingHTTPTracer) Start(
	ctx context.Context,
	op string,
	opts ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	ctx, span := tr.Tracer.Start(ctx, op, opts...) //nolint:spancheck // Caller ends the wrapped span.
	wrapped := setupSpan{span, tr.ends}
	return trace.ContextWithSpan(ctx, wrapped), wrapped //nolint:spancheck // Caller ends the wrapped span.
}

func TestHTTPQueryPanicEndsOnce(t *testing.T) {
	// Arrange.
	out := tracetest.NewInMemoryExporter()
	sdk := sdktrace.NewTracerProvider(sdktrace.WithSyncer(out))
	t.Cleanup(func() { require.NoError(t, sdk.Shutdown(context.Background())) })
	var ends atomic.Int32
	p, err := metry.FromSDK(
		metry.SDKDependencies{
			TracerProvider: countingHTTPProvider{sdk, &ends},
			MeterProvider:  noop.NewMeterProvider(),
			Propagator:     propagation.TraceContext{},
		},
	)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/start?q=AUDIT_MARKER", nil)
	marker := errors.New(req.URL.Query().Get("q"))
	h := metry.HTTPHandler(p, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		assert.Equal(t, marker.Error(), r.URL.Query().Get("q"))
		panic(marker)
	}), "panic")

	// Act.
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), req)
	}()

	// Assert.
	require.Same(t, marker, recovered)
	require.EqualValues(t, 1, ends.Load())
	spans := out.GetSpans()
	require.Len(t, spans, 1)
	require.Len(t, spans[0].Events, 1)
	assertHTTPQueryAbsent(t, spans[0])
}

func TestHTTPQueryWithoutExport(t *testing.T) {
	// Arrange.
	p, err := metry.New(t.Context(), metry.WithServiceName("without-export"), metry.WithSampler(sdktrace.NeverSample()))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Shutdown(context.Background())) })
	req := httptest.NewRequest(http.MethodGet, "/start?q=AUDIT_MARKER", nil)
	w := httptest.NewRecorder()
	var called, formatted bool
	h := metry.HTTPHandler(p, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		assert.False(t, trace.SpanFromContext(r.Context()).IsRecording())
		assert.Equal(t, "AUDIT_MARKER", r.URL.Query().Get("q"))
		w.WriteHeader(http.StatusNoContent)
	}), "disabled", metry.WithHTTPSpanNameFormatter(func(op string, r *http.Request) string {
		formatted = true
		require.Empty(t, r.URL.RawQuery)
		require.Equal(t, "/start", r.RequestURI)
		return op
	}))

	// Act.
	h.ServeHTTP(w, req)

	// Assert.
	require.True(t, called)
	require.True(t, formatted)
	require.Equal(t, http.StatusNoContent, w.Code)
}
