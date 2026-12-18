package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"

	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

func TestLoadFailureHasNoUse(t *testing.T) {
	// Arrange.
	p, out := metrytest.NewTestProvider(t)
	tr, err := genai.NewTrackerFromProvider(p)
	require.NoError(t, err)
	// Act.
	_, err = useInstruction(t.Context(), tr.Recorder(), map[string]string{"v1": "private-text"}, "missing")
	// Assert.
	require.ErrorIs(t, err, errLoad)
	require.NoError(t, p.ForceFlush(t.Context()))
	require.Empty(t, out.GetSpans())
}

var errLoad = errors.New("instruction not available")

type usedInstruction struct {
	model, tool trace.SpanContext
	ref         metry.AsyncHandle
}

func useInstruction(
	ctx context.Context,
	r genai.Recorder,
	catalog map[string]string,
	version string,
) (usedInstruction, error) {
	text, ok := catalog[version]
	if !ok || text == "" {
		return usedInstruction{}, errLoad
	}
	identity := genai.CausalIdentity{
		Kind:           genai.IdentityOperation,
		RunID:          "private-run",
		OperationID:    "private-model",
		PromptIdentity: version,
	}
	child, h, err := r.StartOperation(
		ctx,
		genai.Operation{Name: "chat", Locality: genai.ExecutionRemote},
		genai.RecordingOptions{Identity: identity},
	)
	if err != nil {
		return usedInstruction{}, err
	}
	defer func() { _ = h.Close() }()
	tool, err := observeTool(child, r)
	if err != nil {
		return usedInstruction{}, err
	}
	ref, err := metry.NewAsyncHandle(child)
	if err != nil {
		return usedInstruction{}, err
	}
	payload := genai.Payload{SystemInstructions: []genai.ContentPart{{Type: "text", Content: text}}}
	err = h.Finish(genai.OperationResult{Status: genai.OperationStatusOK, Payload: payload})
	return usedInstruction{trace.SpanContextFromContext(child), tool, ref}, err
}

func TestUsedInstruction(t *testing.T) {
	// Arrange.
	p, out := metrytest.NewTestProvider(t)
	tr, err := genai.NewTrackerFromProvider(p)
	require.NoError(t, err)
	r := tr.Recorder()
	catalog := map[string]string{"private-v1": "private-old", "private-v2": "private-used"}
	const version = "private-v2"
	root, workflow, err := r.StartWorkflow(
		t.Context(),
		genai.WorkflowInvocation{Name: "report"},
		genai.RecordingOptions{},
	)
	require.NoError(t, err)
	// Act.
	used, err := useInstruction(root, r, catalog, version)
	require.NoError(t, err)
	other, branch := observeAgent(root, r, genai.ExecutionLocal, "check", "private-agent")
	joined, join, err := r.StartAgent(
		root,
		genai.AgentInvocation{Name: "join", Locality: genai.ExecutionLocal},
		genai.RecordingOptions{Links: []metry.AsyncHandle{used.ref, other}},
	)
	require.NoError(t, err)
	snapshot, err := metry.TraceSnapshotFromContext(joined)
	require.NoError(t, err)
	token, err := snapshot.Marshal()
	require.NoError(t, err)
	require.NoError(t, join.Finish(genai.InvocationResult{Status: genai.OperationStatusOK}))
	require.NoError(t, workflow.Finish(genai.InvocationResult{Status: genai.OperationStatusOK}))
	parsed, err := metry.ParseTraceSnapshot(token)
	require.NoError(t, err)
	restored, err := p.ContextWithTraceSnapshot(t.Context(), parsed)
	require.NoError(t, err)
	resumed, end, err := r.StartAgent(
		restored,
		genai.AgentInvocation{Name: "resume", Locality: genai.ExecutionLocal},
		genai.RecordingOptions{Detached: true},
	)
	require.NoError(t, err)
	require.NoError(t, end.Finish(genai.InvocationResult{Status: genai.OperationStatusOK}))
	require.NoError(
		t,
		tr.EvaluationRecorder().
			Record(t.Context(), genai.Evaluation{ObservationID: "private-late", TraceReference: &used.ref, Metric: genai.EvaluationFaithfulness, Status: genai.EvaluationSucceeded, Score: new(1.0)}),
	)
	require.NoError(t, p.ForceFlush(t.Context()))
	// Assert.
	spans := out.GetSpans()
	require.Len(t, spans, 7)
	require.NotContains(t, fmt.Sprint(spans), "private-")
	index := map[trace.SpanID]tracetest.SpanStub{}
	const key = "metry.causal.prompt_identity"
	for _, span := range spans {
		index[span.SpanContext.SpanID()] = span
		require.False(t, testutil.SpanStubHasAttr(span, genai.SystemInstructions))
		require.Equal(t, span.SpanContext.Equal(used.model), testutil.SpanStubHasAttr(span, key))
	}
	model := index[used.model.SpanID()]
	require.Equal(
		t,
		fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(version))),
		testutil.SpanStubStringAttr(t, model, key),
	)
	require.True(t, index[used.tool.SpanID()].Parent.Equal(used.model))
	rootSC := trace.SpanContextFromContext(root)
	require.True(t, index[branch.SpanID()].Parent.Equal(rootSC))
	require.True(t, model.Parent.Equal(rootSC))
	merge := index[trace.SpanContextFromContext(joined).SpanID()]
	require.Len(t, merge.Links, 2)
	require.True(t, hasLink(merge, branch) && hasLink(merge, used.model))
	detached := index[trace.SpanContextFromContext(resumed).SpanID()]
	require.False(t, detached.Parent.IsValid())
	require.True(t, hasLink(detached, merge.SpanContext))
	late := spans[len(spans)-1]
	require.False(t, late.Parent.IsValid())
	require.True(t, hasLink(late, used.model))
	require.Len(t, late.Events, 1)
	require.Equal(t, "gen_ai.evaluation.result", late.Events[0].Name)
}
