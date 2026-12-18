package hostevidence

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/skosovsky/metry/genai"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

type hit struct {
	Index int
	Score float64
}
type selection struct {
	Key   string
	Score float64
}

const maxItems = 16

func fixtureIDs() []string { return []string{"private-A", "private-B", "private-C"} }

func TestRejectRank(t *testing.T) {
	inputs := fixtureIDs()
	// Arrange.
	for _, items := range [][]hit{{{0, 0}}, {{-1, 0}}, {{4, 0}}, {{1, 0}, {1, 0}}, {{1, math.NaN()}}} {
		// Act.
		got, err := byIndex(inputs, items, true)
		// Assert.
		require.Error(t, err)
		require.Zero(t, got)
	}
	for _, items := range [][]selection{{{"absent", 0}}, {{inputs[0], 1}, {inputs[0], 0}}, {{inputs[1], math.Inf(1)}}} {
		got, err := byID(inputs, items, true)
		require.Error(t, err)
		require.Zero(t, got)
	}
	got, err := byIndex([]string{"A", "A"}, nil, true)
	require.Error(t, err)
	require.Zero(t, got)
}

type movement struct {
	From, To int
	Status   string
}
type ranking struct {
	Result genai.RetrievalResult
	Moves  map[string]movement
}

var errRank = errors.New("invalid ranking")

// Adapter one returns one-based input positions in output order.
func byIndex(input []string, hits []hit, complete bool) (ranking, error) {
	if len(input) > maxItems || len(hits) > len(input) {
		return ranking{}, errRank
	}
	rows := make([]selection, 0, len(hits))
	for _, h := range hits {
		if h.Index < 1 || h.Index > len(input) {
			return ranking{}, errRank
		}
		rows = append(rows, selection{input[h.Index-1], h.Score})
	}
	return byID(input, rows, complete)
}

// Adapter two returns scored IDs. Moves and completeness remain host facts.
func byID(input []string, rows []selection, complete bool) (ranking, error) {
	if len(input) > maxItems || len(rows) > len(input) {
		return ranking{}, errRank
	}
	moves := make(map[string]movement, len(input))
	missing := "unknown"
	if complete {
		missing = "excluded"
	}
	for i, id := range input {
		if id == "" || len(id) > 256 || !utf8.ValidString(id) || moves[id].From != 0 {
			return ranking{}, errRank
		}
		moves[id] = movement{i + 1, 0, missing}
	}
	result := genai.RetrievalResult{ReturnedDocuments: len(rows), Status: genai.OperationStatusOK}
	for i, r := range rows {
		m, found := moves[r.Key]
		if !found || m.To != 0 || math.IsNaN(r.Score) || math.IsInf(r.Score, 0) {
			return ranking{}, errRank
		}
		moves[r.Key] = movement{m.From, i + 1, "selected"}
		result.Documents = append(result.Documents, genai.RetrievalDocument{ID: r.Key, Relevance: &r.Score})
	}
	return ranking{result, moves}, nil
}

func TestRanking(t *testing.T) {
	inputs := fixtureIDs()
	for _, complete := range []bool{true, false} {
		// Arrange.
		hits := []hit{{3, 0.9}}
		rows := []selection{{inputs[2], 0.9}}
		if complete {
			hits = append(hits, hit{1, 0})
			rows = append(rows, selection{inputs[0], 0})
		}
		// Act.
		a, err := byIndex(inputs, hits, complete)
		require.NoError(t, err)
		b, err := byID(inputs, rows, complete)
		require.NoError(t, err)
		// Assert.
		require.Equal(t, a, b)
		require.Equal(t, movement{3, 1, "selected"}, a.Moves[inputs[2]])
		if complete {
			require.Equal(t, movement{1, 2, "selected"}, a.Moves[inputs[0]])
			require.Equal(t, movement{2, 0, "excluded"}, a.Moves[inputs[1]])
		} else {
			require.Equal(t, "unknown", a.Moves[inputs[0]].Status)
			require.Equal(t, "unknown", a.Moves[inputs[1]].Status)
		}
		for _, rank := range []ranking{a, b} {
			checkRankingExport(t, rank.Result)
		}
	}
}

func checkRankingExport(t *testing.T, r genai.RetrievalResult) {
	t.Helper()
	const limit = 256
	p, out := metrytest.NewTestProvider(t)
	tr, err := genai.NewTrackerFromProvider(p, genai.WithPayloadByteLimit(limit))
	require.NoError(t, err)
	_, h, err := tr.StartRetrieval(
		t.Context(),
		"",
		genai.RetrievalRequest{Source: "private-index", Query: "private-text", Locality: genai.ExecutionLocal},
	)
	require.NoError(t, err)
	require.NoError(t, h.Finish(r))
	require.NoError(t, p.ForceFlush(t.Context()))
	spans := out.GetSpans()
	require.Len(t, spans, 1)
	require.NotContains(t, fmt.Sprint(spans), "private-")
	require.False(t, testutil.SpanStubHasAttr(spans[0], genai.RetrievalQuery))
	raw := metrytest.CompactPayload(t, metrytest.StructuredAttr(t, spans[0], genai.RetrievalDocuments))
	require.LessOrEqual(t, len(raw), limit)
	var docs []struct {
		ID    string   `json:"id"`
		Score *float64 `json:"score"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &docs))
	t.Logf("host_count=%d wire_count=%d bytes=%d", len(r.Documents), len(docs), len(raw))
	require.Len(t, docs, min(2, len(r.Documents)))
	require.Equal(t, len(r.Documents) > 2, testutil.SpanStubHasAttr(spans[0], genai.RetrievalDocumentsTruncated))
	require.EqualValues(t, len(r.Documents), testutil.SpanStubInt64Attr(t, spans[0], genai.RetrievalReturnedDocuments))
	for i, d := range docs {
		require.Equal(t, fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(r.Documents[i].ID))), d.ID)
		require.Equal(t, r.Documents[i].Relevance, d.Score)
	}
}

func TestRankingExportLimit(t *testing.T) {
	inputs := fixtureIDs()
	// Arrange.
	hits := []hit{{1, 0.7}, {3, 0.6}, {2, 0.5}}
	// Act.
	ranked, err := byIndex(inputs, hits, true)
	// Assert.
	require.NoError(t, err)
	checkRankingExport(t, ranked.Result)
	require.Equal(t, 3, ranked.Moves[inputs[1]].To)
}
