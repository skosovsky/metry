package genai

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"

	"github.com/skosovsky/metry/internal/genaiwire"
)

// PayloadEvidence identifies the controlled attribute carrying actual exported wire value.
type PayloadEvidence struct {
	Attribute string
	Value     attribute.Value
}

// AccountingMeasurement is an isolated instrument witness. Count is observation
// count, not series count. Counter fixtures must observe writes separately when
// the exporter provides only sums; absence of such evidence cannot prove a zero
// write or exclude duplicate writes. Totals use the instrument's declared unit.
// Integer instruments use IntegerTotal exactly; floating-point instruments use
// Total. The unused channel must be zero.
type AccountingMeasurement struct {
	Instrument   string
	Count        uint64
	Total        float64
	IntegerTotal int64
}

// AccountingEvidence compares host-owned fixture expectations with actual
// exported observations/write witnesses for one isolated telemetry boundary.
// Expectations are scenario facts, not copied from the adapter's recording input.
type AccountingEvidence struct {
	ExpectedSpans int
	ActualSpans   int
	Expected      []AccountingMeasurement
	Actual        []AccountingMeasurement
}

// ObservedEnum carries an actual wire value. Reports never repeat that value.
type ObservedEnum struct {
	Name  string
	Value string
}

// ObservedEvent carries the fixture's observed instrumentation owner and fields.
// Ownership identifies the emitter, not necessarily the parent span's tracer.
type ObservedEvent struct {
	Name     string
	Owner    string
	Fields   []ProfileField
	Enums    []ObservedEnum
	Payloads []PayloadEvidence
}

func validateFieldUnits(units []FieldUnitDeclaration) error {
	seen := make(map[string]bool)
	for _, unit := range units {
		field, found := declaredField(unit.Field)
		if !found || field.Unit == "" || field.Unit != unit.Unit || seen[unit.Field] {
			return invalidObservation("adapter_unit", "incompatible")
		}
		seen[unit.Field] = true
	}
	return nil
}

func declaredField(name string) (ProfileField, bool) {
	for _, field := range Schema().Fields() {
		if field.Name == name {
			return field, true
		}
	}
	return ProfileField{}, false
}

func (r *ConformanceReport) checkEvidence(
	index int, contract Contract, declarations []AdapterDeclaration, observation ObservedBoundary,
) {
	if len(observation.Enums) > maxProfileEntries || len(observation.Events) > maxProfileEntries ||
		len(observation.Fields) > maxProfileEntries || len(observation.Payloads) > maxProfileEntries ||
		len(observation.Series) > maxProfileEntries {
		r.add(index, "", "evidence_size", "bounded", conformanceInvalid, false)
		return
	}
	unitValid := observedOwnerUnits(declarations, observation)
	r.add(index, "", "owner_units", "declared", categorical(unitValid), unitValid)
	boundary, known := findBoundary(observation.Boundary)
	if boundary.Name == profileModelBoundary || logicalModel(observation) {
		observation.Operation = contract.accountingOperation(observation.Operation)
	}
	accounting := known && contract.boundaryEvidence(observation) && validAccounting(boundary, observation)
	r.add(index, "", "accounting", "single_boundary", categorical(accounting), accounting)
	enums := validObservedEnums(contract, observation.Fields, observation.Enums)
	r.add(index, "", "enum_values", "declared_or_policy_encoded", categorical(enums), enums)
	payloads := completePayloadEvidence(contract, observation.Fields, observation.Payloads)
	r.add(index, "", "payload_evidence", "complete_named_channels", categorical(payloads), payloads)
	for _, event := range observation.Events {
		valid := validObservedEvent(contract, event)
		r.add(index, "", "event_schema", "declared_owner_and_fields", categorical(valid), valid)
	}
	for _, payload := range observation.Payloads {
		valid := validPayloadEvidence(contract, payload)
		r.add(index, "", "payload_schema", "declared_channel_and_enums", categorical(valid), valid)
	}
}

func completePayloadEvidence(contract Contract, fields []ProfileField, payloads []PayloadEvidence) bool {
	seen := make(map[string]bool, len(payloads))
	for _, payload := range payloads {
		if seen[payload.Attribute] {
			return false
		}
		present := false
		for _, field := range fields {
			if field.Name == payload.Attribute {
				present = true
				break
			}
		}
		if !present {
			return false
		}
		seen[payload.Attribute] = true
	}
	for _, field := range fields {
		if !validTruncationField(field, seen) {
			return false
		}
		if _, controlled := contract.payloadChannel(field.Name); controlled && !seen[field.Name] {
			return false
		}
	}
	return true
}

func validPayloadEvidence(contract Contract, payload PayloadEvidence) bool {
	profile, raw := contract.Profile(), contract.RawEnabled()
	channel, found := contract.payloadChannel(payload.Attribute)
	if !found {
		return false
	}
	value := payload.Value
	if channel.Encoding == EncodingString {
		return value.Type() == attribute.STRING && len(value.AsString()) <= channel.OutputByteLimit &&
			utf8.ValidString(value.AsString())
	}
	data, ok := genaiwire.Compact(value, channel.OutputByteLimit, channel.InputDepthLimit, channel.InputEntryLimit)
	if !ok || (payload.Attribute != RetrievalDocuments && !canonicalNumbers(value)) {
		return false
	}
	if channel.Encoding == EncodingMap {
		return value.Type() == attribute.MAP
	}
	if value.Type() != attribute.SLICE {
		return false
	}
	switch payload.Attribute {
	case InputMessages, OutputMessages:
		return validMessageEvidence(data, profile, raw)
	case RetrievalDocuments:
		return validRetrievalDocumentsEvidence(value)
	case SystemInstructions:
		if !validContentWire(data, false) {
			return false
		}
		var parts []ContentPart
		return decodePayloadShape(data, &parts) && validPartEnums(profile, raw, parts)
	default:
		return false
	}
}

func decodePayloadShape(data []byte, result any) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(result) != nil {
		return false
	}
	var extra any
	return decoder.Decode(&extra) == io.EOF
}

func optionalPayloadEnum(profile Profile, raw bool, name, value string) bool {
	return value == "" || enumValueAllowed(profile, raw, ObservedEnum{Name: name, Value: value})
}

func validPartEnums(profile Profile, raw bool, parts []ContentPart) bool {
	for _, part := range parts {
		if !optionalPayloadEnum(profile, raw, "content.type", part.Type) {
			return false
		}
	}
	return true
}

func observedOwnerUnits(declarations []AdapterDeclaration, observation ObservedBoundary) bool {
	for _, declaration := range declarations {
		if !slices.Contains(declaration.Boundaries, observation.Boundary) {
			continue
		}
		if len(declaration.Units) == 0 {
			return true
		}
		for _, field := range observation.Fields {
			if field.Unit != "" &&
				!slices.Contains(declaration.Units, FieldUnitDeclaration{Field: field.Name, Unit: field.Unit}) {
				return false
			}
		}
		return true
	}
	return false
}

// Fields, typed usage and exported provenance must describe the same
// measurement. A histogram-only placeholder supplies none of these fields.
func usageFieldsMatch(obs ObservedBoundary) bool {
	usage := obs.Usage
	fields := make(map[string]bool, len(obs.Fields))
	for _, field := range obs.Fields {
		fields[field.Name] = true
	}
	for _, item := range usageDimensions(usage) {
		base := measurementProvenanceKey(item.key)
		if fields[item.key] != item.present || fields[base+".unit"] != item.present ||
			fields[base+".source"] != item.present {
			return false
		}
		if item.present && (!slices.Contains(obs.Enums, ObservedEnum{Name: base + ".unit", Value: string(item.unit)}) ||
			!slices.Contains(obs.Enums, ObservedEnum{Name: base + ".source", Value: string(item.source)})) {
			return false
		}
	}
	return true
}

func validAccounting(boundary Boundary, observation ObservedBoundary) bool {
	evidence := observation.Accounting
	if evidence == nil || evidence.ExpectedSpans <= 0 || evidence.ExpectedSpans > maxProfileEntries ||
		evidence.ActualSpans != evidence.ExpectedSpans || len(evidence.Expected) > maxProfileEntries ||
		len(evidence.Actual) > maxProfileEntries {
		return false
	}
	expected, expectedOK := accountingMap(evidence.Expected)
	actual, actualOK := accountingMap(evidence.Actual)
	if !expectedOK || !actualOK || len(expected) != len(actual) {
		return false
	}
	for instrument, wanted := range expected {
		got, found := actual[instrument]
		if !found || got.Count != wanted.Count || got.Total != wanted.Total || got.IntegerTotal != wanted.IntegerTotal {
			return false
		}
		if !allowedMeasurement(boundary, observation, instrument) &&
			(got.Count != 0 || got.Total != 0 || got.IntegerTotal != 0) {
			return false
		}
	}
	if !usageFieldsMatch(observation) || !validSeriesOwnership(observation, actual) ||
		!validSignalFields(boundary, observation) {
		return false
	}
	if logicalModel(observation) {
		return true
	}
	if boundary.Name != profileModelBoundary {
		var empty Usage
		return observation.Usage == empty
	}
	return usageAccountingMatches(observation, expected)
}

func logicalModel(obs ObservedBoundary) bool {
	return (obs.Boundary == profileModelBoundary || obs.Boundary == string(IdentityLogical)) &&
		slices.Contains(obs.Enums, ObservedEnum{Name: causalKindKey, Value: string(IdentityLogical)})
}

func consistentSignal(boundary Boundary, obs ObservedBoundary) bool {
	if boundary.Name == workflowBoundary || boundary.Name == agentBoundary {
		if !slices.Contains(obs.Enums, ObservedEnum{Name: InvocationKindKey, Value: boundary.Name}) ||
			!slices.ContainsFunc(obs.Enums, func(e ObservedEnum) bool { return e.Name == ExecutionLocalityKey }) {
			return false
		}
	}

	for _, v := range obs.Enums {
		switch v.Name {
		case InvocationKindKey:
			if v.Value != boundary.Name {
				return false
			}
		case observationKindKey:
			if boundary.Name != profileModelBoundary {
				return false
			}
		case OperationStatus:
			if v.Value != OperationStatusError &&
				slices.ContainsFunc(obs.Fields, func(f ProfileField) bool { return f.Name == ErrorType }) {
				return false
			}
		}
	}
	return true
}

func validSignalFields(boundary Boundary, obs ObservedBoundary) bool {
	has := func(name string) bool {
		return slices.ContainsFunc(obs.Fields, func(f ProfileField) bool { return f.Name == name })
	}
	enum := func(name, value string) bool {
		return slices.Contains(obs.Enums, ObservedEnum{Name: name, Value: value})
	}

	if boundary.Name == payloadToolRole && !has(ToolName) {
		return false
	}
	if (boundary.Name == workflowBoundary || boundary.Name == agentBoundary) && !has(AgentName) {
		return false
	}
	if has(ServerAddress) && !has(ServerPort) {
		return false
	}
	if enum(ExecutionLocalityKey, string(ExecutionRemote)) {
		if boundary.Name == workflowBoundary {
			return false
		}
		if (boundary.Name == profileModelBoundary || boundary.Name == agentBoundary) && !has(ProviderName) {
			return false
		}
	}
	if enum(OperationStatus, OperationStatusError) && (!has(ErrorType) || has(ToolCallResult)) {
		return false
	}
	return consistentSignal(boundary, obs) &&
		(!has(ToolCallResult) || (boundary.Name == payloadToolRole && enum(OperationStatus, OperationStatusOK)))
}

func validSeriesOwnership(obs ObservedBoundary, actual map[string]AccountingMeasurement) bool {
	if obs.Accounting.ActualSpans < 0 {
		return false
	}
	spans := uint64(obs.Accounting.ActualSpans)
	for name, point := range actual {
		if name != TokenComponentUsageMetricName && point.Count > spans {
			return false
		}
	}
	if !streamWrites(obs, actual) {
		return false
	}
	client := actual[InferenceDurationMetricName].Count > 0 || actual[EmbeddingsDurationMetricName].Count > 0
	observed := actual[ObservedOperationDurationMetricName].Count > 0
	seen := make(map[string]bool)
	for _, series := range obs.Series {
		name := series.Instrument
		if seen[name] {
			return false
		}
		seen[name] = true
		if series.Count < 0 || uint64(series.Count) > actual[name].Count ||
			(series.Count == 0 && actual[name].Count > 0) {
			return false
		}
	}
	return !client || !observed
}

// An invocation owns only its interval. Billing belongs to child model calls.
func allowedMeasurement(boundary Boundary, observation ObservedBoundary, instrument string) bool {
	switch boundary.Name {
	case agentBoundary, workflowBoundary:
		name := InvokeAgentDurationMetricName
		if slices.Contains(
			observation.Enums,
			ObservedEnum{Name: ExecutionLocalityKey, Value: string(ExecutionRemote)},
		) {
			if boundary.Name == workflowBoundary {
				return false
			}
			name = ClientInvokeAgentDurationMetricName
		} else if !slices.Contains(observation.Enums, ObservedEnum{Name: ExecutionLocalityKey, Value: string(ExecutionLocal)}) {
			return false
		}
		return instrument == name
	case payloadToolRole:
		return instrument == ToolDurationMetricName
	case profileModelBoundary:
		return modelMeasurement(observation, instrument)
	}
	return boundary.Accounting
}

func modelMeasurement(obs ObservedBoundary, instrument string) bool {
	if logicalModel(obs) {
		return false
	}
	completed := slices.Contains(obs.Enums, ObservedEnum{Name: observationKindKey, Value: completedObservation})
	local := slices.Contains(obs.Enums, ObservedEnum{Name: ExecutionLocalityKey, Value: string(ExecutionLocal)})
	remote := slices.Contains(obs.Enums, ObservedEnum{Name: ExecutionLocalityKey, Value: string(ExecutionRemote)})
	switch instrument {
	case InferenceDurationMetricName:
		return !completed && remote && inferenceOperation(obs.Operation)
	case EmbeddingsDurationMetricName:
		return !completed && remote && obs.Operation == profileEmbeddingsOperation
	case ObservedOperationDurationMetricName:
		return !remote && (completed || local) ||
			remote && !completed && !inferenceOperation(obs.Operation) && obs.Operation != profileEmbeddingsOperation
	case InputTokenUsageMetricName, OutputTokenUsageMetricName:
		return inferenceOperation(obs.Operation)
	case EmbeddingsInputTokenUsageMetricName:
		return obs.Operation == profileEmbeddingsOperation
	case InvokeAgentDurationMetricName, ClientInvokeAgentDurationMetricName, ToolDurationMetricName:
		return false
	}
	return true
}

func accountingMap(items []AccountingMeasurement) (map[string]AccountingMeasurement, bool) {
	result := make(map[string]AccountingMeasurement, len(items))
	for _, item := range items {
		if safeInstrument(item.Instrument) == "" || math.IsNaN(item.Total) || math.IsInf(item.Total, 0) ||
			item.Total < 0 || item.IntegerTotal < 0 ||
			(item.Count == 0 && (item.Total != 0 || item.IntegerTotal != 0)) {
			return nil, false
		}
		integerInstrument := slices.Contains(
			[]string{
				OutputTokenUsageMetricName, EmbeddingsInputTokenUsageMetricName,
				InputTokenUsageMetricName,
				TokenComponentUsageMetricName,
				VideoFramesMetricName,
			},
			item.Instrument,
		)
		if (integerInstrument && item.Total != 0) || (!integerInstrument && item.IntegerTotal != 0) {
			return nil, false
		}
		if _, duplicate := result[item.Instrument]; duplicate {
			return nil, false
		}
		result[item.Instrument] = item
	}
	return result, true
}

func usageAccountingMatches(observation ObservedBoundary, expected map[string]AccountingMeasurement) bool {
	usage := observation.Usage
	failed := slices.ContainsFunc(
		observation.Enums,
		func(e ObservedEnum) bool {
			return e.Name == ErrorType || (e.Name == OperationStatus && e.Value == OperationStatusError)
		},
	)
	inference := inferenceOperation(observation.Operation)
	embeddings := observation.Operation == profileEmbeddingsOperation
	required := make(map[string]AccountingMeasurement)
	for _, item := range []struct {
		instrument string
		present    bool
		value      float64
		integer    int64
	}{
		{InputTokenUsageMetricName, inference && (usage.InputTokens.Present || failed), 0, int64(usage.InputTokens.Value)},
		{OutputTokenUsageMetricName, inference && (usage.OutputTokens.Present || failed), 0, int64(usage.OutputTokens.Value)},
		{EmbeddingsInputTokenUsageMetricName, embeddings && (usage.InputTokens.Present || failed), 0, int64(usage.InputTokens.Value)},
		{TokenComponentUsageMetricName, usage.CacheReadInputTokens.Present, 0, int64(usage.CacheReadInputTokens.Value)},
		{TokenComponentUsageMetricName, usage.CacheWriteInputTokens.Present, 0, int64(usage.CacheWriteInputTokens.Value)},
		{TokenComponentUsageMetricName, usage.ReasoningOutputTokens.Present, 0, int64(usage.ReasoningOutputTokens.Value)},
		{CostMetricName, usage.Cost.Present, usage.Cost.Value, 0},
		{VideoSecondsMetricName, usage.VideoSeconds.Present, usage.VideoSeconds.Value, 0},
		{VideoFramesMetricName, usage.VideoFrames.Present, 0, int64(usage.VideoFrames.Value)},
	} {
		if item.present {
			value := required[item.instrument]
			value.Instrument = item.instrument
			value.Count++
			if item.integer > math.MaxInt64-value.IntegerTotal {
				return false
			}
			value.IntegerTotal += item.integer
			value.Total += item.value
			required[item.instrument] = value
		}
	}
	for _, instrument := range []string{OutputTokenUsageMetricName, InputTokenUsageMetricName, EmbeddingsInputTokenUsageMetricName, TokenComponentUsageMetricName, CostMetricName,
		VideoSecondsMetricName, VideoFramesMetricName} {
		wanted := required[instrument]
		got := expected[instrument]
		if wanted.Count != got.Count || wanted.Total != got.Total || wanted.IntegerTotal != got.IntegerTotal {
			return false
		}
	}
	return true
}

func validObservedEnums(contract Contract, fields []ProfileField, values []ObservedEnum) bool {
	seen := make(map[string]bool)
	for _, value := range values {
		if seen[value.Name] ||
			!slices.ContainsFunc(fields, func(f ProfileField) bool { return f.Name == value.Name }) ||
			!contract.allowedEnum(value) {
			return false
		}
		seen[value.Name] = true
	}
	for _, field := range fields {
		for _, enum := range Schema().Enumerations() {
			if enum.Name == field.Name && !seen[field.Name] {
				return false
			}
		}
	}
	return true
}

func enumValueAllowed(profile Profile, raw bool, value ObservedEnum) bool {
	if len(value.Value) > maxPayloadInputBytes {
		return false
	}
	for _, enum := range Schema().Enumerations() {
		if enum.Name != value.Name {
			continue
		}
		if slices.Contains(enum.Values, value.Value) {
			return true
		}
		if !enum.PolicyEncodedUnknown {
			return false
		}
		if raw {
			return true
		}
		switch profile.PayloadPolicyID {
		case profileRedactPolicy:
			return value.Value == redactedPayloadText
		case profileHashPolicy:
			return validFingerprint(value.Value)
		default:
			return false
		}
	}
	return false
}

func validFingerprint(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 {
		return false
	}
	for _, char := range value[len("sha256:"):] {
		if !strings.ContainsRune("0123456789abcdef", char) {
			return false
		}
	}
	return true
}

func validObservedEvent(contract Contract, observed ObservedEvent) bool {
	if len(observed.Fields) > maxProfileEntries || len(observed.Enums) > maxProfileEntries ||
		len(observed.Payloads) > maxProfileEntries {
		return false
	}
	for _, event := range Schema().Events() {
		if event.Name != observed.Name {
			continue
		}
		if event.Owner != observed.Owner {
			return false
		}
		seen := make(map[string]bool)
		for _, field := range observed.Fields {
			declared, found := declaredField(field.Name)
			if !found || field != declared || !slices.Contains(event.Fields, field.Name) || seen[field.Name] {
				return false
			}
			seen[field.Name] = true
		}
		if !requiredEventFields(event.Name, seen) ||
			!completePayloadEvidence(contract, observed.Fields, observed.Payloads) {
			return false
		}
		if slices.ContainsFunc(
			observed.Payloads,
			func(p PayloadEvidence) bool { return !validPayloadEvidence(contract, p) },
		) {
			return false
		}
		return validObservedEnums(contract, observed.Fields, observed.Enums)
	}
	return false
}

// Reference values are opaque; validation never interprets or emits their contents.
func validRetrievalDocumentsEvidence(value attribute.Value) bool {
	for _, doc := range value.AsSlice() {
		if doc.Type() != attribute.MAP {
			return false
		}
		for _, kv := range doc.AsMap() {
			switch kv.Key {
			case "id", "metry.document.version", "metry.document.digest":
				if kv.Value.Type() != attribute.STRING {
					return false
				}
			case "score":
				if kv.Value.Type() != attribute.FLOAT64 {
					return false
				}
			default:
				return false
			}
		}
	}
	return true
}

func validContentWire(data []byte, messages bool) bool {
	var parts []json.RawMessage
	if messages {
		var items []map[string]json.RawMessage
		if json.Unmarshal(data, &items) != nil {
			return false
		}
		for _, item := range items {
			if len(item) != 2 || item["role"] == nil || item["parts"] == nil || item["parts"][0] != '[' ||
				!validContentWire(item["parts"], false) {
				return false
			}
		}
		return true
	}
	if json.Unmarshal(data, &parts) != nil {
		return false
	}
	for _, raw := range parts {
		if !validContentPartWire(raw) {
			return false
		}
	}
	return true
}

func validContentPartWire(raw json.RawMessage) bool {
	var item map[string]json.RawMessage
	if json.Unmarshal(raw, &item) != nil || item == nil {
		return false
	}
	for key := range item {
		switch key {
		case "type", "content", "id", "name", "arguments", "response":
		default:
			return false
		}
	}
	var kind string
	if value, exists := item["type"]; !exists || json.Unmarshal(value, &kind) != nil {
		return false
	}
	key := ""
	switch kind {
	case payloadTextType, reasoningLabel, "transcription":
		key = "content"
	case payloadToolCallType:
		key = "name"
	case payloadToolCallResponseType:
		_, exists := item["response"]
		return exists
	}
	if key == "" {
		return true
	}
	var value string
	field, exists := item[key]
	return exists && json.Unmarshal(field, &value) == nil
}

func validMessageEvidence(data []byte, profile Profile, raw bool) bool {
	if !validContentWire(data, true) {
		return false
	}
	var messages []Message
	if !decodePayloadShape(data, &messages) {
		return false
	}
	for _, message := range messages {
		if !supportedMessageParts(message.Parts) || !optionalPayloadEnum(profile, raw, "message.role", message.Role) ||
			!validPartEnums(profile, raw, message.Parts) {
			return false
		}
	}
	return true
}

func validTruncationField(field ProfileField, channels map[string]bool) bool {
	for _, channel := range []string{SystemInstructions, InputMessages, OutputMessages, RetrievalDocuments} {
		marker := payloadTruncationKey(channel)
		if channel == RetrievalDocuments {
			marker = RetrievalDocumentsTruncated
		}
		if field.Name == marker {
			return channels[channel] && field.Encoding == EncodingBoolean
		}
	}
	return true
}

func requiredEventFields(name string, seen map[string]bool) bool {
	switch name {
	case "gen_ai.evaluation.result":
		return seen[EvaluationMetricName]
	case "exception":
		return seen["exception.type"] || seen["exception.message"]
	case "metry.observation.rejected":
		return seen["metry.diagnostic.field"] && seen["metry.diagnostic.rule"]
	}
	return false
}

func (c Contract) allowedEnum(value ObservedEnum) bool {
	if value.Name == ErrorType && slices.Contains(c.toolErrors, value.Value) {
		return true
	}
	return enumValueAllowed(c.profile, c.raw, value)
}

// Called only after Compact bounds the tree. Integral JSON numbers always
// travel as int64, including exponent forms. Scores have their own schema.
func canonicalNumbers(value attribute.Value) bool {
	if value.Type() == attribute.FLOAT64 {
		return math.Trunc(value.AsFloat64()) != value.AsFloat64()
	}
	if value.Type() == attribute.SLICE {
		for _, item := range value.AsSlice() {
			if !canonicalNumbers(item) {
				return false
			}
		}
	}
	if value.Type() == attribute.MAP {
		for _, field := range value.AsMap() {
			if !canonicalNumbers(field.Value) {
				return false
			}
		}
	}
	return true
}

func (c Contract) boundaryEvidence(obs ObservedBoundary) bool {
	for _, f := range obs.Fields {
		if !ownsField(obs, f.Name) {
			return false
		}
	}
	for _, v := range obs.Enums {
		if v.Name != ErrorType {
			continue
		}
		switch obs.Boundary {
		case profileModelBoundary, string(IdentityLogical):
			return validModelErrorType(v.Value)
		case payloadToolRole, profileRetrievalOperation, agentBoundary, workflowBoundary:
			return slices.Contains(c.toolErrors, v.Value)
		}
	}
	return true
}

func ownsField(obs ObservedBoundary, key string) bool {
	model := obs.Boundary == profileModelBoundary || logicalModel(obs)
	switch key {
	case usageSourceKey, TokenType, DerivedCalculationKey, overflowKey:
		return false
	case CostCurrency:
		return model && obs.Usage.Cost.Present
	case "metry.usage.mapping", "metry.usage.price_reference":
		return model && hasUsageData(obs.Usage)
	case ExecutionLocalityKey:
		return (model && !slices.Contains(obs.Enums, ObservedEnum{Name: observationKindKey, Value: completedObservation})) ||
			obs.Boundary == agentBoundary ||
			obs.Boundary == workflowBoundary
	case ProviderName:
		return model || obs.Boundary == agentBoundary || obs.Boundary == profileRetrievalOperation ||
			obs.Boundary == payloadToolRole
	case RequestStream:
		return model && inferenceOperation(obs.Operation)
	case InputMessages,
		OutputMessages,
		SystemInstructions,
		RequestModel,
		ResponseModel,
		ServerAddress,
		ServerPort:
		return model
	case OperationPurpose:
		return model || obs.Boundary == profileEvaluationOperation
	case ToolName, ToolError, ToolCallID, ToolCallArguments, ToolCallResult:
		return obs.Boundary == payloadToolRole
	case RetrievalSource,
		RetrievalQuery,
		RetrievalTopK,
		RetrievalName,
		RetrievalReturnedDocuments,
		RetrievalDocuments,
		RetrievalDocumentsTruncated:
		return obs.Boundary == profileRetrievalOperation
	case EvaluationScore, EvaluationExplanation, EvaluationMetricName, EvaluationLabel:
		return obs.Boundary == profileEvaluationOperation
	}
	return ownsInvocationField(obs, key) && ownsExtension(obs.Boundary, key)
}

func streamWrites(obs ObservedBoundary, actual map[string]AccountingMeasurement) bool {
	first := actual[TTFTMetricName]
	rate := actual[DerivedOutputTokensPerSecondMetricName]
	mean := actual[DerivedMeanOutputTokenIntervalMetricName]
	if first.Count == 0 {
		return rate.Count == 0 && mean.Count == 0
	}
	if inferenceOperation(obs.Operation) &&
		!slices.ContainsFunc(obs.Fields, func(f ProfileField) bool { return f.Name == RequestStream }) {
		return false
	}
	if rate.Count == 0 {
		return mean.Count == 0
	}
	output := obs.Usage.OutputTokens
	if !output.Present || rate.Count > first.Count || mean.Count > rate.Count {
		return false
	}
	if output.Value == 0 {
		return rate.Total == 0 && mean.Count == 0
	}
	if output.Value == 1 {
		return rate.Total > 0 && mean.Count == 0
	}
	return rate.Total > 0 && mean.Count == rate.Count && mean.Total > 0
}

func ownsExtension(boundary, key string) bool {
	switch {
	case strings.HasPrefix(key, "metry.evaluation."):
		return boundary == profileEvaluationOperation
	case strings.HasPrefix(key, "exception."), strings.HasPrefix(key, "metry.diagnostic."):
		return false
	case strings.HasPrefix(key, "metry.causal."):
		return boundary == profileModelBoundary || boundary == string(IdentityLogical) || boundary == agentBoundary ||
			boundary == workflowBoundary
	}
	return true
}

func ownsInvocationField(obs ObservedBoundary, key string) bool {
	switch key {
	case AgentName, InvocationKindKey, ConversationID:
		return obs.Boundary == agentBoundary || obs.Boundary == workflowBoundary
	case AgentID:
		return obs.Boundary == agentBoundary &&
			slices.Contains(obs.Enums, ObservedEnum{Name: ExecutionLocalityKey, Value: string(ExecutionRemote)})
	case LocalAgentID:
		return obs.Boundary == agentBoundary &&
			slices.Contains(obs.Enums, ObservedEnum{Name: ExecutionLocalityKey, Value: string(ExecutionLocal)})
	case AgentVersion:
		return obs.Boundary == agentBoundary
	case WorkflowID, WorkflowVersion:
		return obs.Boundary == workflowBoundary
	}
	return true
}
