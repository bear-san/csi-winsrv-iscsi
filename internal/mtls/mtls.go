// Package mtls builds mutual TLS configurations whose certificates can be rotated without a restart.
package mtls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
)

// ErrNameNotAllowed is returned when a peer certificate carries none of the allowed names.
var ErrNameNotAllowed = errors.New("peer certificate name is not allowed")

// ServerFiles are the PEM files of a server.
type ServerFiles struct {
	CertFile     string
	KeyFile      string
	ClientCAFile string
}

// NewServerConfig returns a TLS 1.3 configuration that requires a client certificate issued by the
// client CA and carrying one of allowedNames as a DNS or URI SAN.
//
// Files are read again on every handshake, so rotated certificates take effect for new connections.
// If a reload fails, the last good files keep being used.
func NewServerConfig(files ServerFiles, allowedNames []string, logger *slog.Logger) (*tls.Config, error) {
	if len(allowedNames) == 0 {
		return nil, errors.New("at least one allowed client name is required")
	}

	r := &reloader{
		files:  pemFiles{cert: files.CertFile, key: files.KeyFile, ca: files.ClientCAFile},
		logger: logger,
	}

	_, err := r.current(context.Background())
	if err != nil {
		return nil, err
	}

	allowed := slices.Clone(allowedNames)

	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			m, loadErr := r.current(hello.Context())
			if loadErr != nil {
				return nil, loadErr
			}

			return &tls.Config{
				MinVersion:       tls.VersionTLS13,
				Certificates:     []tls.Certificate{m.cert},
				ClientAuth:       tls.RequireAndVerifyClientCert,
				ClientCAs:        m.cas,
				VerifyConnection: verifyPeerName(allowed),
			}, nil
		},
	}, nil
}

// ClientFiles are the PEM files of a client.
type ClientFiles struct {
	CertFile string
	KeyFile  string
	CAFile   string
}

// NewClientConfig returns a TLS 1.3 configuration that presents the client certificate and verifies
// that the server certificate is issued by the CA for serverName.
//
// The client certificate is read again on every handshake. The CA is read once: unlike leaf
// certificates, which cert-manager renews routinely, replacing the CA is a planned operation
// that can include a restart.
func NewClientConfig(files ClientFiles, serverName string, logger *slog.Logger) (*tls.Config, error) {
	r := &reloader{files: pemFiles{cert: files.CertFile, key: files.KeyFile, ca: files.CAFile}, logger: logger}

	m, err := r.current(context.Background())
	if err != nil {
		return nil, err
	}

	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    m.cas,
		ServerName: serverName,
		GetClientCertificate: func(info *tls.CertificateRequestInfo) (*tls.Certificate, error) {
			cur, loadErr := r.current(info.Context())
			if loadErr != nil {
				return nil, loadErr
			}

			return &cur.cert, nil
		},
	}, nil
}

type pemFiles struct {
	cert string
	key  string
	ca   string
}

type material struct {
	cert tls.Certificate
	cas  *x509.CertPool
}

type reloader struct {
	files  pemFiles
	logger *slog.Logger

	mu   sync.Mutex
	last *material
}

func (r *reloader) current(ctx context.Context) (*material, error) {
	m, err := load(r.files)

	r.mu.Lock()
	defer r.mu.Unlock()

	if err == nil {
		r.last = m

		return m, nil
	}

	if r.last == nil {
		return nil, err
	}

	r.logger.WarnContext(ctx, "keeping the previous TLS material because reloading failed", slog.Any("error", err))

	return r.last, nil
}

func load(files pemFiles) (*material, error) {
	cert, err := tls.LoadX509KeyPair(files.cert, files.key)
	if err != nil {
		return nil, fmt.Errorf("load certificate: %w", err)
	}

	caPEM, err := os.ReadFile(files.ca)
	if err != nil {
		return nil, fmt.Errorf("read CA: %w", err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("CA %s contains no certificate", files.ca)
	}

	return &material{cert: cert, cas: pool}, nil
}

func verifyPeerName(allowed []string) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return ErrNameNotAllowed
		}

		leaf := cs.PeerCertificates[0]
		names := slices.Clone(leaf.DNSNames)

		for _, u := range leaf.URIs {
			names = append(names, u.String())
		}

		for _, n := range names {
			if slices.Contains(allowed, n) {
				return nil
			}
		}

		return fmt.Errorf("%w: %v", ErrNameNotAllowed, names)
	}
}
