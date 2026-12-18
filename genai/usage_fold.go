package genai

import "math"

// UsageMode identifies the meaning of each integer update in one sequence.
type UsageMode uint8

const (
	UsageDelta UsageMode = iota + 1
	UsageCumulative
)

// UsageFold reduces one ordered sequence without reading or recording it.
// Use NewUsageFold. A single host owns the fold and must not copy it after use.
type UsageFold struct {
	unit    Unit
	source  Source
	next    uint64
	total   int
	mode    UsageMode
	pending bool
	done    bool
}

// NewUsageFold fixes the update mode, integer unit and known source.
// Store canonical constants to avoid retaining caller-owned string buffers.
func NewUsageFold(mode UsageMode, unit Unit, source Source) (UsageFold, error) {
	var f UsageFold
	for _, u := range [...]Unit{UnitTokens, UnitFrames, UnitImages} {
		if unit == u {
			f.unit = u
		}
	}
	for _, s := range [...]Source{SourceProvider, SourceMeasured, SourceEstimated} {
		if source == s {
			f.source = s
		}
	}
	if f.unit == "" || f.source == "" || (mode != UsageDelta && mode != UsageCumulative) {
		return UsageFold{}, invalidObservation("usage_fold", "invalid_configuration")
	}
	f.mode = mode
	f.next = 1
	return f, nil
}

func (f *UsageFold) reject() error {
	f.next = 0
	f.total = 0
	return invalidObservation("usage_fold", "invalid_sequence")
}

// Push accepts one present reading. Sequence numbers start at one.
// An invalid update before End permanently invalidates this sequence.
func (f *UsageFold) Push(sequence uint64, mode UsageMode, value Measurement[int], final bool) error {
	if f.done {
		return ErrFinalized
	}
	if f.pending || f.next == 0 || sequence != f.next || mode != f.mode || !value.Present ||
		value.Unit != f.unit || value.Source != f.source || value.Value < 0 || (!final && sequence == math.MaxUint64) {
		return f.reject()
	}
	if mode == UsageDelta {
		if value.Value > math.MaxInt-f.total {
			return f.reject()
		}
		f.total += value.Value
	} else {
		if value.Value < f.total {
			return f.reject()
		}
		f.total = value.Value
	}
	f.pending = final
	if !final {
		f.next++
	}
	return nil
}

// End confirms clean end of input and releases a marked total exactly once.
// Discard the fold on transport failure or cancellation instead of calling End.
func (f *UsageFold) End() (Measurement[int], error) {
	if f.done {
		return Measurement[int]{}, ErrFinalized
	}
	if f.next == 0 || !f.pending {
		return Measurement[int]{}, f.reject()
	}
	f.done = true
	return Observe(f.total, f.unit, f.source), nil
}
