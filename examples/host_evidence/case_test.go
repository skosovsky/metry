package hostevidence

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/stretchr/testify/require"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

type candidate struct {
	Approved                        bool
	Question, Period, ReportVersion string
	Reference                       *int
}

func TestReviewGate(t *testing.T) {
	// Arrange.
	valid := candidate{true, "synthetic-profit", "Q1", "pl-v1", new(20)}
	for _, omit := range []func(*candidate){
		func(c *candidate) { c.Approved = false }, func(c *candidate) { c.Reference = nil }, func(c *candidate) { c.Question = "" }, func(c *candidate) { c.ReportVersion = "" }, func(c *candidate) { c.Period = "" }} {
		c := valid
		omit(&c)
		calls := 0
		// Act.
		_, ok := runCase(c, "set-v1", func(targetInput) int { calls++; return 20 })
		// Assert.
		require.False(t, ok)
		require.Zero(t, calls)
	}
}

func TestPartialAssociation(t *testing.T) {
	// Arrange.
	p, out := metrytest.NewTestProvider(t)
	tr, err := genai.NewTrackerFromProvider(p)
	require.NoError(t, err)
	e, ok := runCase(
		candidate{true, "synthetic-profit", "Q1", "pl-v1", new(20)},
		"set-v1",
		func(targetInput) int { return 20 },
	)
	require.True(t, ok)
	e.Association.TrialID = ""
	// Act.
	err = tr.EvaluationRecorder().Record(t.Context(), e)
	// Assert.
	require.ErrorIs(t, err, genai.ErrInvalidObservation)
	require.NoError(t, p.ForceFlush(t.Context()))
	require.Empty(t, out.GetSpans())
}

// targetInput excludes the answer key. The host grants access before evaluation.
type targetInput struct{ Question, Period, ReportVersion string }

func digest(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func runCase(c candidate, revision string, target func(targetInput) int) (genai.Evaluation, bool) {
	if !c.Approved || c.Question == "" || c.Reference == nil || c.ReportVersion == "" || c.Period == "" ||
		revision == "" {
		return genai.Evaluation{}, false
	}
	input := targetInput{c.Question, c.Period, c.ReportVersion}
	id := digest(input)
	trial := "synthetic/" + revision + "/" + id + "/0"
	score := 0.0
	if target(input) == *c.Reference {
		score = 1
	}
	return genai.Evaluation{
		ObservationID: trial,
		Metric:        "exact_profit",
		Status:        genai.EvaluationSucceeded,
		Score:         &score,
		Association: genai.EvaluationAssociation{
			ExperimentID:     "synthetic",
			DatasetReference: revision,
			CaseID:           id,
			TrialID:          trial,
		},
		Provenance: genai.EvaluationProvenance{
			TargetReference: digest([]string{"pnl", input.Period, input.ReportVersion}),
			GraderReference: "exact-int-v1",
		},
	}, true
}

type record struct {
	Revision string `json:"revision"`
	TrialID  string `json:"trial_id"`
	Verdict  bool   `json:"verdict"`
}

func TestIndependentCaseEvidence(t *testing.T) {
	// Arrange. Approved data, independent from telemetry.
	cases := []candidate{
		{true, "synthetic-profit", "Q1", "pl-v1", new(20)},
		{true, "synthetic-profit", "Q2", "pl-v2", new(30)},
	}
	revision := digest(cases)
	var reference []record
	for _, mode := range []string{"sample", "never", "off"} {
		sampler := metry.AlwaysSample()
		if mode == "never" {
			sampler = metry.NeverSample()
		}
		p, out := metrytest.NewTestProvider(t, metry.WithSampler(sampler))
		tr, err := genai.NewTrackerFromProvider(p)
		require.NoError(t, err)
		recorder := genai.NoopEvaluationRecorder()
		if mode != "off" {
			recorder = tr.EvaluationRecorder()
		}
		// Act.
		var stored []record
		var results []genai.Evaluation
		for _, c := range cases {
			e, ok := runCase(c, revision, func(in targetInput) int {
				if in.Period == "Q1" {
					return 20
				}
				return 31
			})
			require.True(t, ok)
			require.NoError(t, e.Validate())
			results = append(results, e)
			stored = append(stored, record{revision, e.Association.TrialID, *e.Score == 1})
			require.NoError(t, recorder.Record(t.Context(), e))
		}
		encoded, err := json.Marshal(stored)
		require.NoError(t, err)
		var loaded []record
		require.NoError(t, json.Unmarshal(encoded, &loaded))
		require.NoError(t, p.ForceFlush(t.Context()))
		// Assert.
		require.Equal(t, stored, loaded)
		require.NotEqual(t, results[0].Association.CaseID, results[1].Association.CaseID)
		require.NotEqual(t, results[0].Provenance.TargetReference, results[1].Provenance.TargetReference)
		for i, e := range results {
			require.Equal(t, revision, e.Association.DatasetReference)
			require.NotEmpty(t, e.Association.ExperimentID)
			require.NotEmpty(t, e.Association.TrialID)
			require.Equal(t, "exact-int-v1", e.Provenance.GraderReference)
			require.Equal(t, i == 0, loaded[i].Verdict)
		}
		t.Logf("%s saved=%v", mode, loaded)
		if mode == "sample" {
			reference = loaded
			require.Len(t, out.GetSpans(), 2)
			require.NotContains(t, fmt.Sprint(out.GetSpans()), cases[0].Question)
		} else {
			require.Equal(t, reference, loaded)
			require.Empty(t, out.GetSpans())
		}
	}
}

func TestSnapshotDoesNotRestoreCase(t *testing.T) {
	// Arrange. Host-local inputs are not propagated.
	type caseKey struct{}
	p, _ := metrytest.NewTestProvider(t)
	local := context.WithValue(t.Context(), caseKey{}, candidate{true, "synthetic-profit", "Q1", "pl-v1", new(20)})
	ctx, end, err := p.StartSpan(local, "host", "review")
	require.NoError(t, err)
	original := trace.SpanContextFromContext(ctx)
	snap, err := metry.TraceSnapshotFromContext(ctx)
	require.NoError(t, err)
	token, err := snap.Marshal()
	require.NoError(t, err)
	end()
	// Act.
	parsed, err := metry.ParseTraceSnapshot(token)
	require.NoError(t, err)
	restored, err := p.ContextWithTraceSnapshot(t.Context(), parsed)
	// Assert.
	require.NoError(t, err)
	require.Equal(t, original.TraceID(), trace.SpanContextFromContext(restored).TraceID())
	require.Equal(t, original.SpanID(), trace.SpanContextFromContext(restored).SpanID())
	require.Nil(t, restored.Value(caseKey{}))
}

func TestReportRevisionWithinPeriod(t *testing.T) {
	// Arrange. Change only the report version, holding period and reference fixed.
	first := candidate{true, "synthetic-profit", "Q1", "pl-v1", new(20)}
	second := first
	second.ReportVersion = "pl-v2"
	third := second
	third.Period = "Q2"
	revision := digest([]candidate{first, second, third})
	p, out := metrytest.NewTestProvider(t)
	tr, err := genai.NewTrackerFromProvider(p)
	require.NoError(t, err)
	target := func(targetInput) int { return 20 }
	// Act.
	a, ok := runCase(first, revision, target)
	require.True(t, ok)
	b, ok := runCase(second, revision, target)
	require.True(t, ok)
	c, ok := runCase(third, revision, target)
	require.True(t, ok)
	require.NotEqual(t, b.Association.CaseID, c.Association.CaseID)
	require.NotEqual(t, b.Provenance.TargetReference, c.Provenance.TargetReference)
	for _, e := range []genai.Evaluation{a, b} {
		require.NoError(t, tr.EvaluationRecorder().Record(t.Context(), e))
	}
	require.NoError(t, p.ForceFlush(t.Context()))
	// Assert.
	require.NotEqual(t, a.Association.CaseID, b.Association.CaseID)
	require.NotEqual(t, a.Association.TrialID, b.Association.TrialID)
	require.NotEqual(t, a.Provenance.TargetReference, b.Provenance.TargetReference)
	spans := out.GetSpans()
	require.Len(t, spans, 2)
	for _, key := range []string{"metry.evaluation.case_id", "metry.evaluation.trial_id", "metry.evaluation.target_reference"} {
		x := testutil.SpanStubStringAttr(t, spans[0], key)
		y := testutil.SpanStubStringAttr(t, spans[1], key)
		require.Contains(t, x, "sha256:")
		require.Contains(t, y, "sha256:")
		require.NotEqual(t, x, y)
	}
}
