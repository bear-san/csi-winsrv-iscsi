package iscsi_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
	"github.com/bear-san/csi-winsrv-iscsi/internal/iscsi"
)

const (
	target = "iqn.1991-05.com.microsoft:winsrv01-pvc-1-target"
	portal = "192.0.2.10:3260"
)

// recordingRunner records iscsiadm invocations and fails those containing a configured argument.
type recordingRunner struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]error
}

func (r *recordingRunner) Run(_ context.Context, args ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls = append(r.calls, strings.Join(args, " "))

	for arg, err := range r.fail {
		if slices.Contains(args, arg) {
			return err
		}
	}

	return nil
}

func TestClient_Login(t *testing.T) {
	t.Parallel()

	node := "--mode node --targetname " + target + " --portal " + portal
	update := node + " --op update --name "

	tests := map[string]struct {
		auth chap.Auth
		want []string
	}{
		"without CHAP": {
			auth: chap.Auth{},
			want: []string{
				update + "node.session.auth.authmethod --value None",
				update + "node.session.auth.username --value ",
				update + "node.session.auth.password --value ",
				update + "node.session.auth.username_in --value ",
				update + "node.session.auth.password_in --value ",
			},
		},
		"mutual CHAP": {
			auth: chap.Auth{
				Initiator: chap.Credential{Username: "node", Secret: "secret-aaaaaa"},
				Target:    chap.Credential{Username: "target", Secret: "secret-bbbbbb"},
			},
			want: []string{
				update + "node.session.auth.authmethod --value CHAP",
				update + "node.session.auth.username --value node",
				update + "node.session.auth.password --value secret-aaaaaa",
				update + "node.session.auth.username_in --value target",
				update + "node.session.auth.password_in --value secret-bbbbbb",
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := &recordingRunner{fail: map[string]error{
				"new":     &iscsi.ExitError{Code: iscsi.ExitSessionExists},
				"--login": &iscsi.ExitError{Code: iscsi.ExitSessionExists},
			}}

			err := iscsi.New(r).Login(t.Context(), target, portal, tt.auth)
			if err != nil {
				t.Fatalf("Login() error = %v, want existing records and sessions to count as success", err)
			}

			want := append([]string{node + " --op new", update + "node.startup --value manual"}, tt.want...)
			want = append(want, node+" --login")

			if diff := cmp.Diff(want, r.calls); diff != "" {
				t.Errorf("iscsiadm calls mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// A failed update must not put the secret into the error, which ends up in logs and events.
func TestClient_Login_ErrorHidesSecret(t *testing.T) {
	t.Parallel()

	const secret = "secret-aaaaaa"

	r := &recordingRunner{fail: map[string]error{secret: &iscsi.ExitError{Code: 8, Output: "failed"}}}
	auth := chap.Auth{Initiator: chap.Credential{Username: "node", Secret: secret}}

	err := iscsi.New(r).Login(t.Context(), target, portal, auth)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("Login() error = %v, want a failure without the secret", err)
	}
}

func TestClient_Login_Errors(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{"new", "update", "--login"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()

			failure := &iscsi.ExitError{Code: 8, Output: "timeout"}
			r := &recordingRunner{fail: map[string]error{arg: failure}}

			err := iscsi.New(r).Login(t.Context(), target, portal, chap.Auth{})
			if !errors.Is(err, failure) {
				t.Errorf("Login() error = %v, want the iscsiadm failure", err)
			}
		})
	}
}

func TestClient_Logout(t *testing.T) {
	t.Parallel()

	r := &recordingRunner{fail: map[string]error{
		"--logout": &iscsi.ExitError{Code: iscsi.ExitNoObjectsFound},
		"delete":   &iscsi.ExitError{Code: iscsi.ExitNoObjectsFound},
	}}

	err := iscsi.New(r).Logout(t.Context(), target, portal)
	if err != nil {
		t.Fatalf("Logout() error = %v, want missing sessions and records to count as success", err)
	}

	if len(r.calls) != 2 {
		t.Errorf("iscsiadm calls = %v", r.calls)
	}
}

func TestClient_Logout_Errors(t *testing.T) {
	t.Parallel()

	for _, arg := range []string{"--logout", "delete"} {
		t.Run(arg, func(t *testing.T) {
			t.Parallel()

			failure := &iscsi.ExitError{Code: iscsi.ExitSessionExists}
			r := &recordingRunner{fail: map[string]error{arg: failure}}

			err := iscsi.New(r).Logout(t.Context(), target, portal)
			if !errors.Is(err, failure) {
				t.Errorf("Logout() error = %v, want the iscsiadm failure", err)
			}
		})
	}
}

func TestClient_Rescan(t *testing.T) {
	t.Parallel()

	r := &recordingRunner{}

	err := iscsi.New(r).Rescan(t.Context(), target, portal)
	if err != nil {
		t.Fatalf("Rescan() error = %v", err)
	}

	want := []string{"--mode node --targetname " + target + " --portal " + portal + " --rescan"}
	if diff := cmp.Diff(want, r.calls); diff != "" {
		t.Errorf("iscsiadm calls mismatch (-want +got):\n%s", diff)
	}

	failure := &iscsi.ExitError{Code: iscsi.ExitNoObjectsFound}
	r = &recordingRunner{fail: map[string]error{"--rescan": failure}}

	if err = iscsi.New(r).Rescan(t.Context(), target, portal); !errors.Is(err, failure) {
		t.Errorf("Rescan() error = %v, want the iscsiadm failure, since a missing session cannot be rescanned", err)
	}
}

func TestExitError(t *testing.T) {
	t.Parallel()

	err := &iscsi.ExitError{Code: 21, Output: "no records found\n"}
	if got := err.Error(); got != "iscsiadm exited with 21: no records found" {
		t.Errorf("Error() = %q", got)
	}
}

func TestDevicePath(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"192.0.2.10:3260":     "/dev/disk/by-path/ip-192.0.2.10:3260-iscsi-" + target + "-lun-0",
		"[2001:db8::10]:3260": "/dev/disk/by-path/ip-[2001:db8::10]:3260-iscsi-" + target + "-lun-0",
	}

	for p, want := range tests {
		if got := iscsi.DevicePath("/dev/disk/by-path", p, target, 0); got != want {
			t.Errorf("DevicePath(%q) = %q, want %q", p, got, want)
		}
	}
}

func TestReadInitiatorName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)

		err := os.WriteFile(path, []byte(content), 0o600)
		if err != nil {
			t.Fatal(err)
		}

		return path
	}

	valid := write(
		"valid",
		"## DO NOT EDIT\n#InitiatorName=iqn.commented:out\nInitiatorName=iqn.2004-10.com.ubuntu:01:8f3a \n",
	)

	got, err := iscsi.ReadInitiatorName(valid)
	if err != nil || got != "iqn.2004-10.com.ubuntu:01:8f3a" {
		t.Errorf("ReadInitiatorName() = %q, %v", got, err)
	}

	if _, err = iscsi.ReadInitiatorName(write("empty", "# nothing\n")); !errors.Is(err, iscsi.ErrNoInitiatorName) {
		t.Errorf("ReadInitiatorName(empty) error = %v, want ErrNoInitiatorName", err)
	}

	if _, err = iscsi.ReadInitiatorName(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadInitiatorName(missing) error = %v, want ErrNotExist", err)
	}
}
