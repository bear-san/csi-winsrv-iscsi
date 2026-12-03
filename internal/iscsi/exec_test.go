//go:build !windows

package iscsi_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/iscsi"
)

// installIscsiadm puts a stub iscsiadm running script first in PATH.
func installIscsiadm(t *testing.T, script string) {
	t.Helper()

	dir := t.TempDir()

	err := os.WriteFile(filepath.Join(dir, "iscsiadm"), []byte("#!/bin/sh\n"+script+"\n"), 0o700)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

//nolint:paralleltest // Modifies PATH.
func TestExecRunner(t *testing.T) {
	installIscsiadm(t, `[ "$1" = "--mode" ] || exit 7; echo "no records found" >&2; exit 21`)

	r := iscsi.ExecRunner{}

	err := r.Run(t.Context(), "--mode", "node")

	var exitErr *iscsi.ExitError
	if !errors.As(err, &exitErr) || exitErr.Code != iscsi.ExitNoObjectsFound || exitErr.Output != "no records found\n" {
		t.Errorf("Run() error = %#v, want exit code 21 with its output", err)
	}

	installIscsiadm(t, "exit 0")

	if err = r.Run(t.Context(), "--mode", "session"); err != nil {
		t.Errorf("Run() error = %v", err)
	}
}

func TestExecRunner_HostRoot(t *testing.T) {
	t.Parallel()

	// chroot into a directory without iscsiadm fails before iscsiadm runs, whoever the test runs as.
	err := iscsi.ExecRunner{HostRoot: t.TempDir()}.Run(t.Context(), "--version")
	if err == nil {
		t.Error("Run() under an empty host root succeeded")
	}
}
