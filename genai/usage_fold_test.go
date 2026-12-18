package genai

import (
	"math"
	"strconv"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
)

func TestUsageFold(t *testing.T) {
	for _, tc := range []struct {
		mode       UsageMode
		last, want int
	}{
		{UsageDelta, 3, 5}, {UsageCumulative, 3, 3}, {UsageCumulative, 2, 2}, {UsageDelta, 0, 2},
	} {
		// Arrange.
		f, err := NewUsageFold(tc.mode, UnitTokens, SourceProvider)
		require.NoError(t, err)
		// Act.
		require.NoError(t, f.Push(1, tc.mode, Observe(2, UnitTokens, SourceProvider), false))
		require.NoError(t, f.Push(2, tc.mode, Observe(tc.last, UnitTokens, SourceProvider), true))
		got, err := f.End()
		// Assert.
		require.NoError(t, err)
		require.Equal(t, Observe(tc.want, UnitTokens, SourceProvider), got)
		require.ErrorIs(t, f.Push(3, tc.mode, got, true), ErrFinalized)
		absent, err := f.End()
		require.ErrorIs(t, err, ErrFinalized)
		require.Zero(t, absent)
	}
}

func TestUsageFoldRejectsPartial(t *testing.T) {
	v := Observe(2, UnitTokens, SourceProvider)
	for _, tc := range []struct {
		name  string
		seq   uint64
		mode  UsageMode
		v     Measurement[int]
		early bool
	}{
		{"gap", 3, UsageDelta, v, false}, {"repeat", 1, UsageDelta, v, false},
		{"zero", 0, UsageDelta, v, false}, {"mixed", 2, UsageCumulative, v, false},
		{"unit", 2, UsageDelta, Observe(1, UnitImages, SourceProvider), false},
		{"source", 2, UsageDelta, Observe(1, UnitTokens, SourceMeasured), false},
		{"negative", 2, UsageDelta, Observe(-1, UnitTokens, SourceProvider), false},
		{"absent", 2, UsageDelta, Measurement[int]{}, false},
		{"overflow", 2, UsageDelta, Observe(math.MaxInt, UnitTokens, SourceProvider), false},
		{"early", 2, UsageDelta, v, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			tr, out, collect := streamFixture(t)
			_, h, err := tr.Recorder().
				StartOperation(t.Context(), Operation{Name: "chat", Locality: ExecutionRemote}, RecordingOptions{})
			require.NoError(t, err)
			f, err := NewUsageFold(UsageDelta, UnitTokens, SourceProvider)
			require.NoError(t, err)
			require.NoError(t, f.Push(1, UsageDelta, v, tc.early))
			// Act.
			err = f.Push(tc.seq, tc.mode, tc.v, true)
			// Assert.
			require.ErrorIs(t, err, ErrInvalidObservation)
			require.ErrorIs(t, f.Push(2, UsageDelta, v, true), ErrInvalidObservation)
			assertNoFoldTotal(t, &f)
			require.Empty(t, out.GetSpans())
			require.Empty(t, collect().ScopeMetrics)
			require.NoError(
				t,
				h.Finish(
					OperationResult{
						Status:    OperationStatusError,
						ErrorType: "stream_aborted",
						Streaming: &StreamTimings{},
					},
				),
			)
			require.Len(t, out.GetSpans(), 1)
		})
	}
}

func assertNoFoldTotal(t *testing.T, f *UsageFold) {
	t.Helper()
	got, err := f.End()
	require.ErrorIs(t, err, ErrInvalidObservation)
	require.Zero(t, got)
}

func TestUsageFoldBounds(t *testing.T) {
	// Arrange.
	v := Observe(0, UnitFrames, SourceMeasured)
	f, err := NewUsageFold(UsageCumulative, v.Unit, v.Source)
	require.NoError(t, err)
	f.next = math.MaxUint64
	last := f
	// Act.
	err = f.Push(math.MaxUint64, UsageCumulative, v, false)
	// Assert.
	require.ErrorIs(t, err, ErrInvalidObservation)
	assertNoFoldTotal(t, &f)
	require.NoError(t, last.Push(math.MaxUint64, UsageCumulative, v, true))
	got, err := last.End()
	require.NoError(t, err)
	require.Equal(t, v, got)
}

func TestUsageFoldConfiguration(t *testing.T) {
	for _, tc := range []struct {
		mode   UsageMode
		unit   Unit
		source Source
	}{
		{0, UnitTokens, SourceMeasured}, {UsageDelta, UnitCurrency, SourceProvider}, {UsageDelta, UnitImages, SourceUnknown},
	} {
		// Arrange / Act.
		f, err := NewUsageFold(tc.mode, tc.unit, tc.source)
		// Assert.
		require.ErrorIs(t, err, ErrInvalidObservation)
		assertNoFoldTotal(t, &f)
	}
}

func BenchmarkUsageFold(b *testing.B) {
	for _, n := range []uint64{10, 1_000_000} {
		b.Run(strconv.FormatUint(n, 10), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				generateUsage(b, n)
			}
			b.ReportMetric(float64(unsafe.Sizeof(UsageFold{})), "bytes/state")
		})
	}
}

func generateUsage(b *testing.B, n uint64) {
	f, err := NewUsageFold(UsageDelta, UnitTokens, SourceMeasured)
	if err != nil {
		b.Fatal(err)
	}
	for i := uint64(1); i <= n; i++ {
		if err = f.Push(i, UsageDelta, Observe(1, UnitTokens, SourceMeasured), i == n); err != nil {
			b.Fatal(err)
		}
	}
	got, err := f.End()
	if err != nil || got.Value != int(n) {
		b.Fatal(got, err)
	}
}

func TestUsageFoldMissingFinalAndRegression(t *testing.T) {
	for _, regress := range []bool{false, true} {
		// Arrange.
		f, err := NewUsageFold(UsageCumulative, UnitImages, SourceEstimated)
		require.NoError(t, err)
		require.NoError(t, f.Push(1, UsageCumulative, Observe(3, UnitImages, SourceEstimated), false))
		// Act.
		if regress {
			require.ErrorIs(
				t,
				f.Push(2, UsageCumulative, Observe(2, UnitImages, SourceEstimated), true),
				ErrInvalidObservation,
			)
		}
		// Assert.
		assertNoFoldTotal(t, &f)
		require.ErrorIs(
			t,
			f.Push(2, UsageCumulative, Observe(3, UnitImages, SourceEstimated), true),
			ErrInvalidObservation,
		)
	}
}
