//go:build integration

package grpc

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/propagation"
	"github.com/skosovsky/metry/testutil"
)

const unavailableMessage = "service unavailable RPC_AUDIT_MARKER"

type observedHealth struct {
	healthpb.UnimplementedHealthServer

	observed       chan trace.SpanContext
	cancelled      chan struct{}
	wire, accepted chan string
}

func (h *observedHealth) Check(
	ctx context.Context,
	req *healthpb.HealthCheckRequest,
) (*healthpb.HealthCheckResponse, error) {
	h.observed <- trace.SpanContextFromContext(ctx)
	h.wire <- strings.Join(metadata.ValueFromIncomingContext(ctx, "baggage"), ",")
	h.accepted <- baggage.FromContext(ctx).String()
	if req.GetService() == "error" {
		return nil, status.Error(grpccodes.Unavailable, unavailableMessage)
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}
func (h *observedHealth) Watch(_ *healthpb.HealthCheckRequest, stream healthpb.Health_WatchServer) error {
	h.observed <- trace.SpanContextFromContext(stream.Context())
	if err := stream.Send(&healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}); err != nil {
		return err
	}
	<-stream.Context().Done()
	close(h.cancelled)
	return status.FromContextError(stream.Context().Err()).Err()
}

func TestIntegrationGRPCLifecycle_UnaryErrorAndStreamingCancellation(t *testing.T) {
	// Arrange.
	policy, err := propagation.NewPolicy(propagation.PolicyConfig{
		EgressBaggageKeys:  []string{"tenant", "outbound"},
		IngressBaggageKeys: []string{"tenant"},
	})
	require.NoError(t, err)
	metrics := testutil.NewInMemoryMetricExporter()
	provider, exporter := metrytest.NewTestProvider(
		t,
		metry.WithPropagationPolicy(policy),
		metry.WithMetricExporter(metrics),
	)
	deadline, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	ctx, end, err := provider.StartSpan(deadline, "test", "caller")
	require.NoError(t, err)
	origin := trace.SpanContextFromContext(ctx)
	ctx = metry.Enrich(
		ctx,
		metry.StringAttribute("tenant", "shared"),
		metry.StringAttribute("outbound", "client"),
		metry.StringAttribute("private", "local"),
	)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer(ServerOptions(provider)...)
	service := &observedHealth{
		observed:  make(chan trace.SpanContext, 2),
		cancelled: make(chan struct{}),
		wire:      make(chan string, 1),
		accepted:  make(chan string, 1),
	}
	healthpb.RegisterHealthServer(server, service)
	t.Cleanup(server.Stop)
	go func() { _ = server.Serve(listener) }()
	connection, err := grpc.NewClient(
		listener.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		ClientDialOption(provider),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = connection.Close() })
	client := healthpb.NewHealthClient(connection)
	// Act.
	_, err = client.Check(ctx, &healthpb.HealthCheckRequest{Service: "error"})
	require.Equal(t, grpccodes.Unavailable, status.Code(err))
	require.Equal(t, unavailableMessage, status.Convert(err).Message())
	streamCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	stream, err := client.Watch(streamCtx, &healthpb.HealthCheckRequest{})
	require.NoError(t, err)
	message, err := stream.Recv()
	require.NoError(t, err)
	require.Equal(t, healthpb.HealthCheckResponse_SERVING, message.GetStatus())
	cancel()
	_, err = stream.Recv()
	require.Equal(t, grpccodes.Canceled, status.Code(err))
	select {
	case <-service.cancelled:
	case <-deadline.Done():
		t.Fatal(deadline.Err())
	}
	require.NoError(t, connection.Close())
	server.GracefulStop()
	end()
	require.NoError(t, provider.ForceFlush(context.Background()))
	// Assert.
	wire := <-service.wire
	require.Contains(t, wire, "tenant=shared")
	require.Contains(t, wire, "outbound=client")
	require.NotContains(t, wire, "private=")
	accepted := <-service.accepted
	require.Contains(t, accepted, "tenant=shared")
	require.NotContains(t, accepted, "outbound=")
	require.NotContains(t, accepted, "private=")
	assertRPCChain(t, exporter.GetSpans(), origin, service.observed)
	rm := metrics.LastResourceMetrics()
	require.NotNil(t, rm)
	require.NotEmpty(t, rm.ScopeMetrics)
	require.NotContains(t, fmt.Sprint(rm.ScopeMetrics), "RPC_AUDIT_MARKER")
	require.NoError(t, provider.Shutdown(deadline))
}

func assertRPCChain(
	t *testing.T,
	spans tracetest.SpanStubs,
	origin trace.SpanContext,
	observed <-chan trace.SpanContext,
) {
	t.Helper()
	require.Len(t, spans, 5)
	clients := map[trace.SpanID]string{}
	servers := map[trace.SpanID]tracetest.SpanStub{}
	var errorSpans int
	for _, span := range spans {
		require.Equal(t, origin.TraceID(), span.SpanContext.TraceID())
		require.NotContains(
			t,
			fmt.Sprint(span.Name, span.Events, span.Links, span.Attributes, span.Status),
			"RPC_AUDIT_MARKER",
		)
		if span.Status.Code == codes.Error {
			errorSpans++
		}
		switch span.SpanKind {
		case trace.SpanKindClient:
			require.Equal(t, origin.SpanID(), span.Parent.SpanID())
			clients[span.SpanContext.SpanID()] = span.Name
		case trace.SpanKindServer:
			require.True(t, span.Parent.IsRemote())
			servers[span.SpanContext.SpanID()] = span
		default:
			require.Equal(t, origin.SpanID(), span.SpanContext.SpanID())
		}
	}
	require.Len(t, clients, 2)
	require.Len(t, servers, 2)
	require.GreaterOrEqual(t, errorSpans, 2)
	require.Len(t, observed, 2)
	for _, method := range []string{"Check", "Watch"} {
		sc := <-observed
		require.True(t, sc.IsValid())
		require.Equal(t, origin.TraceID(), sc.TraceID())
		server := servers[sc.SpanID()]
		require.Contains(t, server.Name, method)
		require.Contains(t, clients[server.Parent.SpanID()], method)
	}
}
