package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/server"
)

type interceptorResult struct {
	resp  any
	err   error
	entry map[string]any
}

func runInterceptor(ctx context.Context, t *testing.T, handler grpc.UnaryHandler) interceptorResult {
	t.Helper()

	var buf bytes.Buffer

	interceptor := server.UnaryInterceptor(slog.New(slog.NewJSONHandler(&buf, nil)))
	resp, err := interceptor(ctx, "req", &grpc.UnaryServerInfo{FullMethod: "/svc/Method"}, handler)

	var entry map[string]any
	if jsonErr := json.Unmarshal(buf.Bytes(), &entry); jsonErr != nil {
		t.Fatalf("log is not a single JSON entry: %v: %s", jsonErr, buf.String())
	}

	return interceptorResult{resp: resp, err: err, entry: entry}
}

func TestUnaryInterceptor_Success(t *testing.T) {
	t.Parallel()

	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(server.RequestIDKey, "req-1"))

	r := runInterceptor(ctx, t, func(context.Context, any) (any, error) { return "ok", nil })
	if r.err != nil || r.resp != "ok" {
		t.Fatalf("interceptor = %v, %v", r.resp, r.err)
	}

	if r.entry["requestID"] != "req-1" || r.entry["method"] != "/svc/Method" || r.entry["code"] != "OK" {
		t.Errorf("log entry = %v", r.entry)
	}
}

func TestUnaryInterceptor_Error(t *testing.T) {
	t.Parallel()

	r := runInterceptor(t.Context(), t, func(context.Context, any) (any, error) {
		return nil, status.Error(codes.NotFound, "missing")
	})
	if status.Code(r.err) != codes.NotFound {
		t.Fatalf("error = %v, want NotFound", r.err)
	}

	if r.entry["level"] != "WARN" || r.entry["code"] != "NotFound" {
		t.Errorf("log entry = %v", r.entry)
	}

	if _, ok := r.entry["requestID"]; ok {
		t.Error("requestID logged without metadata")
	}
}

func TestUnaryInterceptor_Panic(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	interceptor := server.UnaryInterceptor(slog.New(slog.NewJSONHandler(&buf, nil)))

	resp, err := interceptor(t.Context(), "req", &grpc.UnaryServerInfo{FullMethod: "/svc/Method"},
		func(context.Context, any) (any, error) { panic("boom") })
	if resp != nil || status.Code(err) != codes.Internal {
		t.Errorf("interceptor = %v, %v, want nil, Internal", resp, err)
	}

	if !bytes.Contains(buf.Bytes(), []byte(`"panic":"boom"`)) {
		t.Errorf("panic not logged: %s", buf.String())
	}
}
