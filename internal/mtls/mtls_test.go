package mtls_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/mtls"
	"github.com/bear-san/csi-winsrv-iscsi/internal/testutil/testpki"
)

const (
	serverName = "agent.test"
	clientName = "controller.test"
)

type handshakeResult struct {
	serverErr error
	clientErr error
	peer      *x509.Certificate
}

func handshake(t *testing.T, serverCfg, clientCfg *tls.Config) handshakeResult {
	t.Helper()

	serverConn, clientConn := net.Pipe()

	t.Cleanup(func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	})

	serverErr := make(chan error, 1)

	go func() {
		err := tls.Server(serverConn, serverCfg).HandshakeContext(t.Context())
		// Closing unblocks the client when the server rejects it.
		_ = serverConn.Close()
		serverErr <- err
	}()

	client := tls.Client(clientConn, clientCfg)
	clientErr := client.HandshakeContext(t.Context())

	if clientErr == nil {
		// TLS 1.3 clients finish before the server verifies them; a read surfaces the server's verdict.
		_, clientErr = client.Read(make([]byte, 1))
		if errors.Is(clientErr, io.EOF) {
			clientErr = nil
		}
	}

	r := handshakeResult{serverErr: <-serverErr, clientErr: clientErr}
	if certs := client.ConnectionState().PeerCertificates; len(certs) > 0 {
		r.peer = certs[0]
	}

	return r
}

func setup(t *testing.T) (*testpki.CA, testpki.Files, *tls.Config) {
	t.Helper()

	ca := testpki.NewCA(t)
	files := ca.WriteFiles(t, t.TempDir(), serverName)

	cfg, err := mtls.NewServerConfig(mtls.ServerFiles{
		CertFile:     files.CertFile,
		KeyFile:      files.KeyFile,
		ClientCAFile: files.CAFile,
	}, []string{clientName}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewServerConfig() error = %v", err)
	}

	return ca, files, cfg
}

func clientConfig(ca *testpki.CA, cert *tls.Certificate) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    ca.Pool(),
		ServerName: serverName,
	}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}

	return cfg
}

func TestNewServerConfig_AcceptsAllowedClient(t *testing.T) {
	t.Parallel()

	ca, _, serverCfg := setup(t)
	cert := ca.Issue(t, clientName)

	r := handshake(t, serverCfg, clientConfig(ca, &cert))
	if r.serverErr != nil || r.clientErr != nil {
		t.Errorf("handshake errors: server = %v, client = %v", r.serverErr, r.clientErr)
	}
}

func TestNewServerConfig_RejectsOtherClientName(t *testing.T) {
	t.Parallel()

	ca, _, serverCfg := setup(t)
	cert := ca.Issue(t, "intruder.test")

	r := handshake(t, serverCfg, clientConfig(ca, &cert))
	if !errors.Is(r.serverErr, mtls.ErrNameNotAllowed) {
		t.Errorf("server error = %v, want ErrNameNotAllowed", r.serverErr)
	}
}

func TestNewServerConfig_RejectsMissingClientCertificate(t *testing.T) {
	t.Parallel()

	ca, _, serverCfg := setup(t)

	r := handshake(t, serverCfg, clientConfig(ca, nil))
	if r.serverErr == nil {
		t.Error("server accepted a client without a certificate")
	}
}

func TestNewServerConfig_RejectsClientFromOtherCA(t *testing.T) {
	t.Parallel()

	ca, _, serverCfg := setup(t)
	cert := testpki.NewCA(t).Issue(t, clientName)

	r := handshake(t, serverCfg, clientConfig(ca, &cert))
	if r.serverErr == nil {
		t.Error("server accepted a client certificate from an untrusted CA")
	}
}

func TestNewServerConfig_ReloadsRotatedCertificate(t *testing.T) {
	t.Parallel()

	ca, files, serverCfg := setup(t)
	cert := ca.Issue(t, clientName)

	before := handshake(t, serverCfg, clientConfig(ca, &cert)).peer

	ca.WriteFiles(t, filepath.Dir(files.CertFile), serverName)

	after := handshake(t, serverCfg, clientConfig(ca, &cert)).peer
	if before == nil || after == nil || before.SerialNumber.Cmp(after.SerialNumber) == 0 {
		t.Error("the rotated server certificate was not picked up")
	}
}

func TestNewServerConfig_KeepsLastGoodMaterial(t *testing.T) {
	t.Parallel()

	ca, files, serverCfg := setup(t)
	cert := ca.Issue(t, clientName)

	err := os.WriteFile(files.CertFile, []byte("broken"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	r := handshake(t, serverCfg, clientConfig(ca, &cert))
	if r.serverErr != nil || r.clientErr != nil {
		t.Errorf("handshake after a bad rotation: server = %v, client = %v", r.serverErr, r.clientErr)
	}
}

func TestNewServerConfig_Errors(t *testing.T) {
	t.Parallel()

	files := testpki.NewCA(t).WriteFiles(t, t.TempDir(), serverName)
	logger := slog.New(slog.DiscardHandler)
	valid := mtls.ServerFiles{CertFile: files.CertFile, KeyFile: files.KeyFile, ClientCAFile: files.CAFile}

	if _, err := mtls.NewServerConfig(valid, nil, logger); err == nil {
		t.Error("NewServerConfig() without allowed names succeeded")
	}

	missingCert := valid
	missingCert.CertFile = files.CertFile + ".missing"

	if _, err := mtls.NewServerConfig(missingCert, []string{clientName}, logger); err == nil {
		t.Error("NewServerConfig() with a missing certificate succeeded")
	}

	missingCA := valid
	missingCA.ClientCAFile = files.CAFile + ".missing"

	if _, err := mtls.NewServerConfig(missingCA, []string{clientName}, logger); err == nil {
		t.Error("NewServerConfig() with a missing CA succeeded")
	}

	emptyCA := valid
	emptyCA.ClientCAFile = files.KeyFile

	if _, err := mtls.NewServerConfig(emptyCA, []string{clientName}, logger); err == nil {
		t.Error("NewServerConfig() with a CA file without certificates succeeded")
	}
}

func newClientConfig(t *testing.T, ca *testpki.CA, dir, name string) *tls.Config {
	t.Helper()

	files := ca.WriteFiles(t, dir, name)

	cfg, err := mtls.NewClientConfig(mtls.ClientFiles{
		CertFile: files.CertFile,
		KeyFile:  files.KeyFile,
		CAFile:   files.CAFile,
	}, serverName, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewClientConfig() error = %v", err)
	}

	return cfg
}

func TestNewClientConfig_HandshakesWithServer(t *testing.T) {
	t.Parallel()

	ca, _, serverCfg := setup(t)
	clientCfg := newClientConfig(t, ca, t.TempDir(), clientName)

	r := handshake(t, serverCfg, clientCfg)
	if r.serverErr != nil || r.clientErr != nil {
		t.Errorf("handshake errors: server = %v, client = %v", r.serverErr, r.clientErr)
	}
}

func TestNewClientConfig_RejectsServerFromOtherCA(t *testing.T) {
	t.Parallel()

	_, _, serverCfg := setup(t)
	clientCfg := newClientConfig(t, testpki.NewCA(t), t.TempDir(), clientName)

	r := handshake(t, serverCfg, clientCfg)
	if r.clientErr == nil {
		t.Error("client accepted a server certificate from an untrusted CA")
	}
}

func TestNewClientConfig_ReloadsRotatedCertificate(t *testing.T) {
	t.Parallel()

	ca := testpki.NewCA(t)
	dir := t.TempDir()
	cfg := newClientConfig(t, ca, dir, clientName)
	info := &tls.CertificateRequestInfo{}

	before, err := cfg.GetClientCertificate(info)
	if err != nil {
		t.Fatal(err)
	}

	ca.WriteFiles(t, dir, clientName)

	after, err := cfg.GetClientCertificate(info)
	if err != nil {
		t.Fatal(err)
	}

	if before.Leaf.SerialNumber.Cmp(after.Leaf.SerialNumber) == 0 {
		t.Error("the rotated client certificate was not picked up")
	}
}

func TestNewClientConfig_Errors(t *testing.T) {
	t.Parallel()

	files := testpki.NewCA(t).WriteFiles(t, t.TempDir(), clientName)
	logger := slog.New(slog.DiscardHandler)

	tests := map[string]mtls.ClientFiles{
		"missing certificate": {CertFile: files.CertFile + ".missing", KeyFile: files.KeyFile, CAFile: files.CAFile},
		"missing CA":          {CertFile: files.CertFile, KeyFile: files.KeyFile, CAFile: files.CAFile + ".missing"},
	}

	for name, f := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := mtls.NewClientConfig(f, serverName, logger); err == nil {
				t.Error("NewClientConfig() succeeded")
			}
		})
	}
}
