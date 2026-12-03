package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/config"
)

const minimal = `
tls:
  certFile: 'C:\tls\server.crt'
  keyFile: 'C:\tls\server.key'
  clientCAFile: 'C:\tls\ca.crt'
  allowedClientNames: [csi-winsrv-iscsi-controller]
pools:
  - name: default
    path: 'D:\csi'
`

func TestParse_Defaults(t *testing.T) {
	t.Parallel()

	got, err := config.Parse([]byte(minimal))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	want := &config.Config{
		Listen:  "0.0.0.0:9443",
		Backend: config.BackendPowerShell,
		TLS: config.TLS{
			CertFile:           `C:\tls\server.crt`,
			KeyFile:            `C:\tls\server.key`,
			ClientCAFile:       `C:\tls\ca.crt`,
			AllowedClientNames: []string{"csi-winsrv-iscsi-controller"},
		},
		Pools: []config.Pool{{Name: "default", Path: `D:\csi`}},
		Limits: config.Limits{
			MaxVolumeSizeBytes:      1 << 40,
			MaxConcurrentOperations: 4,
			OperationTimeout:        30 * time.Minute,
		},
		Log:     config.Log{Level: "info"},
		Metrics: config.Metrics{RefreshInterval: time.Minute},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Parse() mismatch (-want +got):\n%s", diff)
	}
}

func TestParse_Full(t *testing.T) {
	t.Parallel()

	data := minimal + `
listen: "192.0.2.10:10443"
backend: fake
iscsi:
  portals: ["192.0.2.10:3260", "[2001:db8::10]:3260"]
limits:
  maxVolumeSizeBytes: 1073741824
  maxConcurrentOperations: 2
  operationTimeout: 5m
log:
  file: 'C:\ProgramData\csi-winsrv-iscsi\agent.log'
  level: debug
metrics:
  listen: "0.0.0.0:9820"
  refreshInterval: 5m
`

	got, err := config.Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if got.Listen != "192.0.2.10:10443" || got.Backend != config.BackendFake ||
		len(got.ISCSI.Portals) != 2 || got.Limits.MaxVolumeSizeBytes != 1<<30 ||
		got.Limits.MaxConcurrentOperations != 2 || got.Limits.OperationTimeout != 5*time.Minute ||
		got.Log.Level != "debug" || got.Log.File == "" ||
		got.Metrics.Listen != "0.0.0.0:9820" || got.Metrics.RefreshInterval != 5*time.Minute {
		t.Errorf("Parse() = %+v", got)
	}
}

func TestParse_Invalid(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"unknown key":      minimal + "unknown: 1\n",
		"bad yaml":         "tls: [",
		"bad backend":      minimal + "backend: wmi\n",
		"fake no portals":  minimal + "backend: fake\n",
		"bad listen":       minimal + "listen: nonsense\n",
		"bad portal":       minimal + "iscsi:\n  portals: [\"192.0.2.10\"]\n",
		"portal port zero": minimal + "iscsi:\n  portals: [\"192.0.2.10:0\"]\n",
		"no tls": `
tls:
  allowedClientNames: [x]
pools: [{name: default, path: 'D:\csi'}]
`,
		"no allowed names": strings.Replace(minimal, "allowedClientNames: [csi-winsrv-iscsi-controller]", "", 1),
		"no pools":         strings.Split(minimal, "pools:")[0],
		"negative limit":   minimal + "limits:\n  maxConcurrentOperations: -1\n",
		"bad metrics":      minimal + "metrics:\n  listen: nonsense\n",
		"negative refresh": minimal + "metrics:\n  refreshInterval: -1m\n",
	}

	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := config.Parse([]byte(data)); !errors.Is(err, config.ErrInvalid) {
				t.Errorf("Parse() error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestLoad_Example(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(filepath.Join("..", "..", "..", "deploy", "agent", "agent.example.yaml"))
	if err != nil {
		t.Fatalf("the shipped example must stay valid: %v", err)
	}

	if cfg.Backend != config.BackendPowerShell || cfg.Limits.OperationTimeout != 30*time.Minute {
		t.Errorf("Load(example) = %+v", cfg)
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "agent.yaml")

	err := os.WriteFile(path, []byte(minimal), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = config.Load(path); err != nil {
		t.Errorf("Load() error = %v", err)
	}

	if _, err = config.Load(filepath.Join(t.TempDir(), "missing.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load() of a missing file error = %v, want ErrNotExist", err)
	}
}
