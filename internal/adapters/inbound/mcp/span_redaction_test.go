package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

// A failed tool call is marked on its span by slug: the refusal's text quotes
// the caller's arguments.
func TestToolSpanNeverQuotesArguments(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	server := sdk.NewServer(&sdk.Implementation{Name: "s", Version: "1"}, nil)
	addTool(server, &sdk.Tool{Name: "boom"}, func(context.Context, struct{}) (struct{}, error) {
		return struct{}{}, argError("date must be YYYY-MM-DD, got %q", "s3cret")
	})
	clientTransport, serverTransport := sdk.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := server.Connect(ctx, serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	session, err := sdk.NewClient(&sdk.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	if _, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "boom"}); err != nil {
		t.Fatal(err)
	}

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	out := spans[0].Status().Description
	for _, ev := range spans[0].Events() {
		out += fmt.Sprint(ev.Attributes)
	}
	if out == "" || strings.Contains(out, "s3cret") {
		t.Errorf("span error = %q", out)
	}
}
