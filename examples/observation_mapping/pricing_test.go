package main

import (
	"context"
	"fmt"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/codes"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
	"github.com/skosovsky/metry/metrytest"
	"github.com/skosovsky/metry/testutil"
)

const priceKey = "metry.usage.price_reference"

func textFacts() priceFacts {
	return priceFacts{
		usage: genai.Usage{
			InputTokens:           genai.Observe(100, genai.UnitTokens, genai.SourceProvider),
			CacheReadInputTokens:  genai.Observe(30, genai.UnitTokens, genai.SourceProvider),
			OutputTokens:          genai.Observe(20, genai.UnitTokens, genai.SourceProvider),
			ReasoningOutputTokens: genai.Observe(8, genai.UnitTokens, genai.SourceProvider),
		},
		partition: true, rule: textRule, currency: "USD", reference: "private-rate-v1",
	}
}

func hostMetrics(t *testing.T, f fixture) metricdata.ResourceMetrics {
	t.Helper()
	var data metricdata.ResourceMetrics
	require.NoError(t, f.reader.Collect(t.Context(), &data))
	return data
}

func TestAttemptPrices(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	counter, err := metry.NewMetricsRegistry(f.provider).NewCounter(priceCount)
	require.NoError(t, err)
	require.True(t, counter.OK())
	zero, estimated, missing := textFacts(), textFacts(), textFacts()
	zero.usage.Cost = genai.Observe(0.0, genai.UnitCurrency, genai.SourceProvider)
	zero.usage.Currency = "EUR"
	missing.rule = ""
	// Act.
	for id, facts := range map[string]priceFacts{"zero": zero, "rated": estimated, "missing": missing} {
		_, h, startErr := beginAttempt(t.Context(), f.tracker.Recorder(), "first", id)
		require.NoError(t, startErr)
		require.NoError(
			t,
			finishPriced(t.Context(), h, counter, facts, genai.OperationResult{Status: genai.OperationStatusOK}),
		)
	}
	data := hostMetrics(t, f)
	// Assert.
	spans := f.spans.GetSpans()
	require.Len(t, spans, 3)
	counts := metrytest.FindInt64Sum(t, data, metrytest.MetricSelector{Name: priceCount})
	totals := map[string]int64{}
	for _, p := range counts.DataPoints {
		totals[testutil.SpanStringAttr(t, p.Attributes, "category")] += p.Value
	}
	require.Equal(t, map[string]int64{"reported": 1, "estimated": 1, "unknown": 1}, totals)
	require.EqualValues(t, 2, totals["estimated"]+totals["reported"])
	costs := metrytest.FindFloat64Sum(t, data, metrytest.MetricSelector{Name: genai.CostMetricName})
	require.Len(t, costs.DataPoints, 2)
	require.LessOrEqual(t, len(costs.DataPoints), f.tracker.Profile().SeriesBudget)
	amounts := map[string]float64{}
	for _, p := range costs.DataPoints {
		key := testutil.SpanStringAttr(
			t,
			p.Attributes,
			genai.CostCurrency,
		) + "/" + testutil.SpanStringAttr(
			t,
			p.Attributes,
			"metry.usage.source",
		)
		amounts[key] = p.Value
	}
	require.Contains(t, amounts, "EUR/provider_reported")
	require.Zero(t, amounts["EUR/provider_reported"])
	require.InDelta(t, 70*0.002+30*0.001+20*0.003, amounts["USD/estimated"], 1e-12)
	refs, absent := 0, 0
	for _, s := range spans {
		if !testutil.SpanStubHasAttr(s, genai.UsageCost) {
			absent++
		}
		if testutil.SpanStubHasAttr(s, priceKey) {
			refs++
			require.Contains(t, testutil.SpanStubStringAttr(t, s, priceKey), "sha256:")
		}
	}
	require.Equal(t, 1, refs)
	require.Equal(t, 1, absent)
	require.NotContains(t, fmt.Sprint(data), priceKey)
	require.NotContains(t, fmt.Sprint(data), estimated.reference)
}

func TestIncompleteRates(t *testing.T) {
	for _, change := range []func(*priceFacts){
		func(p *priceFacts) { p.partition = false },
		func(p *priceFacts) {
			p.usage.CacheWriteInputTokens = genai.Observe(20, genai.UnitTokens, genai.SourceProvider)
		},
		func(p *priceFacts) { p.currency = "" },
		func(p *priceFacts) { p.currency = "ZZZ" },
		func(p *priceFacts) { p.reference = "" },
		func(p *priceFacts) { p.usage.OutputTokens = genai.Measurement[int]{} },
		func(p *priceFacts) { p.usage.CacheReadInputTokens = genai.Measurement[int]{} },
		func(p *priceFacts) { p.rule = characterRule },
	} {
		// Arrange.
		facts := textFacts()
		change(&facts)
		// Act.
		u, category, err := price(facts)
		// Assert.
		require.NoError(t, err)
		require.Equal(t, "unknown", category)
		require.Zero(t, u.Cost)
		require.Empty(t, u.PriceReference)
	}
}

func TestInvalidUsageBeforePricing(t *testing.T) {
	for _, amount := range []float64{-1, math.NaN(), math.Inf(1), 1} {
		// Arrange.
		facts := textFacts()
		facts.usage.Cost = genai.Observe(amount, genai.UnitCurrency, genai.SourceProvider)
		if amount != 1 {
			facts.usage.Currency = "USD"
		}
		// Act.
		_, _, err := price(facts)
		// Assert.
		require.ErrorIs(t, err, genai.ErrInvalidObservation)
		require.ErrorIs(t, facts.usage.Validate(), genai.ErrInvalidObservation)
	}
}

func TestCharacterAndTokenRates(t *testing.T) {
	// Arrange.
	facts := textFacts()
	n := 250
	chars := priceFacts{
		usage:      genai.Usage{InputTokens: facts.usage.InputTokens},
		rule:       characterRule,
		currency:   "USD",
		characters: &n,
		reference:  "per-character-v1",
	}
	// Act.
	u, category, err := price(chars)
	// Assert.
	require.NoError(t, err)
	require.Equal(t, "estimated", category)
	require.Equal(t, genai.SourceEstimated, u.Cost.Source)
	require.Equal(t, chars.reference, u.PriceReference)
	require.Equal(t, "USD", u.Currency)
	require.InDelta(t, 0.025, u.Cost.Value, 1e-12)
	require.NoError(t, u.Validate())
}

func TestCancellationAndLogicalCost(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ctx, parent, err := startSummary(t, f)
	require.NoError(t, err)
	count, err := metry.NewMetricsRegistry(f.provider).NewCounter(priceCount)
	require.NoError(t, err)
	// Act.
	for i, id := range []string{"a", "b", "c", "d"} {
		_, h, startErr := beginAttempt(ctx, f.tracker.Recorder(), "provider", id)
		require.NoError(t, startErr)
		result := genai.OperationResult{Status: genai.OperationStatusOK}
		if i%2 == 0 {
			result.Status = genai.OperationStatusError
			result.ErrorType = "cancelled"
		}
		require.NoError(t, finishPriced(ctx, h, count, reportedPrice(0.1, "USD"), result))
		require.ErrorIs(t, finishPriced(ctx, h, count, reportedPrice(0.1, "USD"), result), genai.ErrFinalized)
	}
	require.NoError(t, parent.Finish(genai.OperationResult{Usage: reportedPrice(0.4, "USD").usage}))
	// Assert.
	data := hostMetrics(t, f)
	require.InDelta(
		t,
		0.4,
		metrytest.Float64SumValue(t, data, metrytest.MetricSelector{Name: genai.CostMetricName}),
		1e-12,
	)
	require.EqualValues(t, 4, metrytest.Int64SumValue(t, data, metrytest.MetricSelector{Name: priceCount}))
	require.Len(t, f.spans.GetSpans(), 5)
}

func reportedPrice(v float64, currency string) priceFacts {
	return priceFacts{
		usage: genai.Usage{Cost: genai.Observe(v, genai.UnitCurrency, genai.SourceProvider), Currency: currency},
	}
}

func startSummary(t *testing.T, f fixture) (context.Context, *genai.OperationHandle, error) {
	t.Helper()
	return f.tracker.Recorder().
		StartOperation(t.Context(), genai.Operation{Name: "chat", Locality: genai.ExecutionRemote}, genai.RecordingOptions{
			Identity: genai.CausalIdentity{RunID: "run", OperationID: "generation", Kind: genai.IdentityLogical},
		})
}

func TestRetryWait(t *testing.T) {
	for _, overlap := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			ctx, parent, err := startSummary(t, f)
			require.NoError(t, err)
			reg := metry.NewMetricsRegistry(f.provider)
			hist, err := reg.NewHistogram(waitMetric, nil)
			require.NoError(t, err)
			count, err := reg.NewCounter(priceCount)
			require.NoError(t, err)
			r := f.tracker.Recorder()
			// Act. Only synctest virtual time advances.
			_, first, err := beginAttempt(ctx, r, "provider-a", "one")
			require.NoError(t, err)
			time.Sleep(10 * time.Millisecond)
			var second *genai.OperationHandle
			if overlap {
				_, second, err = beginAttempt(ctx, r, "provider-b", "two")
				require.NoError(t, err)
				time.Sleep(5 * time.Millisecond)
			}
			require.NoError(
				t,
				finishPriced(
					ctx,
					first,
					count,
					reportedPrice(0.1, "USD"),
					genai.OperationResult{Status: genai.OperationStatusError, ErrorType: "rate_limit"},
				),
			)
			var wait *time.Duration
			if !overlap {
				pause := 250 * time.Millisecond
				wait = &pause
				time.Sleep(pause)
				_, second, err = beginAttempt(ctx, r, "provider-b", "two")
				require.NoError(t, err)
			}
			require.NoError(t, recordBackoff(ctx, hist, wait))
			time.Sleep(30 * time.Millisecond)
			require.NoError(
				t,
				finishPriced(
					ctx,
					second,
					count,
					reportedPrice(0.2, "USD"),
					genai.OperationResult{Status: genai.OperationStatusOK},
				),
			)
			require.NoError(t, parent.Finish(genai.OperationResult{Usage: reportedPrice(0.3, "USD").usage}))
			// Assert.
			assertRetry(t, f, overlap)
		})
	}
}

func assertRetry(t *testing.T, f fixture, overlap bool) {
	t.Helper()
	data := hostMetrics(t, f)
	spans := f.spans.GetSpans()
	require.Len(t, spans, 3)
	a, b := spans[0], spans[1]
	for _, key := range []string{"metry.causal.run_id", "metry.causal.operation_id"} {
		require.Equal(t, testutil.SpanStubStringAttr(t, a, key), testutil.SpanStubStringAttr(t, b, key))
	}
	for _, key := range []string{"metry.causal.attempt_id", genai.ProviderName} {
		require.NotEqual(t, testutil.SpanStubStringAttr(t, a, key), testutil.SpanStubStringAttr(t, b, key))
	}
	const kind = "metry.causal.kind"
	require.Equal(t, string(genai.IdentityAttempt), testutil.SpanStubStringAttr(t, a, kind))
	require.Equal(t, string(genai.IdentityAttempt), testutil.SpanStubStringAttr(t, b, kind))
	require.Equal(t, string(genai.IdentityLogical), testutil.SpanStubStringAttr(t, spans[2], kind))
	require.Equal(t, codes.Error, a.Status.Code)
	require.Equal(t, "rate_limit", testutil.SpanStubStringAttr(t, a, genai.ErrorType))
	require.Equal(t, codes.Ok, b.Status.Code)
	require.InDelta(
		t,
		0.3,
		metrytest.Float64SumValue(t, data, metrytest.MetricSelector{Name: genai.CostMetricName}),
		1e-12,
	)
	require.EqualValues(t, 2, metrytest.Int64SumValue(t, data, metrytest.MetricSelector{Name: priceCount}))
	wait := metrytest.MetricSelector{Name: waitMetric}
	if overlap {
		require.True(t, b.StartTime.Before(a.EndTime))
		metrytest.AssertMetricAbsent(t, data, wait)
		return
	}
	h := metrytest.FindFloat64Histogram(t, data, wait)
	require.Len(t, h.DataPoints, 1)
	require.EqualValues(t, 1, h.DataPoints[0].Count)
	require.InDelta(t, 0.25, h.DataPoints[0].Sum, 0)
	require.Equal(t, "rate_limit", testutil.SpanStringAttr(t, h.DataPoints[0].Attributes, "reason"))
}

func TestPricesSeparateBothDimensions(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	counter, err := metry.NewMetricsRegistry(f.provider).NewCounter(priceCount)
	require.NoError(t, err)
	// Act.
	for id, facts := range map[string]priceFacts{"usd": reportedPrice(1, "USD"), "eur": reportedPrice(2, "EUR"), "estimate": textFacts()} {
		_, h, startErr := beginAttempt(t.Context(), f.tracker.Recorder(), "first", id)
		require.NoError(t, startErr)
		require.NoError(
			t,
			finishPriced(t.Context(), h, counter, facts, genai.OperationResult{Status: genai.OperationStatusOK}),
		)
	}
	data := hostMetrics(t, f)
	// Assert.
	costs := metrytest.FindFloat64Sum(t, data, metrytest.MetricSelector{Name: genai.CostMetricName})
	require.Len(t, costs.DataPoints, 3)
	require.LessOrEqual(t, len(costs.DataPoints), f.tracker.Profile().SeriesBudget)
	seen := map[string]float64{}
	for _, p := range costs.DataPoints {
		key := testutil.SpanStringAttr(
			t,
			p.Attributes,
			genai.CostCurrency,
		) + "/" + testutil.SpanStringAttr(
			t,
			p.Attributes,
			"metry.usage.source",
		)
		seen[key] = p.Value
	}
	require.InDelta(t, 1, seen["USD/provider_reported"], 0)
	require.InDelta(t, 2, seen["EUR/provider_reported"], 0)
	require.InDelta(t, 0.23, seen["USD/estimated"], 1e-12)
}

func TestPricingValidationAndCorrection(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	counter, err := metry.NewMetricsRegistry(f.provider).NewCounter(priceCount)
	require.NoError(t, err)
	_, h, err := beginAttempt(t.Context(), f.tracker.Recorder(), "first", "one")
	require.NoError(t, err)
	invalid := textFacts()
	invalid.usage.CacheReadInputTokens.Value = 101
	result := genai.OperationResult{Status: genai.OperationStatusOK}
	// Act.
	err = finishPriced(t.Context(), h, counter, invalid, result)
	// Assert.
	require.ErrorIs(t, err, genai.ErrInvalidObservation)
	require.Empty(t, f.spans.GetSpans())
	require.Empty(t, hostMetrics(t, f).ScopeMetrics)
	require.NoError(t, finishPriced(t.Context(), h, counter, textFacts(), result))
	require.Len(t, f.spans.GetSpans(), 1)
}
