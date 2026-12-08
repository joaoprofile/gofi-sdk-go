// Package metrics is the OpenTelemetry metric API used by gofi and by
// applications: it records through the global MeterProvider and links no
// exporter or gRPC code. obs.Init installs the exporting provider; until then
// (or without it) every instrument is a no-op.
package metrics

import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

const meterName = "gofi_otel"

// Meter returns the gofi meter from the global MeterProvider.
func Meter() metric.Meter {
	return otel.Meter(meterName)
}

// secondBuckets are the OpenTelemetry semantic-convention boundaries for
// durations in seconds, extended to one minute for batch work. The SDK
// defaults are sized for milliseconds and would put nearly every observation
// in the first bucket.
var secondBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10, 30, 60}

// NewFloat64Histogram creates a histogram on the gofi meter. A histogram in
// seconds (unit "s") gets boundaries sized for seconds; any other unit keeps
// the SDK defaults.
func NewFloat64Histogram(name, description, unit string) (metric.Float64Histogram, error) {
	opts := []metric.Float64HistogramOption{
		metric.WithDescription(description),
		metric.WithUnit(unit),
	}
	if unit == "s" {
		opts = append(opts, metric.WithExplicitBucketBoundaries(secondBuckets...))
	}
	return Meter().Float64Histogram(name, opts...)
}

func NewInt64Counter(name, description string) (metric.Int64Counter, error) {
	return Meter().Int64Counter(name,
		metric.WithDescription(description),
	)
}

func NewFloat64Counter(name, description string) (metric.Float64Counter, error) {
	return Meter().Float64Counter(name,
		metric.WithDescription(description),
	)
}

func NewInt64UpDownCounter(name, description string) (metric.Int64UpDownCounter, error) {
	return Meter().Int64UpDownCounter(name,
		metric.WithDescription(description),
	)
}

func NewFloat64UpDownCounter(name, description string) (metric.Float64UpDownCounter, error) {
	return Meter().Float64UpDownCounter(name,
		metric.WithDescription(description),
	)
}

func NewFloat64Gauge(name, description, unit string) (metric.Float64Gauge, error) {
	return Meter().Float64Gauge(name,
		metric.WithDescription(description),
		metric.WithUnit(unit),
	)
}

func NewInt64Gauge(name, description, unit string) (metric.Int64Gauge, error) {
	return Meter().Int64Gauge(name,
		metric.WithDescription(description),
		metric.WithUnit(unit),
	)
}
