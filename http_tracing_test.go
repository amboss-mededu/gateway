package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nautilus/graphql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// recordSpans returns a context holding a new parent span, together with a function that lists the spans
// finished directly underneath it. The recorder hears about the spans of every test that runs at the same
// time, so only the children of the test's own parent are listed, which is what makes it safe for tests to
// run in parallel.
func recordSpans(t *testing.T) (context.Context, func() []sdktrace.ReadOnlySpan) {
	t.Helper()

	provider, ok := otel.GetTracerProvider().(*sdktrace.TracerProvider)
	require.True(t, ok, "TestMain installs the tracer provider")
	recorder := tracetest.NewSpanRecorder()
	provider.RegisterSpanProcessor(recorder)
	t.Cleanup(func() { provider.UnregisterSpanProcessor(recorder) })

	ctx, parent := otel.Tracer("test").Start(context.Background(), "caller")
	parentContext := parent.SpanContext()

	return ctx, func() []sdktrace.ReadOnlySpan {
		children := []sdktrace.ReadOnlySpan{}
		for _, span := range recorder.Ended() {
			if span.Parent().TraceID() == parentContext.TraceID() && span.Parent().SpanID() == parentContext.SpanID() {
				children = append(children, span)
			}
		}
		return children
	}
}

// failingWriter is a response writer whose client has gone away
type failingWriter struct {
	*httptest.ResponseRecorder
}

func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("broken pipe")
}

func TestGraphQLHandler_spans(t *testing.T) {
	t.Parallel()
	schema, err := graphql.LoadSchema(`
		type Query {
			queryA: String!
			queryB: String!
		}
	`)
	require.NoError(t, err)

	gateway, err := New([]*graphql.RemoteSchema{
		{Schema: schema, URL: "url1"},
	}, WithExecutor(ExecutorFunc(
		func(*ExecutionContext) (map[string]interface{}, error) {
			return map[string]interface{}{"queryA": "resultA"}, nil
		},
	)))
	require.NoError(t, err)

	table := []struct {
		name            string
		body            string
		writer          func(*httptest.ResponseRecorder) http.ResponseWriter
		wantSpans       []string
		wantBody        string
		wantWriteFailed bool
	}{
		{
			name:      "serializing and writing follow the execution of a single operation",
			body:      `{ "query": "{ queryA }" }`,
			wantSpans: []string{"gateway.request", "gateway.serialize", "gateway.write"},
			wantBody:  `{"data":{"queryA":"resultA"}}`,
		},
		{
			name:      "a batch is serialized and written once, after all of its operations",
			body:      `[{ "query": "{ queryA }" }, { "query": "{ queryA }" }]`,
			wantSpans: []string{"gateway.request", "gateway.request", "gateway.serialize", "gateway.write"},
			wantBody:  `[{"data":{"queryA":"resultA"}},{"data":{"queryA":"resultA"}}]`,
		},
		{
			name: "a write the client did not receive marks the write as failed",
			body: `{ "query": "{ queryA }" }`,
			writer: func(recorder *httptest.ResponseRecorder) http.ResponseWriter {
				return failingWriter{recorder}
			},
			wantSpans:       []string{"gateway.request", "gateway.serialize", "gateway.write"},
			wantBody:        `{"data":{"queryA":"resultA"}}`,
			wantWriteFailed: true,
		},
	}

	for _, row := range table {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, children := recordSpans(t)

			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/graphql", strings.NewReader(row.body))
			recorder := httptest.NewRecorder()
			var writer http.ResponseWriter = recorder
			if row.writer != nil {
				writer = row.writer(recorder)
			}

			gateway.GraphQLHandler(writer, request)

			spans := children()
			names := []string{}
			for _, span := range spans {
				names = append(names, span.Name())
			}
			require.Equal(t, row.wantSpans, names,
				"the spans are children of the incoming request's span and finish in the order the work happens")

			serialize, write := spans[len(spans)-2], spans[len(spans)-1]
			assert.Contains(t, serialize.Attributes(), attribute.Int("gateway.response.body.size", len(row.wantBody)),
				"the size of the body explains how long serializing and writing it took")
			assert.Equal(t, codes.Unset, serialize.Status().Code)
			assert.False(t, write.StartTime().Before(serialize.EndTime()), "writing starts once serializing is done")

			if row.wantWriteFailed {
				assert.Equal(t, codes.Error, write.Status().Code)
				// nothing reached the recorder, so there is no body to compare; the size of the body that
				// was serialized is already checked above
				return
			}
			assert.Equal(t, codes.Unset, write.Status().Code)
			assert.Equal(t, row.wantBody, recorder.Body.String())
		})
	}
}
