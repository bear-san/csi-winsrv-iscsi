package fake_test

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
	"github.com/bear-san/csi-winsrv-iscsi/internal/iscsi/fake"
)

func TestInitiator(t *testing.T) {
	t.Parallel()

	var logins []fake.Session

	i := fake.New(func(s fake.Session) { logins = append(logins, s) })
	a := fake.Session{Target: "iqn.1991-05.com.microsoft:a", Portal: "192.0.2.10:3260"}

	for range 2 {
		if err := i.Login(t.Context(), a.Target, a.Portal, chap.Auth{}); err != nil {
			t.Fatalf("Login() error = %v", err)
		}
	}

	if diff := cmp.Diff([]fake.Session{a}, i.Sessions()); diff != "" {
		t.Errorf("Sessions() mismatch (-want +got):\n%s", diff)
	}

	if len(logins) != 2 {
		t.Errorf("onLogin ran %d times, want 2", len(logins))
	}

	for range 2 {
		if err := i.Logout(t.Context(), a.Target, a.Portal); err != nil {
			t.Fatalf("Logout() error = %v", err)
		}
	}

	if len(i.Sessions()) != 0 {
		t.Errorf("Sessions() = %v after logout", i.Sessions())
	}
}

func TestInitiator_Auth(t *testing.T) {
	t.Parallel()

	i := fake.New(nil)
	a := fake.Session{Target: "iqn.1991-05.com.microsoft:a", Portal: "192.0.2.10:3260"}
	auth := chap.Auth{Initiator: chap.Credential{Username: "node", Secret: "secret-aaaaaa"}}

	if err := i.Login(t.Context(), a.Target, a.Portal, auth); err != nil {
		t.Fatalf("Login() error = %v", err)
	}

	if diff := cmp.Diff(auth, i.Auth(a.Target, a.Portal)); diff != "" {
		t.Errorf("Auth() mismatch (-want +got):\n%s", diff)
	}

	if err := i.Logout(t.Context(), a.Target, a.Portal); err != nil {
		t.Fatalf("Logout() error = %v", err)
	}

	if diff := cmp.Diff(chap.Auth{}, i.Auth(a.Target, a.Portal)); diff != "" {
		t.Errorf("Auth() after Logout() mismatch (-want +got):\n%s", diff)
	}
}

func TestInitiator_SetError(t *testing.T) {
	t.Parallel()

	i := fake.New(nil)
	injected := errors.New("unreachable")
	i.SetError(fake.OpLogin, func(s fake.Session) error {
		if s.Portal == "192.0.2.10:3260" {
			return injected
		}

		return nil
	})
	i.SetError(fake.OpLogout, func(fake.Session) error { return injected })

	if err := i.Login(t.Context(), "t", "192.0.2.10:3260", chap.Auth{}); !errors.Is(err, injected) {
		t.Errorf("Login() error = %v, want the injected error", err)
	}

	if err := i.Login(t.Context(), "t", "192.0.2.11:3260", chap.Auth{}); err != nil {
		t.Errorf("Login() through another portal error = %v", err)
	}

	if err := i.Logout(t.Context(), "t", "192.0.2.11:3260"); !errors.Is(err, injected) {
		t.Errorf("Logout() error = %v, want the injected error", err)
	}

	i.SetError(fake.OpLogout, nil)

	if err := i.Logout(t.Context(), "t", "192.0.2.11:3260"); err != nil {
		t.Errorf("Logout() error = %v", err)
	}
}

func TestInitiator_Rescan(t *testing.T) {
	t.Parallel()

	i := fake.New(nil)
	a := fake.Session{Target: "iqn.1991-05.com.microsoft:a", Portal: "192.0.2.10:3260"}

	if err := i.Rescan(t.Context(), a.Target, a.Portal); !errors.Is(err, fake.ErrNoSession) {
		t.Errorf("Rescan() without a session error = %v, want ErrNoSession", err)
	}

	if err := i.Login(t.Context(), a.Target, a.Portal, chap.Auth{}); err != nil {
		t.Fatal(err)
	}

	if err := i.Rescan(t.Context(), a.Target, a.Portal); err != nil {
		t.Fatalf("Rescan() error = %v", err)
	}

	if diff := cmp.Diff([]fake.Session{a}, i.Rescans()); diff != "" {
		t.Errorf("Rescans() mismatch (-want +got):\n%s", diff)
	}

	injected := errors.New("injected")
	i.SetError(fake.OpRescan, func(fake.Session) error { return injected })

	if err := i.Rescan(t.Context(), a.Target, a.Portal); !errors.Is(err, injected) {
		t.Errorf("Rescan() error = %v, want the injected error", err)
	}
}
