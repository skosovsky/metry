package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
)

// The second receiver accepts a separate value type. It cannot retain SDK
// objects, host strings, maps or slices. Only the operation category and
// boolean failure flag cross this example's boundary.
type receipt struct {
	Category string
	Failed   bool
}

type restrictedSink struct {
	mu       sync.Mutex
	allow    func(bool) error
	records  []receipt
	failures int
}

func (s *restrictedSink) Shutdown(context.Context) error { return nil }
func (s *restrictedSink) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, span := range spans {
		if row, ok := s.project(span); ok {
			s.records = append(s.records, row)
		} else {
			s.failures++
		}
	}
	return nil
}

func (s *restrictedSink) project(span sdktrace.ReadOnlySpan) (receipt, bool) {
	// Unnamed returns are zero on recovery, so a panic always rejects.
	defer func() { _ = recover() }()
	fields := attribute.NewSet(slices.Clone(span.Attributes())...)
	op, present := fields.Value(genai.OperationName)
	if !present || op.Type() != attribute.STRING || op.AsString() != "chat" {
		return receipt{}, false
	}
	failed := span.Status().Code == codes.Error
	if s.allow(failed) != nil {
		return receipt{}, false
	}
	return receipt{Category: "chat", Failed: failed}, true
}

func TestIndependentReceivers(t *testing.T) {
	for _, mode := range []string{"allow", "error", "panic", "drop"} {
		t.Run(mode, func(t *testing.T) {
			// Arrange. The original is captured before and after restricted delivery.
			before, after := new(internalSink), new(internalSink)
			external := &restrictedSink{allow: func(bool) error {
				switch mode {
				case "error":
					return errors.New("hidden-filter")
				case "panic":
					panic("hidden-panic")
				}
				return nil
			}}
			sampler := sdktrace.AlwaysSample()
			if mode == "drop" {
				sampler = sdktrace.NeverSample()
			}
			sdk := sdktrace.NewTracerProvider(
				sdktrace.WithResource(resource.NewSchemaless(attribute.String("tenant", "hidden-resource"))),
				sdktrace.WithSampler(
					sampler,
				),
				sdktrace.WithSyncer(before),
				sdktrace.WithSyncer(external),
				sdktrace.WithSyncer(after),
			)
			meter := sdkmetric.NewMeterProvider()
			t.Cleanup(func() {
				require.NoError(t, sdk.Shutdown(context.Background()))
				require.NoError(t, meter.Shutdown(context.Background()))
			})
			p, err := metry.FromSDK(
				metry.SDKDependencies{
					TracerProvider: sdk,
					MeterProvider:  meter,
					Propagator:     propagation.TraceContext{},
				},
			)
			require.NoError(t, err)
			tr, err := genai.NewTrackerFromProvider(p, genai.WithRawPayloads())
			require.NoError(t, err)
			// Act. A local capture restriction does not filter direct SDK writes.
			emitFinanceObservation(genai.WithoutPayloads(t.Context()), t, tr)
			// Assert.
			left, right := before.records, after.records
			require.Equal(t, left, right)
			t.Logf("internal=%d external=%d rejected=%d", len(left), len(external.records), external.failures)
			if mode == "drop" {
				require.Empty(t, left)
				require.Empty(t, external.records)
				require.Zero(t, external.failures)
				return
			}
			require.Len(t, left, 1)
			assertInternalCopy(t, left[0])
			if mode != "allow" {
				require.Empty(t, external.records)
				require.Equal(t, 1, external.failures)
				return
			}
			require.Equal(t, []receipt{{Category: "chat", Failed: true}}, external.records)
			external.records[0].Category = "changed"
			assertInternalCopy(t, after.records[0])
		})
	}
}

func emitFinanceObservation(ctx context.Context, t *testing.T, tr *genai.Tracker) {
	t.Helper()
	link := trace.Link{
		SpanContext: trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}}),
		Attributes:  []attribute.KeyValue{attribute.String("ref", "hidden-link")},
	}
	_, span, owner, err := tr.StartHostSpan(
		ctx,
		"hidden-scope",
		fmt.Sprintf("invoice-%s", "hidden-name"),
		trace.WithLinks(link),
	)
	require.NoError(t, err)
	defer span.End()
	span.SetAttributes(attribute.String("private", "hidden-attribute"), attribute.String(genai.OperationName, "chat"))
	span.AddEvent("hidden-event", trace.WithAttributes(attribute.String("detail", "hidden-detail")))
	span.SetStatus(codes.Error, "hidden-status")
	err = owner.Apply(
		span,
		genai.SpanEnrichment{
			Payload: genai.Payload{
				InputMessages: []genai.Message{
					{Role: "user", Parts: []genai.ContentPart{{Type: "text", Content: "blocked-body"}}},
				},
			},
		},
	)
	if !span.IsRecording() {
		require.ErrorIs(t, err, genai.ErrInactiveSpan)
		return
	}
	require.NoError(t, err)
}

func assertInternalCopy(t *testing.T, s tracetest.SpanStub) {
	t.Helper()
	require.Equal(t, "invoice-hidden-name", s.Name)
	require.Equal(t, "hidden-scope", s.InstrumentationScope.Name)
	require.Equal(t, "hidden-resource", attrString(s.Resource.Attributes(), "tenant"))
	require.Equal(t, "chat", attrString(s.Attributes, genai.OperationName))
	require.Equal(t, "hidden-attribute", attrString(s.Attributes, "private"))
	set := attribute.NewSet(slices.Clone(s.Attributes)...)
	require.False(t, set.HasValue(genai.InputMessages))
	require.Len(t, s.Events, 1)
	require.Equal(t, "hidden-event", s.Events[0].Name)
	require.Equal(t, "hidden-detail", attrString(s.Events[0].Attributes, "detail"))
	require.Len(t, s.Links, 1)
	require.Equal(t, "hidden-link", attrString(s.Links[0].Attributes, "ref"))
	require.Equal(t, "hidden-status", s.Status.Description)
}

func TestProjectionKeepsSourceOrder(t *testing.T) {
	// Arrange.
	s := tracetest.SpanStub{
		Attributes: []attribute.KeyValue{
			attribute.String("private", "hidden"),
			attribute.String(genai.OperationName, "chat"),
		},
	}
	source := s.Snapshot()
	first := source.Attributes()[0]
	sink := restrictedSink{allow: func(bool) error { return nil }}
	// Act.
	_, ok := sink.project(source)
	// Assert.
	require.True(t, ok)
	require.Equal(t, first, source.Attributes()[0])
}

// The synthetic internal record has scalar attributes only. Detach every
// mutable slice at receipt, before the next synchronous processor runs.
// Resource and scope attribute sets are immutable SDK values.
type internalSink struct {
	mu      sync.Mutex
	records tracetest.SpanStubs
}

func (s *internalSink) Shutdown(context.Context) error { return nil }
func (s *internalSink) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, span := range spans {
		record := tracetest.SpanStubFromReadOnlySpan(span)
		record.Attributes = slices.Clone(record.Attributes)
		record.Events = slices.Clone(record.Events)
		for i, e := range record.Events {
			record.Events[i].Attributes = slices.Clone(e.Attributes)
		}
		record.Links = slices.Clone(record.Links)
		for i, l := range record.Links {
			record.Links[i].Attributes = slices.Clone(l.Attributes)
		}
		s.records = append(s.records, record)
	}
	return nil
}
