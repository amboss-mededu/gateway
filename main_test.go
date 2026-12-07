package gateway

import (
	"os"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// TestMain installs a global tracer provider before any test runs. The code under test finds its tracer
// through that global, the way it does in a service that sets its provider at startup, so it is set once
// here and never swapped out while tests run.
func TestMain(m *testing.M) {
	otel.SetTracerProvider(sdktrace.NewTracerProvider())
	os.Exit(m.Run())
}
