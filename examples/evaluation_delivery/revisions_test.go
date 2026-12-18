package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/skosovsky/metry/genai"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

type revision struct {
	number int
	result genai.Evaluation
}

type history struct {
	current  int
	versions map[int]genai.Evaluation
}

func (h *history) accept(r revision) {
	if _, ok := h.versions[r.number]; ok {
		return
	}
	h.versions[r.number] = r.result
	h.current = max(h.current, r.number)
}

func TestLateRevision(t *testing.T) {
	// Arrange. Host assigns immutable revision numbers for this single logical key.
	p, out := metrytest.NewTestProvider(t)
	host, err := newHost(p)
	require.NoError(t, err)
	zero, one := 0.0, 1.0
	first := revision{1, assessment("same", 1, genai.EvaluationSucceeded, &zero)}
	second := revision{2, assessment("same", 1, genai.EvaluationSucceeded, &one)}
	require.Equal(t, first.result.ObservationID, second.result.ObservationID)
	journal := history{versions: make(map[int]genai.Evaluation)}
	// Act.
	for _, r := range []revision{first, second, first} {
		journal.accept(r)
		require.NoError(t, host.evaluations.Record(t.Context(), r.result))
	}
	require.NoError(t, p.ForceFlush(t.Context()))
	// Assert.
	require.Equal(t, 2, journal.current)
	require.Len(t, journal.versions, 2)
	require.Equal(t, first.result, journal.versions[1])
	require.Equal(t, second.result, journal.versions[journal.current])
	spans := out.GetSpans()
	require.Len(t, spans, 3)
	for i, score := range []float64{0, 1, 0} {
		require.InDelta(t, score, testutil.SpanStubFloat64Attr(t, spans[i], genai.EvaluationScore), 0)
	}
}
