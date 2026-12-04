package agentmetrics_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/agentmetrics"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/powershell"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
)

var errInjected = errors.New("injected")

// inventory is a canned [agentmetrics.Inventory] that counts List calls.
type inventory struct {
	vols    []volume.Volume
	listErr error
	capErr  error
	lists   atomic.Int32
}

func (i *inventory) Pools() []volume.Pool {
	return []volume.Pool{{Name: "default"}, {Name: "ssd"}}
}

func (i *inventory) List(context.Context) ([]volume.Volume, error) {
	i.lists.Add(1)

	return i.vols, i.listErr
}

func (i *inventory) Capacity(_ context.Context, pool string) (*volume.Capacity, error) {
	if i.capErr != nil {
		return nil, i.capErr
	}

	if pool == "ssd" {
		return &volume.Capacity{AvailableBytes: 2048}, nil
	}

	return &volume.Capacity{AvailableBytes: 1024}, nil
}

func TestMetrics_ObservePowerShell(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := agentmetrics.New(reg)

	m.ObservePowerShell("get-target", time.Second, nil)
	m.ObservePowerShell("get-target", time.Second, &powershell.OperationError{Op: "get-target", Code: "NotFound"})
	m.ObservePowerShell("new-target", time.Second, errInjected)

	const name = "csi_winsrv_iscsi_agent_powershell_operation_duration_seconds"
	if n := testutil.CollectAndCount(reg, name); n != 3 {
		t.Errorf("%s has %d series, want ok, NotFound, and error", name, n)
	}
}

func TestMetrics_Refresh(t *testing.T) {
	t.Parallel()

	reg := prometheus.NewRegistry()
	m := agentmetrics.New(reg)
	inv := &inventory{vols: []volume.Volume{{Pool: "default"}, {Pool: "default"}}}

	if err := m.Refresh(t.Context(), inv); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}

	want := `
# HELP csi_winsrv_iscsi_agent_volumes Provisioned volumes by pool, as of the last refresh.
# TYPE csi_winsrv_iscsi_agent_volumes gauge
csi_winsrv_iscsi_agent_volumes{pool="default"} 2
csi_winsrv_iscsi_agent_volumes{pool="ssd"} 0
# HELP csi_winsrv_iscsi_agent_pool_available_bytes Free space of the volume that holds each pool, as of the last refresh.
# TYPE csi_winsrv_iscsi_agent_pool_available_bytes gauge
csi_winsrv_iscsi_agent_pool_available_bytes{pool="default"} 1024
csi_winsrv_iscsi_agent_pool_available_bytes{pool="ssd"} 2048
`

	err := testutil.GatherAndCompare(reg, strings.NewReader(want),
		"csi_winsrv_iscsi_agent_volumes", "csi_winsrv_iscsi_agent_pool_available_bytes")
	if err != nil {
		t.Error(err)
	}
}

func TestMetrics_Refresh_Errors(t *testing.T) {
	t.Parallel()

	for name, inv := range map[string]*inventory{
		"list":     {listErr: errInjected},
		"capacity": {capErr: errInjected},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			reg := prometheus.NewRegistry()
			m := agentmetrics.New(reg)

			if err := m.Refresh(t.Context(), inv); !errors.Is(err, errInjected) {
				t.Errorf("Refresh() error = %v, want the injected error", err)
			}

			want := `
# HELP csi_winsrv_iscsi_agent_inventory_refresh_errors_total Failed refreshes of the volume and pool metrics.
# TYPE csi_winsrv_iscsi_agent_inventory_refresh_errors_total counter
csi_winsrv_iscsi_agent_inventory_refresh_errors_total 1
`

			err := testutil.GatherAndCompare(reg, strings.NewReader(want),
				"csi_winsrv_iscsi_agent_inventory_refresh_errors_total")
			if err != nil {
				t.Error(err)
			}
		})
	}
}

func TestMetrics_Run(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		m := agentmetrics.New(prometheus.NewRegistry())
		inv := &inventory{listErr: errInjected}

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)

		go func() { done <- m.Run(ctx, inv, time.Minute, slog.New(slog.DiscardHandler)) }()

		synctest.Wait()

		if n := inv.lists.Load(); n != 1 {
			t.Errorf("List called %d times before the first interval, want 1", n)
		}

		time.Sleep(time.Minute)
		synctest.Wait()

		if n := inv.lists.Load(); n != 2 {
			t.Errorf("List called %d times after one interval, want 2", n)
		}

		cancel()

		if err := <-done; err != nil {
			t.Errorf("Run() error = %v", err)
		}
	})
}
