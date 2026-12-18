// Command evaluation_delivery separates one host decision from its delivery attempts.
package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
	"github.com/skosovsky/metry/testutil"
)

const (
	check       = "message_usability"
	version     = check + "_v1"
	counterName = "app_checks_total"
	threshold   = 0.8
)

var errInvalidCheck = errors.New("invalid or repeated completion")

// A single worker owns this in-memory fixture. Production storage belongs to the host.
type host struct {
	operations  genai.Recorder
	evaluations *genai.EvaluationRecorder
	counter     metry.CounterMetric
	completed   map[string]genai.Evaluation
}

func newHost(p *metry.Provider) (*host, error) {
	profile := genai.DefaultProfile()
	profile.EvaluationNames = []genai.EvaluationMetric{check}
	tr, err := genai.NewTrackerFromProvider(p, genai.WithProfile(profile))
	if err != nil {
		return nil, err
	}
	counter, err := metry.NewMetricsRegistry(p).NewCounter(counterName)
	if err != nil {
		return nil, err
	}
	if !counter.OK() {
		return nil, errors.New("missing check counter")
	}
	return &host{
		operations:  tr.Recorder(),
		evaluations: tr.EvaluationRecorder(),
		counter:     counter,
		completed:   make(map[string]genai.Evaluation),
	}, nil
}

func assessment(call string, trial uint64, status genai.EvaluationStatus, score *float64) genai.Evaluation {
	return genai.Evaluation{
		ObservationID: fmt.Sprintf("%q/%s/%d", call, version, trial),
		Metric:        check,
		Status:        status,
		Score:         score,
	}
}

func labels(verdict string) metry.Labels {
	return metry.Labels{"check_version": version, "verdict": verdict}
}

func (h *host) complete(ctx context.Context, e genai.Evaluation) error {
	if err := e.Validate(); err != nil {
		return err
	}
	if _, exists := h.completed[e.ObservationID]; exists || e.Metric != check {
		return errInvalidCheck
	}
	verdict := "error"
	switch e.Status {
	case genai.EvaluationSucceeded:
		if e.Score == nil {
			return errInvalidCheck
		}
		score := *e.Score
		e.Score = &score
		verdict = "fail"
		if score >= threshold {
			verdict = "pass"
		}
	case genai.EvaluationSkipped:
		verdict = "skipped"
	case genai.EvaluationFailed:
		verdict = "error"
	}
	h.completed[e.ObservationID] = e
	h.counter.Add(ctx, 1, labels(verdict))
	return h.deliver(ctx, e.ObservationID)
}

func (h *host) deliver(ctx context.Context, id string) error {
	return h.evaluations.Record(ctx, h.completed[id])
}

func (h *host) demo(ctx context.Context) error {
	one, zero := 1.0, 0.0
	last := assessment("four", 1, genai.EvaluationFailed, nil)
	for _, e := range []genai.Evaluation{
		assessment("one", 1, genai.EvaluationSucceeded, &one),
		assessment("two", 1, genai.EvaluationSucceeded, &zero),
		assessment("three", 1, genai.EvaluationSkipped, nil),
		last,
	} {
		if err := h.complete(ctx, e); err != nil {
			return err
		}
	}
	return h.deliver(ctx, last.ObservationID)
}

func run(ctx context.Context) error {
	spans := testutil.NewInMemoryTraceExporter()
	metrics := testutil.NewInMemoryMetricExporter()
	p, err := metry.New(
		ctx,
		metry.WithServiceName("evaluation-example"),
		metry.WithExporter(spans.SDKSpanExporter()),
		metry.WithMetricExporter(metrics.SDKExporter()),
		metry.WithSampler(metry.AlwaysSample()),
	)
	if err != nil {
		return err
	}
	defer func() { _ = p.Shutdown(context.Background()) }()
	h, err := newHost(p)
	if err != nil {
		return err
	}
	if err = h.operations.RecordOperation(
		ctx,
		genai.Operation{Name: "chat", Locality: genai.ExecutionRemote},
		genai.OperationResult{Status: genai.OperationStatusOK, Duration: time.Second},
	); err != nil {
		return err
	}
	if err = h.demo(ctx); err != nil {
		return err
	}
	if err = p.ForceFlush(ctx); err != nil {
		return err
	}
	fmt.Printf("%d completed checks, %d spans including one model operation\n", len(h.completed), spans.Len())
	return nil
}

func main() {
	if err := run(context.Background()); err != nil {
		panic(err)
	}
}
