package gateway

import (
	"context"
	"encoding/json"
	"net/http"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// This file only exists in our fork and contains our tracing additions. They
// live here so that the files shared with upstream change as little as
// possible: in the lines that call into this file, and in emitResponse, which
// returns the error of its write where upstream's version drops it.
//
// The spans cover what GraphQLHandler does once every operation has been
// executed: turning the results into JSON and writing them to the client. For
// a large response that takes as long as a call to a service, and without
// spans it is an unexplained remainder at the end of the caller's span.
//
// The spans for a request, its execution and its steps are older than this
// file. They are still started where the work happens, in gateway.go and
// execute.go.

// Uncompressed size. Deliberately not http.response.body.size, which is the
// size of the body as it was transferred, so the compressed size once a
// middleware compresses the response.
const responseBodySizeKey = attribute.Key("gateway.response.body.size")

// traced runs work in a span of the given name and marks the span as failed if
// work returns an error. work gets the span's context, so that spans it starts
// itself show up underneath it.
func traced(ctx context.Context, name string, work func(context.Context) error) error {
	ctx, span := otel.Tracer(tracerName).Start(ctx, name)
	defer span.End()

	err := work(ctx)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
}

// marshalTraced turns the response into JSON in a span that carries the size
// of the result. If that fails the size is zero: the body the handler sends in
// its place is not serialized in this span.
func marshalTraced(ctx context.Context, response any) (marshaled []byte, err error) {
	err = traced(ctx, "gateway.serialize", func(ctx context.Context) error {
		marshaled, err = json.Marshal(response)
		trace.SpanFromContext(ctx).SetAttributes(responseBodySizeKey.Int(len(marshaled)))
		return err
	})
	return marshaled, err
}

// emitResponseTraced sends the response in a span. The writer is whatever the
// caller wrapped around the connection, so the span includes the work
// middlewares do on the body while it is written, such as compression. It ends
// when the write returns, so it does not include what happens once the handler
// has returned, such as a compressor's final flush.
//
// A write that fails, for example because the client hung up, marks the span
// as failed. Otherwise a write that was cut short would look like a fast and
// successful one. The status has been sent by then, so there is nothing else
// to do about the error.
func emitResponseTraced(ctx context.Context, w http.ResponseWriter, code int, response string) {
	_ = traced(ctx, "gateway.write", func(context.Context) error {
		return emitResponse(w, code, response)
	})
}
