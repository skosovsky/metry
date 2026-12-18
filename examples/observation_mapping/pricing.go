package main

import (
	"context"
	"errors"
	"time"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
)

const (
	categoryUnknown   = "unknown"
	categoryReported  = "reported"
	categoryEstimated = "estimated"
	textRule          = "text"
	characterRule     = "character"
	priceCount        = "app_attempt_prices_total"
	waitMetric        = "app_retry_wait_seconds"
)

// The host selects a matching synthetic USD rule for this attempt.
// partition certifies exhaustive, disjoint ordinary and cache-read input.
type priceFacts struct {
	usage                     genai.Usage
	rule, currency, reference string
	partition                 bool
	characters                *int
}

func quote(f priceFacts) (float64, bool) {
	const (
		ordinaryRate  = 0.002
		cachedRate    = 0.001
		outputRate    = 0.003
		characterRate = 0.0001
	)
	if f.currency != "USD" || f.reference == "" {
		return 0, false
	}
	u := f.usage
	if (u.Currency != "" && u.Currency != f.currency) || (u.PriceReference != "" && u.PriceReference != f.reference) ||
		u.ImageCount.Present ||
		u.AudioSeconds.Present ||
		u.VideoSeconds.Present ||
		u.VideoFrames.Present {
		return 0, false
	}
	switch f.rule {
	case textRule:
		if !f.partition || !u.InputTokens.Present || !u.OutputTokens.Present || !u.CacheReadInputTokens.Present ||
			u.CacheWriteInputTokens.Value != 0 {
			return 0, false
		}
		cached := u.CacheReadInputTokens.Value
		ordinary := u.InputTokens.Value - cached
		return float64(
			ordinary,
		)*ordinaryRate + float64(
			cached,
		)*cachedRate + float64(
			u.OutputTokens.Value,
		)*outputRate, true
	case characterRule:
		if f.characters != nil && *f.characters >= 0 {
			return float64(*f.characters) * characterRate, true
		}
	}
	return 0, false
}

func price(f priceFacts) (genai.Usage, string, error) {
	u := f.usage
	if err := u.Validate(); err != nil {
		return genai.Usage{}, "", err
	}
	if u.Cost.Present {
		if u.Cost.Source != genai.SourceProvider {
			return genai.Usage{}, "", errMapping
		}
		return u, categoryReported, nil
	}
	amount, ok := quote(f)
	if !ok {
		return u, categoryUnknown, nil
	}
	u.Cost = genai.Observe(amount, genai.UnitCurrency, genai.SourceEstimated)
	u.Currency = f.currency
	u.PriceReference = f.reference
	if err := u.Validate(); err != nil {
		return genai.Usage{}, "", err
	}
	return u, categoryEstimated, nil
}

func beginAttempt(
	ctx context.Context,
	r genai.Recorder,
	provider, id string,
) (context.Context, *genai.OperationHandle, error) {
	return r.ForProvider(provider).StartOperation(ctx, genai.Operation{Name: "chat", Locality: genai.ExecutionRemote},
		genai.RecordingOptions{
			Identity: genai.CausalIdentity{
				RunID:       "run",
				OperationID: "generation",
				AttemptID:   id,
				Kind:        genai.IdentityAttempt,
			},
		})
}

func finishPriced(
	ctx context.Context,
	h *genai.OperationHandle,
	counter metry.CounterMetric,
	f priceFacts,
	result genai.OperationResult,
) error {
	u, category, err := price(f)
	if err != nil {
		return err
	}
	if !counter.OK() || result.Usage != (genai.Usage{}) {
		return errMapping
	}
	result.Usage = u
	if err = h.Finish(result); err != nil {
		return err
	}
	counter.Add(ctx, 1, metry.Labels{"category": category})
	return nil
}

// The scheduler supplies the observation. Absence means unknown, including
// when calls overlap. No sleep or reconstruction from provider durations.
func recordBackoff(ctx context.Context, hist metry.HistogramMetric, wait *time.Duration) error {
	if wait == nil {
		return nil
	}
	if !hist.OK() || *wait < 0 {
		return errors.New("invalid retry wait")
	}
	hist.Record(ctx, wait.Seconds(), metry.Labels{"reason": "rate_limit"})
	return nil
}
