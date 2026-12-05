package chap_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

const (
	secretA = "secret-aaaaaa"
	secretB = "secret-bbbbbb"
)

func TestFromSecrets(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		secrets map[string]string
		want    chap.Auth
	}{
		"none": {secrets: nil, want: chap.Auth{}},
		"unrelated keys": {
			secrets: map[string]string{"token": "x"},
			want:    chap.Auth{},
		},
		"one-way": {
			secrets: map[string]string{chap.KeyUsername: "node", chap.KeyPassword: secretA},
			want:    chap.Auth{Initiator: chap.Credential{Username: "node", Secret: secretA}},
		},
		"mutual": {
			secrets: map[string]string{
				chap.KeyUsername: "node", chap.KeyPassword: secretA,
				chap.KeyUsernameIn: "target", chap.KeyPasswordIn: secretB,
			},
			want: chap.Auth{
				Initiator: chap.Credential{Username: "node", Secret: secretA},
				Target:    chap.Credential{Username: "target", Secret: secretB},
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := chap.FromSecrets(tt.secrets)
			if err != nil {
				t.Fatalf("FromSecrets() error = %v", err)
			}

			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("FromSecrets() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFromSecrets_Invalid(t *testing.T) {
	t.Parallel()

	tests := map[string]map[string]string{
		"no password":      {chap.KeyUsername: "node"},
		"no user name":     {chap.KeyPassword: secretA},
		"short secret":     {chap.KeyUsername: "node", chap.KeyPassword: "short"},
		"long secret":      {chap.KeyUsername: "node", chap.KeyPassword: strings.Repeat("a", chap.MaxSecretLen+1)},
		"space in secret":  {chap.KeyUsername: "node", chap.KeyPassword: "secret aaaaaa"},
		"non-ASCII name":   {chap.KeyUsername: "nöde", chap.KeyPassword: secretA},
		"long name":        {chap.KeyUsername: strings.Repeat("n", chap.MaxUsernameLen+1), chap.KeyPassword: secretA},
		"mutual only":      {chap.KeyUsernameIn: "target", chap.KeyPasswordIn: secretB},
		"mutual no secret": {chap.KeyUsername: "node", chap.KeyPassword: secretA, chap.KeyUsernameIn: "target"},
		"mutual same value": {
			chap.KeyUsername:   "node",
			chap.KeyPassword:   secretA,
			chap.KeyUsernameIn: "t",
			chap.KeyPasswordIn: secretA,
		},
	}

	for name, secrets := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := chap.FromSecrets(secrets)
			if !errors.Is(err, chap.ErrInvalid) {
				t.Errorf("FromSecrets() error = %v, want %v", err, chap.ErrInvalid)
			}
		})
	}
}

func TestAuth_EnabledMutual(t *testing.T) {
	t.Parallel()

	one := chap.Credential{Username: "node", Secret: secretA}
	two := chap.Credential{Username: "target", Secret: secretB}

	tests := map[string]struct {
		auth                chap.Auth
		enabled, wantMutual bool
	}{
		"none":    {auth: chap.Auth{}},
		"one-way": {auth: chap.Auth{Initiator: one}, enabled: true},
		"mutual":  {auth: chap.Auth{Initiator: one, Target: two}, enabled: true, wantMutual: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := tt.auth.Enabled(); got != tt.enabled {
				t.Errorf("Enabled() = %v, want %v", got, tt.enabled)
			}

			if got := tt.auth.Mutual(); got != tt.wantMutual {
				t.Errorf("Mutual() = %v, want %v", got, tt.wantMutual)
			}
		})
	}
}

func TestCredential_Redacted(t *testing.T) {
	t.Parallel()

	auth := chap.Auth{Initiator: chap.Credential{Username: "node", Secret: secretA}}

	var buf bytes.Buffer

	slog.New(slog.NewTextHandler(&buf, nil)).Info("auth", slog.Any("initiator", auth.Initiator))

	for _, out := range []string{
		fmt.Sprintf("%v", auth), fmt.Sprintf("%+v", auth), fmt.Sprintf("%#v", auth), buf.String(),
	} {
		if strings.Contains(out, secretA) {
			t.Errorf("output reveals the secret: %s", out)
		}

		if !strings.Contains(out, "node") {
			t.Errorf("output lacks the user name: %s", out)
		}
	}
}
