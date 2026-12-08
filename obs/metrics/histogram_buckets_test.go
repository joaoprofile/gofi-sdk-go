package metrics

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func histogramBounds(t *testing.T, unit string) []float64 {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	orig := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	t.Cleanup(func() { otel.SetMeterProvider(orig) })

	h, err := NewFloat64Histogram("test.duration."+unit, "duration", unit)
	require.NoError(t, err)
	h.Record(context.Background(), 0.3)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)
	require.Len(t, rm.ScopeMetrics[0].Metrics, 1)
	data, ok := rm.ScopeMetrics[0].Metrics[0].Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, data.DataPoints, 1)
	return data.DataPoints[0].Bounds
}

func TestNewFloat64Histogram_SecondsUseSecondBuckets(t *testing.T) {
	assert.Equal(t,
		[]float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10, 30, 60},
		histogramBounds(t, "s"))
}

func TestNewFloat64Histogram_OtherUnitsKeepTheSDKDefault(t *testing.T) {
	assert.Equal(t,
		[]float64{0, 5, 10, 25, 50, 75, 100, 250, 500, 750, 1000, 2500, 5000, 7500, 10000},
		histogramBounds(t, "ms"))
}
