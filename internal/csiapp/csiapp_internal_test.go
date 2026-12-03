package csiapp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/iqn"
	"github.com/bear-san/csi-winsrv-iscsi/internal/iscsi"
)

func TestReadNodeID(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(name, initiator string) string {
		path := filepath.Join(dir, name)

		err := os.WriteFile(path, []byte("InitiatorName="+initiator+"\n"), 0o600)
		if err != nil {
			t.Fatal(err)
		}

		return path
	}

	got, err := readNodeID(write("valid", "iqn.2004-10.com.ubuntu:01:8f3a"))
	if err != nil || got != "iqn.2004-10.com.ubuntu:01:8f3a" {
		t.Errorf("readNodeID() = %q, %v", got, err)
	}

	if _, err = readNodeID(write("invalid", "not-an-iqn")); !errors.Is(err, iqn.ErrInvalid) {
		t.Errorf("readNodeID(invalid) error = %v, want ErrInvalid", err)
	}

	if _, err = readNodeID(write("long", "iqn.2004-10.com.ubuntu:"+strings.Repeat("a", 120))); err == nil {
		t.Error("readNodeID() accepted a name longer than 128 bytes")
	}

	if _, err = readNodeID(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("readNodeID(missing) error = %v, want ErrNotExist", err)
	}

	empty := filepath.Join(dir, "empty")

	err = os.WriteFile(empty, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = readNodeID(empty); !errors.Is(err, iscsi.ErrNoInitiatorName) {
		t.Errorf("readNodeID(empty) error = %v, want ErrNoInitiatorName", err)
	}
}

func TestListen_Invalid(t *testing.T) {
	t.Parallel()

	for _, endpoint := range []string{"", "unix://", "tcp://127.0.0.1:1", "/csi/csi.sock"} {
		if _, err := listen(t.Context(), endpoint); !errors.Is(err, errUsage) {
			t.Errorf("listen(%q) error = %v, want errUsage", endpoint, err)
		}
	}

	if _, err := listen(t.Context(), "unix://"+filepath.Join(t.TempDir(), "missing", "csi.sock")); err == nil {
		t.Error("listen() in a missing directory succeeded")
	}
}
