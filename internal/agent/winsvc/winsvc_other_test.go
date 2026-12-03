//go:build !windows

package winsvc_test

import (
	"context"
	"errors"
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/winsvc"
)

func TestIsService(t *testing.T) {
	t.Parallel()

	ok, err := winsvc.IsService()
	if ok || err != nil {
		t.Errorf("IsService() = %v, %v, want false, nil", ok, err)
	}
}

func TestUnsupported(t *testing.T) {
	t.Parallel()

	run := func(context.Context) error { return nil }

	for name, err := range map[string]error{
		"Run":       winsvc.Run("agent", run),
		"Install":   winsvc.Install(winsvc.InstallOptions{Name: "agent"}),
		"Uninstall": winsvc.Uninstall("agent"),
	} {
		if !errors.Is(err, winsvc.ErrUnsupported) {
			t.Errorf("%s() error = %v, want ErrUnsupported", name, err)
		}
	}
}
