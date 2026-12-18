package metry_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/testutil"
)

func TestExecutorWrap_CreatesSpan(t *testing.T) {
	ctx := context.Background()
	mem := testutil.NewInMemoryTraceExporter()
	metricMem := testutil.NewInMemoryMetricExporter()
	provider, err := metry.New(
		ctx,
		metry.WithServiceName("root-exec"),
		metry.WithExporter(mem.SDKSpanExporter()),
		metry.WithMetricExporter(metricMem.SDKExporter()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = provider.Shutdown(ctx) })

	wrapped, wrappedErr := metry.ExecutorWrap(provider, "root-op", func(_ context.Context, n int) (int, error) {
		return n * 2, nil
	})
	require.NoError(t, wrappedErr)

	out, err := wrapped(ctx, 21)
	require.NoError(t, err)
	assert.Equal(t, 42, out)

	require.NoError(t, provider.ForceFlush(ctx))
	assert.GreaterOrEqual(t, mem.Len(), 1)
}
