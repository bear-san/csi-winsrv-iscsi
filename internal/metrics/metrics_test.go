package metrics_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/bear-san/csi-winsrv-iscsi/internal/metrics"
)

func TestGRPC_UnaryInterceptor(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	intercept := metrics.NewGRPC(reg, "controller").UnaryInterceptor()
	info := &grpc.UnaryServerInfo{FullMethod: "/csi.v1.Controller/CreateVolume"}

	handlers := []grpc.UnaryHandler{
		func(context.Context, any) (any, error) { return "ok", nil },
		func(context.Context, any) (any, error) { return nil, status.Error(codes.Aborted, "busy") },
	}

	for _, h := range handlers {
		_, _ = intercept(t.Context(), nil, info, h)
	}

	want := `
# HELP csi_winsrv_iscsi_controller_grpc_requests_total gRPC requests by method and status code.
# TYPE csi_winsrv_iscsi_controller_grpc_requests_total counter
csi_winsrv_iscsi_controller_grpc_requests_total{code="Aborted",method="/csi.v1.Controller/CreateVolume"} 1
csi_winsrv_iscsi_controller_grpc_requests_total{code="OK",method="/csi.v1.Controller/CreateVolume"} 1
`

	err := testutil.GatherAndCompare(reg, strings.NewReader(want), "csi_winsrv_iscsi_controller_grpc_requests_total")
	if err != nil {
		t.Error(err)
	}

	if n := testutil.CollectAndCount(reg, "csi_winsrv_iscsi_controller_grpc_request_duration_seconds"); n != 1 {
		t.Errorf("duration series = %d, want 1", n)
	}
}

func TestServe(t *testing.T) {
	t.Parallel()

	reg := metrics.NewRegistry()

	var lc net.ListenConfig

	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- metrics.Serve(ctx, lis, reg) }()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+lis.Addr().String()+metrics.Path, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s error = %v", metrics.Path, err)
	}

	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "go_goroutines") {
		t.Errorf("GET %s = %d, %v", metrics.Path, resp.StatusCode, err)
	}

	cancel()

	if err = <-done; err != nil {
		t.Errorf("Serve() error = %v", err)
	}
}

func TestServe_ListenerClosed(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	_ = lis.Close()

	if err = metrics.Serve(t.Context(), lis, prometheus.NewRegistry()); err == nil {
		t.Error("Serve() on a closed listener succeeded")
	}
}
