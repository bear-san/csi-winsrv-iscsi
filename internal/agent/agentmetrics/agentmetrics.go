// Package agentmetrics records metrics specific to the agent.
package agentmetrics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/powershell"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
	"github.com/bear-san/csi-winsrv-iscsi/internal/metrics"
)

const (
	subsystem = "agent"
	resultOK  = "ok"
	// resultError is a failure without a script failure code, such as PowerShell failing to start.
	resultError = "error"
)

// Inventory is what the periodic refresh reads.
type Inventory interface {
	Pools() []volume.Pool
	List(ctx context.Context) ([]volume.Volume, error)
	Capacity(ctx context.Context, pool string) (*volume.Capacity, error)
}

// Metrics records agent metrics.
type Metrics struct {
	powershell    *prometheus.HistogramVec
	volumes       *prometheus.GaugeVec
	available     *prometheus.GaugeVec
	refreshErrors prometheus.Counter
	lastRefresh   prometheus.Gauge
}

// New registers the agent metrics.
func New(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		powershell: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: metrics.Namespace,
			Subsystem: subsystem,
			Name:      "powershell_operation_duration_seconds",
			Help:      "Duration of PowerShell operations by operation and result (ok, a failure code, or error).",
			Buckets:   prometheus.ExponentialBuckets(0.25, 2, 12), // 0.25s to about 8.5 minutes.
		}, []string{"operation", "result"}),
		volumes: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: metrics.Namespace,
			Subsystem: subsystem,
			Name:      "volumes",
			Help:      "Provisioned volumes by pool, as of the last refresh.",
		}, []string{"pool"}),
		available: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: metrics.Namespace,
			Subsystem: subsystem,
			Name:      "pool_available_bytes",
			Help:      "Free space of the volume that holds each pool, as of the last refresh.",
		}, []string{"pool"}),
		refreshErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: metrics.Namespace,
			Subsystem: subsystem,
			Name:      "inventory_refresh_errors_total",
			Help:      "Failed refreshes of the volume and pool metrics.",
		}),
		lastRefresh: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: metrics.Namespace,
			Subsystem: subsystem,
			Name:      "inventory_last_refresh_timestamp_seconds",
			Help:      "Time of the last successful refresh of the volume and pool metrics.",
		}),
	}
	reg.MustRegister(m.powershell, m.volumes, m.available, m.refreshErrors, m.lastRefresh)

	return m
}

// ObservePowerShell is a [powershell.Observer].
func (m *Metrics) ObservePowerShell(op string, elapsed time.Duration, err error) {
	m.powershell.WithLabelValues(op, resultOf(err)).Observe(elapsed.Seconds())
}

func resultOf(err error) string {
	if err == nil {
		return resultOK
	}

	if opErr, ok := errors.AsType[*powershell.OperationError](err); ok {
		return opErr.Code
	}

	return resultError
}

// Refresh updates the volume and pool metrics from inv.
func (m *Metrics) Refresh(ctx context.Context, inv Inventory) error {
	err := m.refresh(ctx, inv)
	if err != nil {
		m.refreshErrors.Inc()

		return err
	}

	m.lastRefresh.SetToCurrentTime()

	return nil
}

func (m *Metrics) refresh(ctx context.Context, inv Inventory) error {
	vols, err := inv.List(ctx)
	if err != nil {
		return fmt.Errorf("list volumes: %w", err)
	}

	counts := make(map[string]int)
	for _, v := range vols {
		counts[v.Pool]++
	}

	for _, p := range inv.Pools() {
		c, capErr := inv.Capacity(ctx, p.Name)
		if capErr != nil {
			return fmt.Errorf("capacity of pool %s: %w", p.Name, capErr)
		}

		m.volumes.WithLabelValues(p.Name).Set(float64(counts[p.Name]))
		m.available.WithLabelValues(p.Name).Set(float64(c.AvailableBytes))
	}

	return nil
}

// Run refreshes immediately and then every interval until ctx is canceled. Failures are logged and retried
// at the next interval, so Run returns nil.
func (m *Metrics) Run(ctx context.Context, inv Inventory, interval time.Duration, logger *slog.Logger) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		err := m.Refresh(ctx, inv)
		if err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "refresh metrics", slog.Any("error", err))
		}

		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
