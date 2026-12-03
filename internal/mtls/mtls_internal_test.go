package mtls

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/url"
	"testing"
)

func TestVerifyPeerName(t *testing.T) {
	t.Parallel()

	spiffe, err := url.Parse("spiffe://cluster.local/ns/kube-system/sa/controller")
	if err != nil {
		t.Fatal(err)
	}

	verify := verifyPeerName([]string{"controller.test", spiffe.String()})

	tests := []struct {
		name string
		cert *x509.Certificate
		ok   bool
	}{
		{name: "dns", cert: &x509.Certificate{DNSNames: []string{"other", "controller.test"}}, ok: true},
		{name: "uri", cert: &x509.Certificate{URIs: []*url.URL{spiffe}}, ok: true},
		{name: "common name only", cert: &x509.Certificate{}, ok: false},
		{name: "other dns", cert: &x509.Certificate{DNSNames: []string{"controller.test.evil"}}, ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			verifyErr := verify(tls.ConnectionState{PeerCertificates: []*x509.Certificate{tt.cert}})
			if (verifyErr == nil) != tt.ok {
				t.Errorf("verify() error = %v, want ok = %v", verifyErr, tt.ok)
			}
		})
	}

	if err = verify(tls.ConnectionState{}); !errors.Is(err, ErrNameNotAllowed) {
		t.Errorf("verify() without certificates error = %v", err)
	}
}
