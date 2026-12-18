package genai

import (
	"fmt"
	"testing"

	"go.opentelemetry.io/otel/attribute"

	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConformanceAccountingAndWireEvidenceRejectSafeMismatches(t *testing.T) {
	for _, scenario := range []string{"logical", "duplicate", "missing_zero", "missing_evidence", "owner_units",
		"enum", "missing_enum", "event_name", "event_owner", "event_field", "payload_enum",
		"missing_payload", "duplicate_payload", "envelope_fields", "duplicate_tool"} {
		t.Run(scenario, func(t *testing.T) {
			// Arrange: expected known-zero usage and actual exporter/write witnesses.
			profile := DefaultProfile()
			declaration := AdapterDeclaration{ProfileID: Schema().ID(), Mapping: Schema().Mapping(),
				Boundaries: []string{profileModelBoundary}}
			observation := zeroAccountingObservation()
			switch scenario {
			case "logical":
				observation.Boundary, observation.Operation = string(IdentityLogical), string(IdentityLogical)
				declaration.Boundaries = []string{string(IdentityLogical)}
			case "duplicate":
				observation.Accounting.Actual[0].Count = 2
			case "duplicate_tool":
				declaration.Boundaries = []string{"tool"}
				observation = ObservedBoundary{Boundary: "tool", Operation: profileToolOperation,
					Accounting: &AccountingEvidence{ExpectedSpans: 1, ActualSpans: 1,
						Expected: []AccountingMeasurement{{Instrument: ToolDurationMetricName, Count: 1, Total: 1}},
						Actual:   []AccountingMeasurement{{Instrument: ToolDurationMetricName, Count: 2, Total: 1}}}}
				field, _ := declaredField(OperationName)
				observation.Fields = []ProfileField{field}
			case "missing_zero":
				observation.Accounting.Actual = nil
			case "missing_evidence":
				observation.Accounting = nil
			case "owner_units":
				declaration.Units = []FieldUnitDeclaration{{Field: UsageCost, Unit: UnitCurrency}}
			case "enum":
				observation.Enums[0].Value = "private_fixture_secret"
			case "missing_enum":
				observation.Enums = nil
			case "event_name", "event_owner", "event_field":
				event := ObservedEvent{Name: "gen_ai.evaluation.result", Owner: "metry.genai"}
				switch scenario {
				case "event_name":
					event.Name = "private_fixture_secret"
				case "event_owner":
					event.Owner = "private_fixture_secret"
				default:
					event.Fields = []ProfileField{{Name: "private_fixture_secret"}}
				}
				observation.Events = []ObservedEvent{event}
			case "payload_enum":
				observation.Payloads = []PayloadEvidence{{Attribute: InputMessages,
					Value: fixtureValue(t, `[{"role":"private_fixture_secret","parts":[]}]`)}}
			case "missing_payload":
				field, _ := declaredField(InputMessages)
				observation.Fields = append(observation.Fields, field)
			case "duplicate_payload":
				observation.Payloads = []PayloadEvidence{
					{
						Attribute: InputMessages,
						Value:     fixtureValue(t, `[]`),
					},
					{Attribute: InputMessages, Value: fixtureValue(t, `[]`)},
				}
			case "envelope_fields":
				observation.Payloads = []PayloadEvidence{{Attribute: InputMessages,
					Value: fixtureValue(t, `{"truncated":true,"private_fixture_secret":"secret"}`)}}
			}
			// Act.
			report, err := CheckConformance(testContract(profile, false), []AdapterDeclaration{declaration},
				func() ([]ObservedBoundary, error) { return []ObservedBoundary{observation}, nil })
			// Assert: secret names/values never enter diagnostics or report fields.
			require.NoError(t, err)
			assert.False(t, report.Passed(), "%+v", report.Checks)
			assert.NotContains(t, fmt.Sprint(report), "private_fixture_secret")
		})
	}
}

func TestConformanceToolPayloadKeepsHostOwnedEnvelopeLikeKeys(t *testing.T) {
	for _, channel := range []string{ToolCallArguments, ToolCallResult} {
		// Arrange: these are business JSON keys, not a typed message envelope.
		profile := DefaultProfile()
		declaration := AdapterDeclaration{ProfileID: Schema().ID(), Mapping: Schema().Mapping(),
			Boundaries: []string{"tool"}}
		observation := ObservedBoundary{Boundary: "tool", Operation: profileToolOperation,
			Accounting: &AccountingEvidence{ExpectedSpans: 1, ActualSpans: 1},
			Payloads: []PayloadEvidence{{Attribute: channel,
				Value: fixtureValue(t, `{"truncated":true,"reason":"private_fixture_secret"}`)}}}
		operationField, _ := declaredField(OperationName)
		payloadField, _ := declaredField(channel)
		observation.Fields = []ProfileField{operationField, payloadField}
		addToolEvidence(&observation)
		// Act.
		report, err := CheckConformance(testContract(profile, false), []AdapterDeclaration{declaration},
			func() ([]ObservedBoundary, error) { return []ObservedBoundary{observation}, nil })
		// Assert: BYOT structure is accepted without echoing its content.
		require.NoError(t, err)
		assert.True(t, report.Passed(), "%+v", report.Checks)
		assert.NotContains(t, fmt.Sprint(report), "private_fixture_secret")
	}
}

func TestConformanceIntegerAccountingPreservesPrecision(t *testing.T) {
	for _, mismatch := range []bool{false, true} {
		// Arrange: adjacent integers beyond float64's exact integer range.
		profile := DefaultProfile()
		declaration := AdapterDeclaration{ProfileID: Schema().ID(), Mapping: Schema().Mapping(),
			Boundaries: []string{profileModelBoundary}}
		observation := zeroAccountingObservation()
		const tokens = int64(1<<53 + 1)
		observation.Usage.InputTokens = Observe(int(tokens), UnitTokens, SourceMeasured)
		observation.Accounting.Expected[0].IntegerTotal = tokens
		observation.Accounting.Actual[0].IntegerTotal = tokens
		if mismatch {
			observation.Accounting.Actual[0].IntegerTotal--
		}
		// Act.
		report, err := CheckConformance(testContract(profile, false), []AdapterDeclaration{declaration},
			func() ([]ObservedBoundary, error) { return []ObservedBoundary{observation}, nil })
		// Assert: float conversion must not hide a one-token discrepancy.
		require.NoError(t, err)
		assert.Equal(t, !mismatch, report.Passed(), "%+v", report.Checks)
	}
}

func zeroAccountingObservation() ObservedBoundary {
	fields := make([]ProfileField, 0, 4)
	for _, name := range []string{OperationName, InputTokens, measurementProvenanceKey(InputTokens) + ".source", measurementProvenanceKey(InputTokens) + ".unit"} {
		field, _ := declaredField(name)
		fields = append(fields, field)
	}
	return ObservedBoundary{
		Boundary: profileModelBoundary, Operation: profileChatOperation, Fields: fields,
		Usage: Usage{InputTokens: Observe(0, UnitTokens, SourceMeasured)},
		Accounting: &AccountingEvidence{ExpectedSpans: 1, ActualSpans: 1,
			Expected: []AccountingMeasurement{{Instrument: InputTokenUsageMetricName, Count: 1, Total: 0}},
			Actual:   []AccountingMeasurement{{Instrument: InputTokenUsageMetricName, Count: 1, Total: 0}}},
		Enums: []ObservedEnum{{Name: measurementProvenanceKey(InputTokens) + ".source", Value: string(SourceMeasured)},
			{Name: measurementProvenanceKey(InputTokens) + ".unit", Value: string(UnitTokens)}},
	}
}

func TestConformanceRejectsDuplicateModelTimingMeasurements(t *testing.T) {
	for _, instrument := range []string{InferenceDurationMetricName, TTFTMetricName,
		DerivedOutputTokensPerSecondMetricName, DerivedMeanOutputTokenIntervalMetricName} {
		t.Run(instrument, func(t *testing.T) {
			// Arrange: one scenario observation, two actual histogram writes.
			profile := DefaultProfile()
			declaration := AdapterDeclaration{ProfileID: Schema().ID(), Mapping: Schema().Mapping(),
				Boundaries: []string{profileModelBoundary}}
			observation := zeroAccountingObservation()
			observation.Accounting.Expected = append(observation.Accounting.Expected,
				AccountingMeasurement{Instrument: instrument, Count: 1, Total: 1})
			observation.Accounting.Actual = append(observation.Accounting.Actual,
				AccountingMeasurement{Instrument: instrument, Count: 2, Total: 1})
			// Act.
			report, err := CheckConformance(testContract(profile, false), []AdapterDeclaration{declaration},
				func() ([]ObservedBoundary, error) { return []ObservedBoundary{observation}, nil })
			// Assert: timing/quality counts are not mistaken for series counts.
			require.NoError(t, err)
			assert.False(t, report.Passed(), "%+v", report.Checks)
		})
	}
}

func TestConformanceKnownZeroAndPolicyEncodedPayloadEnums(t *testing.T) {
	for _, policy := range []string{profileRedactPolicy, profileHashPolicy, profileRawPolicy} {
		// Arrange.
		profile := DefaultProfile()
		profile.PayloadPolicyID = policy
		profile.AllowRaw = policy == profileRawPolicy
		declaration := AdapterDeclaration{ProfileID: Schema().ID(), Mapping: Schema().Mapping(),
			Boundaries: []string{
				profileModelBoundary,
			}, Units: []FieldUnitDeclaration{{Field: InputTokens, Unit: UnitTokens}}}
		observation := zeroAccountingObservation()
		role := redactedPayloadText
		switch policy {
		case profileHashPolicy:
			role = fingerprintPayloadLabel("private_fixture_secret")
		case profileRawPolicy:
			role = "private_fixture_secret"
		}
		observation.Payloads = []PayloadEvidence{{Attribute: InputMessages,
			Value: fixtureValue(t, fmt.Sprintf(`[{"role":%q,"parts":[{"type":"tool_call","name":"lookup"}]}]`, role))}}
		field, _ := declaredField(InputMessages)
		observation.Fields = append(observation.Fields, field)
		// Act.
		report, err := CheckConformance(testContract(profile, profile.AllowRaw), []AdapterDeclaration{declaration},
			func() ([]ObservedBoundary, error) { return []ObservedBoundary{observation}, nil })
		// Assert.
		require.NoError(t, err)
		assert.True(t, report.Passed(), "%+v", report.Checks)
		assert.NotContains(t, fmt.Sprint(report), "private_fixture_secret")
	}
}

func TestConformanceRejectsIncompatibleSeries(t *testing.T) {
	// Arrange.
	observation := zeroAccountingObservation()
	observation.Series = []InstrumentSeries{{Instrument: EmbeddingsDurationMetricName, Count: 1}}
	boundary, ok := findBoundary(profileModelBoundary)
	require.True(t, ok)
	// Act.
	accepted := validAccounting(boundary, observation)
	// Assert.
	require.False(t, accepted)
}

func TestModelBoundaryAccountingMutations(t *testing.T) {
	for _, tc := range []struct {
		kind, locality, instrument string
		count                      uint64
		valid                      bool
	}{
		{"", "remote", InferenceDurationMetricName, 1, true},
		{"", "local", InferenceDurationMetricName, 1, false},
		{"completed", "", InferenceDurationMetricName, 1, false},
		{"", "remote", ObservedOperationDurationMetricName, 1, false},
		{"", "local", ObservedOperationDurationMetricName, 1, true},
		{"", "remote", InferenceDurationMetricName, 2, false},
		{"", "remote", EmbeddingsDurationMetricName, 1, false},
	} {
		// Arrange.
		observation := zeroAccountingObservation()
		for _, kv := range []ObservedEnum{{Name: ExecutionLocalityKey, Value: tc.locality}, {Name: "metry.observation.kind", Value: tc.kind}} {
			if kv.Value != "" {
				field, _ := declaredField(kv.Name)
				observation.Fields = append(observation.Fields, field)
				observation.Enums = append(observation.Enums, kv)
			}
		}
		provider, _ := declaredField(ProviderName)
		observation.Fields = append(observation.Fields, provider)
		m := AccountingMeasurement{Instrument: tc.instrument, Count: tc.count, Total: 1}
		observation.Accounting.Expected = append(observation.Accounting.Expected, m)
		observation.Accounting.Actual = append(observation.Accounting.Actual, m)
		boundary, _ := findBoundary(profileModelBoundary)
		// Act.
		accepted := validAccounting(boundary, observation)
		// Assert.
		require.Equal(t, tc.valid, accepted, "%+v", tc)
	}
}

func TestAddressWithoutPortOmitted(t *testing.T) {
	// Arrange.
	tr, p, reader, spans := newTestTrackerWithMetrics(t, WithRawPayloads())
	// Act.
	err := tr.RecordInteraction(
		t.Context(),
		Meta{Operation: "chat", ServerAddress: "example.test"},
		Payload{},
		Usage{InputTokens: Observe(2, UnitTokens, SourceMeasured)},
	)
	flushTestProvider(t, p)
	// Assert.
	require.NoError(t, err)
	require.False(t, testutil.SpanStubHasAttr(spans.GetSpans()[0], ServerAddress))
	rm := metrytest.CollectResourceMetrics(t, p, reader)
	points := metrytest.FindInt64Histogram(t, rm, metrytest.MetricSelector{Name: InputTokenUsageMetricName}).DataPoints
	require.Len(t, points, 1)
	require.False(t, points[0].Attributes.HasValue(ServerAddress))
}

func TestRequiredSignalAttributes(t *testing.T) {
	// Arrange.
	contract, err := NewContract()
	require.NoError(t, err)
	tool, _ := findBoundary(payloadToolRole)
	remote, _ := findBoundary(agentBoundary)
	observation := ObservedBoundary{Enums: []ObservedEnum{{Name: ExecutionLocalityKey, Value: "remote"}}}
	event := ObservedEvent{Name: "gen_ai.evaluation.result", Owner: "metry.genai"}
	// Act.
	acceptedTool := validSignalFields(tool, observation)
	acceptedAgent := validSignalFields(remote, observation)
	acceptedEvent := validObservedEvent(contract, event)
	// Assert.
	require.False(t, acceptedTool)
	require.False(t, acceptedAgent)
	require.False(t, acceptedEvent)
}

func addToolEvidence(obs *ObservedBoundary) {
	name, _ := declaredField(ToolName)
	status, _ := declaredField(OperationStatus)
	obs.Fields = append(obs.Fields, name, status)
	obs.Enums = append(obs.Enums, ObservedEnum{Name: OperationStatus, Value: OperationStatusOK})
}

func TestDurationRequiresObservedBoundary(t *testing.T) {
	for _, name := range []string{InferenceDurationMetricName, ObservedOperationDurationMetricName} {
		// Arrange.
		observation := zeroAccountingObservation()
		m := AccountingMeasurement{Instrument: name, Count: 1, Total: 1}
		observation.Accounting.Expected = append(observation.Accounting.Expected, m)
		observation.Accounting.Actual = append(observation.Accounting.Actual, m)
		declaration := AdapterDeclaration{
			ProfileID:  Schema().ID(),
			Mapping:    Schema().Mapping(),
			Boundaries: []string{profileModelBoundary},
		}
		// Act.
		report, err := CheckConformance(
			testContract(DefaultProfile(), false),
			[]AdapterDeclaration{declaration},
			func() ([]ObservedBoundary, error) { return []ObservedBoundary{observation}, nil },
		)
		// Assert.
		require.NoError(t, err)
		require.False(t, report.Passed())
	}
}

func TestPayloadMemberNamesAreCaseSensitive(t *testing.T) {
	for _, raw := range []string{`[{"ROLE":"user","parts":[]}]`, `[{"role":"user","PARTS":[]}]`, `[{"role":"user","parts":[{"type":"file","TYPE":"text","content":"urn:demo"}]}]`, `[{"role":"user","parts":[{"type":"text","content":"a","CONTENT":"b"}]}]`} {
		// Arrange.
		contract, err := NewContract(WithRawPayloads())
		require.NoError(t, err)
		witness := PayloadEvidence{Attribute: InputMessages, Value: fixtureValue(t, raw)}
		// Act.
		ok := validPayloadEvidence(contract, witness)
		// Assert.
		require.False(t, ok)
	}
}

func TestMissingUsageWitnesses(t *testing.T) {
	for _, scenario := range []string{"series", "usage", "parent", "provenance"} {
		// Arrange.
		obs := zeroAccountingObservation()
		switch scenario {
		case "series":
			obs.Series = []InstrumentSeries{{Instrument: OutputTokenUsageMetricName, Count: 1}}
		case "provenance":
			obs.Usage.InputTokens.Source = SourceEstimated
		default:
			obs.Usage = Usage{}
			obs.Accounting.Expected = nil
			obs.Accounting.Actual = nil
			if scenario == "parent" {
				obs.Boundary = agentBoundary
				obs.Operation = "invoke_agent"
				name, _ := declaredField(AgentName)
				obs.Fields = append(obs.Fields, name)
			}
		}
		boundary, _ := findBoundary(obs.Boundary)
		// Act.
		ok := validAccounting(boundary, obs)
		// Assert.
		require.False(t, ok, scenario)
	}
}

func TestRetrievalScoreRequiresDouble(t *testing.T) {
	// Arrange.
	value := fixtureValue(t, `[{"score":9007199254740993}]`)
	witness := PayloadEvidence{Attribute: RetrievalDocuments, Value: value}
	// Act.
	valid := validPayloadEvidence(testContract(DefaultProfile(), false), witness)
	// Assert.
	require.False(t, valid)
}

func TestModelIntervalProjection(t *testing.T) {
	for _, tc := range []struct {
		name, metric string
		logical      bool
	}{
		{"embeddings", EmbeddingsDurationMetricName, false},
		{"generate_content", InferenceDurationMetricName, false},
		{"text_completion", InferenceDurationMetricName, false},
		{"custom", ObservedOperationDurationMetricName, false},
		{"chat", InferenceDurationMetricName, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			profile := DefaultProfile()
			for i, d := range profile.Dimensions {
				if d.Key == OperationName {
					profile.Dimensions[i].Values = nil
				}
			}
			tr, p, r, exporter := newTestTrackerWithMetrics(t, WithProfile(profile))
			opts := RecordingOptions{}
			result := OperationResult{Status: OperationStatusOK}
			if tc.logical {
				opts.Identity = CausalIdentity{Kind: IdentityLogical, RunID: "run", OperationID: "summary"}
				result = OperationResult{Status: OperationStatusError, ErrorType: "cancelled"}
			}
			// Act.
			_, handle, err := tr.Recorder().
				StartOperation(t.Context(), Operation{Name: tc.name, Locality: ExecutionRemote}, opts)
			require.NoError(t, err)
			require.NoError(t, handle.Finish(result))
			flushTestProvider(t, p)
			spans := exporter.GetSpans()
			metrics := metrytest.CollectResourceMetrics(t, p, r)
			obs := projectLifecycleWire(t, profile, spans)[0]
			// Assert.
			if tc.logical {
				metrytest.AssertMetricAbsent(t, metrics, metrytest.MetricSelector{Name: tc.metric})
				checkProjectedBoundary(t, tr.Contract(), obs, true)
				obs.Boundary = string(IdentityLogical)
				checkProjectedBoundary(t, tr.Contract(), obs, true)
				obs.Boundary = profileModelBoundary
			} else {
				obs.Accounting.Expected = []AccountingMeasurement{
					{Instrument: tc.metric, Count: 1, Total: spans[0].EndTime.Sub(spans[0].StartTime).Seconds()},
				}
				obs.Accounting.Actual = []AccountingMeasurement{projectFloatAccounting(t, metrics, tc.metric)}
				checkProjectedBoundary(t, tr.Contract(), obs, true)
			}
			wrong := InferenceDurationMetricName
			if tc.metric == InferenceDurationMetricName && !tc.logical {
				wrong = ObservedOperationDurationMetricName
			}
			obs.Accounting.Expected = []AccountingMeasurement{{Instrument: wrong, Count: 1, Total: 1}}
			obs.Accounting.Actual = obs.Accounting.Expected
			checkProjectedBoundary(t, tr.Contract(), obs, false)
		})
	}
}

func checkProjectedBoundary(t *testing.T, c Contract, obs ObservedBoundary, want bool) {
	t.Helper()
	declaration := AdapterDeclaration{
		ProfileID:  Schema().ID(),
		Mapping:    Schema().Mapping(),
		Boundaries: []string{obs.Boundary},
	}
	report, err := CheckConformance(
		c,
		[]AdapterDeclaration{declaration},
		func() ([]ObservedBoundary, error) { return []ObservedBoundary{obs}, nil },
	)
	require.NoError(t, err)
	require.Equal(t, want, report.Passed(), "%+v", report.Checks)
}

func TestContradictoryInvocationEvidence(t *testing.T) {
	// Arrange.
	tr, p, exporter := newTestTracker(t)
	_, handle, err := tr.StartAgent(
		t.Context(),
		AgentInvocation{Name: "agent", Locality: ExecutionRemote},
		RecordingOptions{},
	)
	require.NoError(t, err)
	require.NoError(t, handle.Finish(InvocationResult{Status: OperationStatusOK}))
	flushTestProvider(t, p)
	// Act.
	obs := projectLifecycleWire(t, DefaultProfile(), exporter.GetSpans())[0]
	obs.Boundary = agentBoundary
	// Assert.
	checkProjectedBoundary(t, tr.Contract(), obs, true)
	for _, bad := range []ObservedEnum{{Name: InvocationKindKey, Value: workflowBoundary}, {Name: ErrorType, Value: "cancelled"}, {Name: observationKindKey, Value: "completed"}} {
		mutated := obs
		if bad.Name == InvocationKindKey {
			mutated.Enums = append([]ObservedEnum(nil), obs.Enums...)
			for i, v := range mutated.Enums {
				if v.Name == bad.Name {
					mutated.Enums[i] = bad
				}
			}
		} else {
			f, _ := declaredField(bad.Name)
			mutated.Fields = append(mutated.Fields, f)
			mutated.Enums = append(mutated.Enums, bad)
		}
		checkProjectedBoundary(t, tr.Contract(), mutated, false)
	}
}

func TestProjectedFailureWithoutStatus(t *testing.T) {
	// Arrange.
	c, err := NewContract()
	require.NoError(t, err)
	obs := ObservedBoundary{
		Boundary:   "model",
		Operation:  "chat",
		Accounting: &AccountingEvidence{},
		Enums:      []ObservedEnum{{Name: ErrorType, Value: "cancelled"}},
	}
	for _, name := range []string{OperationName, ErrorType} {
		f, _ := declaredField(name)
		obs.Fields = append(obs.Fields, f)
	}
	// Act and assert.
	checkProjectedBoundary(t, c, obs, false)
	obs.Accounting.ExpectedSpans, obs.Accounting.ActualSpans = 1, 1
	checkProjectedBoundary(t, c, obs, false)
	obs.Accounting.Expected = []AccountingMeasurement{
		{Instrument: InputTokenUsageMetricName, Count: 1},
		{Instrument: OutputTokenUsageMetricName, Count: 1},
	}
	obs.Accounting.Actual = obs.Accounting.Expected
	checkProjectedBoundary(t, c, obs, true)
	obs.Accounting.ExpectedSpans, obs.Accounting.ActualSpans = 0, 0
	checkProjectedBoundary(t, c, obs, false)
}

func TestProtectedOperationCollision(t *testing.T) {
	for _, name := range []string{"embeddings", "generate_content", "text_completion"} {
		// Arrange.
		p := DefaultProfile()
		dim := 0
		for i, d := range p.Dimensions {
			if d.Key == OperationName {
				dim = i
			}
		}
		p.Dimensions[dim].Values = []string{fingerprintPayloadLabel(name)}
		// Act.
		_, conflict := NewContract(WithProfile(p))
		_, raw := NewContract(WithProfile(p), WithRawPayloads())
		p.Dimensions[dim].Values = append(p.Dimensions[dim].Values, name)
		_, literal := NewContract(WithProfile(p))
		// Assert.
		require.Error(t, conflict)
		require.NoError(t, raw)
		require.NoError(t, literal)
	}
}

func TestIntegralJSONEvidenceRequiresInt64(t *testing.T) {
	// Arrange.
	c, err := NewContract(WithRawPayloads())
	require.NoError(t, err)
	for _, n := range []float64{0, 1, 1 << 63, 1e100} {
		value := attribute.MapValue(
			attribute.KeyValue{Key: "data", Value: attribute.SliceValue(attribute.Float64Value(n))},
		)
		// Act.
		ok := validPayloadEvidence(c, PayloadEvidence{Attribute: ToolCallArguments, Value: value})
		// Assert.
		require.False(t, ok)
	}
}

func TestIncompatibleModelEvidence(t *testing.T) {
	for _, scenario := range []string{"stream", "missing", "duplicate", "derived", "tool", "arguments", "retrieval", "paused"} {
		t.Run(scenario, func(t *testing.T) {
			// Arrange.
			c, err := NewContract()
			require.NoError(t, err)
			obs := ObservedBoundary{
				Boundary:   "model",
				Operation:  "chat",
				Accounting: &AccountingEvidence{ExpectedSpans: 1, ActualSpans: 1},
			}
			keys := []string{OperationName}
			switch scenario {
			case "paused":
				keys = append(keys, ErrorType)
				obs.Enums = []ObservedEnum{{Name: ErrorType, Value: "paused"}}
				obs.Accounting.Expected = []AccountingMeasurement{
					{Instrument: InputTokenUsageMetricName, Count: 1},
					{Instrument: OutputTokenUsageMetricName, Count: 1},
				}
			case "tool":
				keys = append(keys, ToolCallID)
			case "retrieval":
				keys = append(keys, RetrievalSource)
			case "arguments":
				keys = append(keys, ToolCallArguments)
				obs.Payloads = []PayloadEvidence{{Attribute: ToolCallArguments, Value: attribute.MapValue()}}
			default:
				if scenario != "missing" {
					keys = append(keys, RequestStream)
				}
				n := uint64(1)
				if scenario == "duplicate" {
					n++
				}
				obs.Accounting.Expected = []AccountingMeasurement{{Instrument: TTFTMetricName, Count: n, Total: 0.25}}
				if scenario == "derived" {
					obs.Accounting.Expected = append(
						obs.Accounting.Expected,
						AccountingMeasurement{Instrument: DerivedMeanOutputTokenIntervalMetricName, Count: 1, Total: 1},
					)
				}
			}
			obs.Accounting.Actual = obs.Accounting.Expected
			for _, k := range keys {
				f, _ := declaredField(k)
				obs.Fields = append(obs.Fields, f)
			}
			// Act and assert.
			checkProjectedBoundary(t, c, obs, scenario == "stream")
		})
	}
}

func TestAgentIDFollowsExportedLocality(t *testing.T) {
	for _, tt := range []struct {
		locality  ExecutionLocality
		id, wrong string
	}{
		{ExecutionLocal, LocalAgentID, AgentID}, {ExecutionRemote, AgentID, LocalAgentID},
	} {
		t.Run(string(tt.locality), func(t *testing.T) {
			// Arrange.
			tr, p, exporter := newTestTracker(t)
			agent := AgentInvocation{Name: "planner", ID: "agent-id", Locality: tt.locality}
			// Act.
			_, handle, err := tr.StartAgent(t.Context(), agent, RecordingOptions{})
			require.NoError(t, err)
			require.NoError(t, handle.Finish(InvocationResult{Status: OperationStatusOK}))
			flushTestProvider(t, p)
			obs := projectLifecycleWire(t, DefaultProfile(), exporter.GetSpans())[0]
			obs.Boundary = agentBoundary
			// Assert.
			checkProjectedBoundary(t, tr.Contract(), obs, true)
			for i, field := range obs.Fields {
				if field.Name == tt.id {
					obs.Fields[i], _ = declaredField(tt.wrong)
				}
			}
			checkProjectedBoundary(t, tr.Contract(), obs, false)
		})
	}
}

func TestToolCannotDuplicateModelUsage(t *testing.T) {
	// Arrange.
	profile := DefaultProfile()
	contract, err := NewContract(WithProfile(profile))
	require.NoError(t, err)
	items := lifecycleExporterFixture(t, profile, "sync")
	tool := items[1]
	require.Equal(t, payloadToolRole, tool.Boundary)
	checkProjectedBoundary(t, contract, tool, true)
	for _, usage := range []Usage{
		{OutputTokens: items[0].Usage.OutputTokens},
		{InputTokens: Observe(0, UnitTokens, SourceMeasured)},
		{AudioSeconds: Observe(0.5, UnitSeconds, SourceMeasured)},
		{ImageCount: Observe(1, UnitImages, SourceMeasured)},
	} {
		// Act.
		obs := tool
		obs.Usage = usage
		for _, m := range usageDimensions(usage) {
			if !m.present {
				continue
			}
			key := measurementProvenanceKey(m.key)
			for _, name := range []string{m.key, key + ".source", key + ".unit"} {
				f, _ := declaredField(name)
				obs.Fields = append(obs.Fields, f)
			}
			obs.Enums = append(
				obs.Enums,
				ObservedEnum{Name: key + ".source", Value: string(m.source)},
				ObservedEnum{Name: key + ".unit", Value: string(m.unit)},
			)
		}
		// Assert.
		checkProjectedBoundary(t, contract, obs, false)
	}
}
