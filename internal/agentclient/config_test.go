package agentclient_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient"
)

const minimalConfig = `
backends:
  - name: winsrv01
    endpoint: winsrv01.example.internal:9443
    tls:
      caFile: /etc/tls/ca.crt
      certFile: /etc/tls/tls.crt
      keyFile: /etc/tls/tls.key
`

func TestParse(t *testing.T) {
	t.Parallel()

	got, err := agentclient.Parse(
		[]byte(minimalConfig + "    portals: [\"192.0.2.10:3260\", \"[2001:db8::10]:3260\"]\n"),
	)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	want := &agentclient.Config{Backends: []agentclient.Backend{{
		Name:       "winsrv01",
		Endpoint:   "winsrv01.example.internal:9443",
		ServerName: "winsrv01.example.internal",
		TLS: agentclient.TLS{
			CAFile:   "/etc/tls/ca.crt",
			CertFile: "/etc/tls/tls.crt",
			KeyFile:  "/etc/tls/tls.key",
		},
		Portals: []string{"192.0.2.10:3260", "[2001:db8::10]:3260"},
	}}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Parse() mismatch (-want +got):\n%s", diff)
	}
}

func TestParse_ServerName(t *testing.T) {
	t.Parallel()

	got, err := agentclient.Parse([]byte(minimalConfig + "    serverName: agent.test\n"))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	if got.Backends[0].ServerName != "agent.test" {
		t.Errorf("ServerName = %q, want the configured name", got.Backends[0].ServerName)
	}
}

func TestParse_Invalid(t *testing.T) {
	t.Parallel()

	second := strings.Replace(minimalConfig, "backends:\n", "", 1)

	tests := map[string]string{
		"bad yaml":        "backends: [",
		"unknown key":     minimalConfig + "unknown: 1\n",
		"no backends":     "backends: []\n",
		"bad name":        strings.Replace(minimalConfig, "winsrv01\n", "WinSrv01\n", 1),
		"no port":         strings.Replace(minimalConfig, ":9443", "", 1),
		"port zero":       strings.Replace(minimalConfig, ":9443", ":0", 1),
		"no tls":          strings.Split(minimalConfig, "    tls:")[0],
		"hostname portal": minimalConfig + "    portals: [\"winsrv01:3260\"]\n",
		"duplicate":       minimalConfig + second,
	}

	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := agentclient.Parse([]byte(data)); !errors.Is(err, agentclient.ErrInvalidConfig) {
				t.Errorf("Parse() error = %v, want ErrInvalidConfig", err)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "controller.yaml")

	err := os.WriteFile(path, []byte(minimalConfig), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = agentclient.Load(path); err != nil {
		t.Errorf("Load() error = %v", err)
	}

	if _, err = agentclient.Load(path + ".missing"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load(missing) error = %v, want ErrNotExist", err)
	}
}

func TestLoad_Example(t *testing.T) {
	t.Parallel()

	_, err := agentclient.Load(filepath.Join("..", "..", "deploy", "kubernetes", "controller-config.example.yaml"))
	if err != nil {
		t.Errorf("the shipped example must stay valid: %v", err)
	}
}
