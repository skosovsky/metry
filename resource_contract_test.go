package metry_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/skosovsky/metry"
)

func TestUpstreamResource(t *testing.T) {
	// Arrange.
	ctx := t.Context()
	out := tracetest.NewInMemoryExporter()

	// Act.
	p, err := metry.New(ctx, metry.WithServiceName("audit"), metry.WithServiceVersion("v2"),
		metry.WithEnvironment("test"), metry.WithExporter(out))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, p.Shutdown(context.Background())) })
	_, end, err := p.StartSpan(ctx, "resource", "probe")
	require.NoError(t, err)
	end()
	require.NoError(t, p.ForceFlush(ctx))

	// Assert.
	spans := out.GetSpans()
	require.Len(t, spans, 1)
	res := spans[0].Resource
	require.Equal(t, resource.Default().SchemaURL(), res.SchemaURL())
	for key, want := range map[attribute.Key]string{
		"service.name": "audit", "service.version": "v2", "deployment.environment.name": "test", "telemetry.sdk.language": "go",
	} {
		got, ok := res.Set().Value(key)
		require.True(t, ok, string(key))
		require.Equal(t, want, got.AsString(), string(key))
	}
}

func TestFromSDK_HostResource(t *testing.T) {
	// Arrange.
	tracer, meter, prop := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetTextMapPropagator()
	recorder := tracetest.NewSpanRecorder()
	host := resource.NewWithAttributes("https://example.org/host", attribute.String("service.name", "host"))
	tp := sdktrace.NewTracerProvider(sdktrace.WithResource(host), sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.Background())) })
	ctx := t.Context()

	// Act.
	p, err := metry.FromSDK(
		metry.SDKDependencies{
			TracerProvider: tp,
			MeterProvider:  noop.NewMeterProvider(),
			Propagator:     propagation.TraceContext{},
		},
	)
	require.NoError(t, err)
	_, end, err := p.StartSpan(ctx, "resource", "borrowed")
	require.NoError(t, err)
	end()
	require.NoError(t, p.Shutdown(ctx))
	_, span := tp.Tracer("host").Start(ctx, "after")
	span.End()

	// Assert.
	ended := recorder.Ended()
	require.Len(t, ended, 2)
	require.Equal(t, "after", ended[1].Name())
	require.True(t, ended[0].Resource().Equal(ended[1].Resource()))
	require.Equal(t, host.SchemaURL(), ended[0].Resource().SchemaURL())
	service, ok := ended[0].Resource().Set().Value("service.name")
	require.True(t, ok)
	require.Equal(t, "host", service.AsString())
	require.Same(t, tracer, otel.GetTracerProvider())
	require.Same(t, meter, otel.GetMeterProvider())
	require.Same(t, prop, otel.GetTextMapPropagator())
}
