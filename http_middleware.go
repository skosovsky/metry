package metry

import (
	"context"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry/diagnostic"
	"github.com/skosovsky/metry/internal/traceutil"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// HTTPHandlerOption configures HTTPHandler without exposing OpenTelemetry types.
type HTTPHandlerOption func(*httpHandlerConfig)

type httpHandlerConfig struct {
	otelOpts []otelhttp.Option
}

// WithHTTPSpanNameFormatter receives a query-free copy without a body or forms.
// It may run again after routing, with Pattern set by the application.
func WithHTTPSpanNameFormatter(fn func(operation string, r *http.Request) string) HTTPHandlerOption {
	return func(c *httpHandlerConfig) {
		if fn == nil {
			c.otelOpts = append(c.otelOpts, otelhttp.WithSpanNameFormatter(nil))
			return
		}
		c.otelOpts = append(c.otelOpts, otelhttp.WithSpanNameFormatter(func(op string, r *http.Request) string {
			view := r.Clone(r.Context())
			view.Body, view.GetBody = nil, nil
			return fn(op, view)
		}))
	}
}

func httpHandlerOptionsToOTel(opts []HTTPHandlerOption) []otelhttp.Option {
	var cfg httpHandlerConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	return cfg.otelOpts
}

// HTTPHandler wraps next with OpenTelemetry instrumentation using provider OTel deps.
func HTTPHandler(provider *Provider, next http.Handler, operationName string, opts ...HTTPHandlerOption) http.Handler {
	if provider == nil {
		panic("metry: provider is required")
	}

	base := []otelhttp.Option{
		otelhttp.WithTracerProvider(httpTracerProvider{provider.tracerProvider(), provider.DiagnosticPolicy()}),
		otelhttp.WithMeterProvider(provider.meterProvider()),
		otelhttp.WithPropagators(provider.textMapPropagator()),
		otelhttp.WithSpanNameFormatter(func(operation string, _ *http.Request) string {
			return operation
		}),
	}
	all := base
	all = append(all, httpHandlerOptionsToOTel(opts)...)
	instrument := otelhttp.NewMiddleware(operationName, all...)
	return http.HandlerFunc(func(w http.ResponseWriter, original *http.Request) {
		view := instrumentationRequest(original)
		// Keep the full request in this call only, never in a context accessible to instrumentation.
		serve := http.HandlerFunc(func(writer http.ResponseWriter, measured *http.Request) {
			app := original.WithContext(measured.Context())
			app.Body = measured.Body
			defer func() {
				restoreHTTPRoute(measured, app)
				// Allow net/http to remove temporary uploads even when next panics.
				if app.MultipartForm != nil {
					original.MultipartForm = app.MultipartForm
				}
			}()
			next.ServeHTTP(writer, app)
		})
		instrument(serve).ServeHTTP(w, view)
	})
}

// ServeMux stores wildcard matches in unexported Request fields. Copy the
// routed request with the instrumentation context and the original clean URL.
// Keep application form parsing and body handles out of the second formatter.
func restoreHTTPRoute(measured, app *http.Request) {
	routed := app.WithContext(measured.Context())
	routed.URL, routed.RequestURI = measured.URL, measured.RequestURI
	routed.Body, routed.GetBody, routed.Response = nil, nil, nil
	routed.Form, routed.PostForm, routed.MultipartForm = nil, nil, nil
	*measured = *routed
}

func instrumentationRequest(r *http.Request) *http.Request {
	view := r.WithContext(r.Context())
	u := *r.URL
	u.RawQuery, u.ForceQuery = "", false
	u.Opaque, _, _ = strings.Cut(u.Opaque, "?")
	view.URL = &u
	view.RequestURI, _, _ = strings.Cut(r.RequestURI, "?")
	view.Form, view.PostForm, view.MultipartForm = nil, nil, nil
	view.Response = nil
	return view
}

// otelhttp defers End directly. Intercept that one call without replacing the
// host span in the application context or inventing a successful HTTP response
// when next panics.
type httpTracerProvider struct {
	trace.TracerProvider

	policy diagnostic.Policy
}

func (p httpTracerProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return httpTracer{p.TracerProvider.Tracer(name, opts...), p.policy}
}

type httpTracer struct {
	trace.Tracer

	policy diagnostic.Policy
}

func (tr httpTracer) Start(
	ctx context.Context,
	name string,
	opts ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	ctx, span := tr.Tracer.Start(ctx, name, opts...) //nolint:spancheck // Caller ends the wrapped span.
	return ctx, httpServerSpan{span, tr.policy}      //nolint:spancheck // Caller ends the wrapped span.
}

type httpServerSpan struct {
	trace.Span

	policy diagnostic.Policy
}

func (s httpServerSpan) End(opts ...trace.SpanEndOption) {
	if value := recover(); value != nil {
		defer panic(value)
		traceutil.RecordDiagnostic(s.Span, s.policy.Panic(value))
	}
	s.Span.End(opts...)
}
