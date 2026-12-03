package driver_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/bear-san/csi-winsrv-iscsi/internal/driver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/requestid"
)

const secret = "s3cr3t-value"

func intercept(t *testing.T, handler grpc.UnaryHandler) (string, error) {
	t.Helper()

	var buf bytes.Buffer

	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	req := &csi.NodeStageVolumeRequest{VolumeId: volumeID, Secrets: map[string]string{"password": secret}}

	_, err := driver.UnaryInterceptor(
		logger,
	)(
		t.Context(),
		req,
		&grpc.UnaryServerInfo{FullMethod: "/csi/NodeStageVolume"},
		handler,
	)

	return buf.String(), err
}

func TestUnaryInterceptor(t *testing.T) {
	t.Parallel()

	var sawID string

	logs, err := intercept(t, func(ctx context.Context, _ any) (any, error) {
		sawID = requestid.From(ctx)

		return &csi.NodeStageVolumeResponse{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if sawID == "" || !strings.Contains(logs, sawID) {
		t.Errorf("request ID %q is missing from the handler context or the logs:\n%s", sawID, logs)
	}

	if strings.Contains(logs, secret) {
		t.Errorf("secrets were logged:\n%s", logs)
	}

	if !strings.Contains(logs, volumeID) || !strings.Contains(logs, "request succeeded") {
		t.Errorf("logs lack the request:\n%s", logs)
	}
}

func TestUnaryInterceptor_Failure(t *testing.T) {
	t.Parallel()

	logs, err := intercept(t, func(context.Context, any) (any, error) {
		return nil, status.Error(codes.NotFound, "missing")
	})
	if status.Code(err) != codes.NotFound || !strings.Contains(logs, "request failed") {
		t.Errorf("error = %v, logs:\n%s", err, logs)
	}
}

func TestUnaryInterceptor_Panic(t *testing.T) {
	t.Parallel()

	logs, err := intercept(t, func(context.Context, any) (any, error) {
		panic(errors.New("boom"))
	})
	if status.Code(err) != codes.Internal || !strings.Contains(logs, "handler panicked") {
		t.Errorf("error = %v, logs:\n%s", err, logs)
	}
}
