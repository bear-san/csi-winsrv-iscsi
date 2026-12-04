// Package metrics exposes Prometheus metrics of the controller, the node plugin, and the agent.
package metrics

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// Namespace prefixes every metric of this project.
const Namespace = "csi_winsrv_iscsi"

const (
	// Path is where metrics are served.
	Path = "/metrics"

	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

// NewRegistry returns a registry with the Go runtime and process collectors.
func NewRegistry() *prometheus.Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	return reg
}

// GRPC records gRPC requests served.
type GRPC struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// NewGRPC registers gRPC server metrics under subsystem, such as "controller" or "agent".
func NewGRPC(reg prometheus.Registerer, subsystem string) *GRPC {
	g := &GRPC{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: Namespace,
			Subsystem: subsystem,
			Name:      "grpc_requests_total",
			Help:      "gRPC requests by method and status code.",
		}, []string{"method", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: Namespace,
			Subsystem: subsystem,
			Name:      "grpc_request_duration_seconds",
			Help:      "Duration of gRPC requests by method.",
			Buckets:   prometheus.ExponentialBuckets(0.005, 4, 10), // 5ms to about 22 minutes.
		}, []string{"method"}),
	}
	reg.MustRegister(g.requests, g.duration)

	return g
}

// UnaryInterceptor records every unary request.
func (g *GRPC) UnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		start := time.Now()
		resp, err := handler(ctx, req)

		g.duration.WithLabelValues(info.FullMethod).Observe(time.Since(start).Seconds())
		g.requests.WithLabelValues(info.FullMethod, status.Code(err).String()).Inc()

		return resp, err
	}
}

// Serve serves the metrics in gatherer over HTTP on lis until ctx is canceled.
func Serve(ctx context.Context, lis net.Listener, gatherer prometheus.Gatherer) error {
	mux := http.NewServeMux()
	mux.Handle(Path, promhttp.HandlerFor(gatherer, promhttp.HandlerOpts{}))

	srv := &http.Server{Handler: mux, ReadHeaderTimeout: readHeaderTimeout}

	served := make(chan error, 1)

	go func() { served <- srv.Serve(lis) }()

	select {
	case err := <-served:
		return fmt.Errorf("serve metrics: %w", err)
	case <-ctx.Done():
	}

	// The shutdown deadline must not inherit ctx, which is already canceled at this point.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	err := srv.Shutdown(shutdownCtx)
	if served := <-served; !errors.Is(served, http.ErrServerClosed) {
		err = errors.Join(err, served)
	}

	if err != nil {
		return fmt.Errorf("stop metrics server: %w", err)
	}

	return nil
}
