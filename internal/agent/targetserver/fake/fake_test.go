package fake_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

const (
	diskPath   = `D:\csi\pvc-1.vhdx`
	targetName = "pvc-1"
)

var errInjected = errors.New("injected")

func newDisk(t *testing.T, c *fake.Client) {
	t.Helper()

	_, err := c.NewVirtualDisk(t.Context(), targetserver.NewVirtualDiskOptions{
		Path:        diskPath,
		SizeBytes:   1 << 30,
		Description: "desc",
	})
	if err != nil {
		t.Fatalf("NewVirtualDisk() error = %v", err)
	}
}

func newTarget(t *testing.T, c *fake.Client) {
	t.Helper()

	if _, err := c.NewTarget(t.Context(), targetName, "desc"); err != nil {
		t.Fatalf("NewTarget() error = %v", err)
	}
}

func TestClient_GetPortals(t *testing.T) {
	t.Parallel()

	portals := []targetserver.Portal{{Address: "192.0.2.10", Port: 3260}}
	c := fake.New(portals...)

	got, err := c.GetPortals(t.Context())
	if err != nil {
		t.Fatalf("GetPortals() error = %v", err)
	}

	if diff := cmp.Diff(portals, got); diff != "" {
		t.Errorf("GetPortals() mismatch (-want +got):\n%s", diff)
	}
}

func TestClient_CheckPrerequisites(t *testing.T) {
	t.Parallel()

	c := fake.New()
	if err := c.CheckPrerequisites(t.Context()); err != nil {
		t.Fatalf("CheckPrerequisites() error = %v", err)
	}

	c.SetError(fake.OpCheckPrerequisites, targetserver.ErrPrerequisite)

	if err := c.CheckPrerequisites(t.Context()); !errors.Is(err, targetserver.ErrPrerequisite) {
		t.Errorf("CheckPrerequisites() error = %v, want ErrPrerequisite", err)
	}
}

func TestClient_NewVirtualDisk(t *testing.T) {
	t.Parallel()

	c := fake.New()

	got, err := c.NewVirtualDisk(t.Context(), targetserver.NewVirtualDiskOptions{
		Path:        diskPath,
		SizeBytes:   1 << 30,
		Description: "desc",
		Fixed:       true,
	})
	if err != nil {
		t.Fatalf("NewVirtualDisk() error = %v", err)
	}

	want := &targetserver.VirtualDisk{
		Path:        diskPath,
		SizeBytes:   1 << 30,
		Description: "desc",
		DiskType:    targetserver.DiskTypeFixed,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("NewVirtualDisk() mismatch (-want +got):\n%s", diff)
	}

	if !c.FileExists(diskPath) {
		t.Error("FileExists() = false after NewVirtualDisk")
	}

	_, err = c.NewVirtualDisk(t.Context(), targetserver.NewVirtualDiskOptions{Path: diskPath, SizeBytes: 1})
	if !errors.Is(err, targetserver.ErrAlreadyExists) {
		t.Errorf("second NewVirtualDisk() error = %v, want ErrAlreadyExists", err)
	}
}

func TestClient_NewVirtualDisk_ExistingFile(t *testing.T) {
	t.Parallel()

	c := fake.New()
	c.PutFile(diskPath)

	_, err := c.NewVirtualDisk(t.Context(), targetserver.NewVirtualDiskOptions{Path: diskPath, SizeBytes: 1})
	if !errors.Is(err, targetserver.ErrAlreadyExists) {
		t.Errorf("NewVirtualDisk() error = %v, want ErrAlreadyExists", err)
	}
}

func TestClient_GetVirtualDisk(t *testing.T) {
	t.Parallel()

	c := fake.New()

	if _, err := c.GetVirtualDisk(t.Context(), diskPath); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("GetVirtualDisk() error = %v, want ErrNotFound", err)
	}

	newDisk(t, c)

	// Windows paths are case-insensitive.
	got, err := c.GetVirtualDisk(t.Context(), `d:\CSI\PVC-1.VHDX`)
	if err != nil {
		t.Fatalf("GetVirtualDisk() error = %v", err)
	}

	if got.Path != diskPath {
		t.Errorf("Path = %q, want %q", got.Path, diskPath)
	}
}

func TestClient_RemoveVirtualDisk(t *testing.T) {
	t.Parallel()

	c := fake.New()

	if err := c.RemoveVirtualDisk(t.Context(), diskPath); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("RemoveVirtualDisk() error = %v, want ErrNotFound", err)
	}

	newDisk(t, c)

	if err := c.RemoveVirtualDisk(t.Context(), diskPath); err != nil {
		t.Fatalf("RemoveVirtualDisk() error = %v", err)
	}

	if _, err := c.GetVirtualDisk(t.Context(), diskPath); !errors.Is(err, targetserver.ErrNotFound) {
		t.Errorf("GetVirtualDisk() error = %v, want ErrNotFound", err)
	}

	if !c.FileExists(diskPath) {
		t.Error("FileExists() = false, want the file to remain like Remove-IscsiVirtualDisk")
	}
}

func TestClient_DeleteFile(t *testing.T) {
	t.Parallel()

	c := fake.New()
	c.PutFile(diskPath)

	for range 2 {
		if err := c.DeleteFile(t.Context(), diskPath); err != nil {
			t.Fatalf("DeleteFile() error = %v", err)
		}
	}

	if c.FileExists(diskPath) {
		t.Error("FileExists() = true after DeleteFile")
	}
}

func TestClient_NewTarget(t *testing.T) {
	t.Parallel()

	c := fake.New()

	got, err := c.NewTarget(t.Context(), targetName, "desc")
	if err != nil {
		t.Fatalf("NewTarget() error = %v", err)
	}

	want := &targetserver.Target{
		Name:        targetName,
		IQN:         "iqn.1991-05.com.microsoft:fake-pvc-1-target",
		Description: "desc",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("NewTarget() mismatch (-want +got):\n%s", diff)
	}

	_, err = c.NewTarget(t.Context(), "PVC-1", "desc")
	if !errors.Is(err, targetserver.ErrAlreadyExists) {
		t.Errorf("second NewTarget() error = %v, want ErrAlreadyExists", err)
	}
}

func TestClient_GetTarget(t *testing.T) {
	t.Parallel()

	c := fake.New()

	if _, err := c.GetTarget(t.Context(), targetName); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("GetTarget() error = %v, want ErrNotFound", err)
	}

	newTarget(t, c)
	c.SetConnected(targetName, true)

	got, err := c.GetTarget(t.Context(), targetName)
	if err != nil {
		t.Fatalf("GetTarget() error = %v", err)
	}

	if !got.Connected {
		t.Error("Connected = false after SetConnected(true)")
	}
}

func TestClient_SetTargetChap(t *testing.T) {
	t.Parallel()

	c := fake.New()
	auth := chap.Auth{
		Initiator: chap.Credential{Username: "node", Secret: "secret-aaaaaa"},
		Target:    chap.Credential{Username: "target", Secret: "secret-bbbbbb"},
	}

	if err := c.SetTargetChap(t.Context(), targetName, auth); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("SetTargetChap() error = %v, want ErrNotFound", err)
	}

	newTarget(t, c)

	for _, want := range []chap.Auth{auth, {}} {
		if err := c.SetTargetChap(t.Context(), targetName, want); err != nil {
			t.Fatalf("SetTargetChap() error = %v", err)
		}

		got, err := c.GetTarget(t.Context(), targetName)
		if err != nil {
			t.Fatalf("GetTarget() error = %v", err)
		}

		if got.ChapEnabled != want.Enabled() || got.ReverseChapEnabled != want.Mutual() {
			t.Errorf("GetTarget() CHAP = %v/%v, want %v/%v",
				got.ChapEnabled, got.ReverseChapEnabled, want.Enabled(), want.Mutual())
		}

		if diff := cmp.Diff(want, c.Chap(targetName)); diff != "" {
			t.Errorf("Chap() mismatch (-want +got):\n%s", diff)
		}
	}

	if err := c.RemoveTarget(t.Context(), targetName); err != nil {
		t.Fatalf("RemoveTarget() error = %v", err)
	}

	if diff := cmp.Diff(chap.Auth{}, c.Chap(targetName)); diff != "" {
		t.Errorf("Chap() after RemoveTarget() mismatch (-want +got):\n%s", diff)
	}
}

func TestClient_SetTargetInitiators(t *testing.T) {
	t.Parallel()

	c := fake.New()
	ids := []targetserver.InitiatorID{{Method: "IQN", Value: "iqn.2004-10.com.ubuntu:01:a"}}

	if err := c.SetTargetInitiators(t.Context(), targetName, ids); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("SetTargetInitiators() error = %v, want ErrNotFound", err)
	}

	newTarget(t, c)

	if err := c.SetTargetInitiators(t.Context(), targetName, ids); err != nil {
		t.Fatalf("SetTargetInitiators() error = %v", err)
	}

	got, err := c.GetTarget(t.Context(), targetName)
	if err != nil {
		t.Fatalf("GetTarget() error = %v", err)
	}

	if diff := cmp.Diff(ids, got.InitiatorIDs); diff != "" {
		t.Errorf("InitiatorIDs mismatch (-want +got):\n%s", diff)
	}

	// Mutating the returned value must not leak into the server state.
	got.InitiatorIDs[0].Value = "mutated"

	again, err := c.GetTarget(t.Context(), targetName)
	if err != nil {
		t.Fatalf("GetTarget() error = %v", err)
	}

	if diff := cmp.Diff(ids, again.InitiatorIDs); diff != "" {
		t.Errorf("InitiatorIDs changed through a returned value (-want +got):\n%s", diff)
	}
}

func TestClient_RemoveTarget(t *testing.T) {
	t.Parallel()

	c := fake.New()

	if err := c.RemoveTarget(t.Context(), targetName); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("RemoveTarget() error = %v, want ErrNotFound", err)
	}

	newTarget(t, c)

	if err := c.RemoveTarget(t.Context(), targetName); err != nil {
		t.Fatalf("RemoveTarget() error = %v", err)
	}

	if _, err := c.GetTarget(t.Context(), targetName); !errors.Is(err, targetserver.ErrNotFound) {
		t.Errorf("GetTarget() error = %v, want ErrNotFound", err)
	}
}

func TestClient_AddLUNMapping(t *testing.T) {
	t.Parallel()

	c := fake.New()

	if err := c.AddLUNMapping(t.Context(), targetName, diskPath, 0); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("AddLUNMapping() without target error = %v, want ErrNotFound", err)
	}

	newTarget(t, c)

	if err := c.AddLUNMapping(t.Context(), targetName, diskPath, 0); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("AddLUNMapping() without disk error = %v, want ErrNotFound", err)
	}

	newDisk(t, c)

	if err := c.AddLUNMapping(t.Context(), targetName, diskPath, 0); err != nil {
		t.Fatalf("AddLUNMapping() error = %v", err)
	}

	if err := c.AddLUNMapping(t.Context(), targetName, diskPath, 0); !errors.Is(err, targetserver.ErrAlreadyExists) {
		t.Errorf("second AddLUNMapping() error = %v, want ErrAlreadyExists", err)
	}

	got, err := c.GetTarget(t.Context(), targetName)
	if err != nil {
		t.Fatalf("GetTarget() error = %v", err)
	}

	want := []targetserver.LUNMapping{{Path: diskPath, LUN: 0}}
	if diff := cmp.Diff(want, got.LUNMappings); diff != "" {
		t.Errorf("LUNMappings mismatch (-want +got):\n%s", diff)
	}
}

func TestClient_RemoveLUNMapping(t *testing.T) {
	t.Parallel()

	c := fake.New()

	if err := c.RemoveLUNMapping(t.Context(), targetName, diskPath); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("RemoveLUNMapping() without target error = %v, want ErrNotFound", err)
	}

	newTarget(t, c)
	newDisk(t, c)

	if err := c.RemoveLUNMapping(t.Context(), targetName, diskPath); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("RemoveLUNMapping() without mapping error = %v, want ErrNotFound", err)
	}

	if err := c.AddLUNMapping(t.Context(), targetName, diskPath, 0); err != nil {
		t.Fatalf("AddLUNMapping() error = %v", err)
	}

	if err := c.RemoveLUNMapping(t.Context(), targetName, diskPath); err != nil {
		t.Fatalf("RemoveLUNMapping() error = %v", err)
	}
}

func TestClient_SetError(t *testing.T) {
	t.Parallel()

	c := fake.New()
	c.SetError(fake.OpNewTarget, errInjected)

	if _, err := c.NewTarget(t.Context(), targetName, ""); !errors.Is(err, errInjected) {
		t.Fatalf("NewTarget() error = %v, want injected error", err)
	}

	if _, err := c.GetTarget(t.Context(), targetName); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("a failed call must not change state: GetTarget() error = %v", err)
	}

	c.SetError(fake.OpNewTarget, nil)

	if _, err := c.NewTarget(t.Context(), targetName, ""); err != nil {
		t.Errorf("NewTarget() after reset error = %v", err)
	}
}

func TestClient_SetHook(t *testing.T) {
	t.Parallel()

	c := fake.New()

	var seen []fake.Op

	c.SetHook(func(_ context.Context, op fake.Op) error {
		seen = append(seen, op)
		if op == fake.OpRemoveTarget {
			return errInjected
		}

		return nil
	})

	newTarget(t, c)

	if err := c.RemoveTarget(t.Context(), targetName); !errors.Is(err, errInjected) {
		t.Fatalf("RemoveTarget() error = %v, want injected error", err)
	}

	want := []fake.Op{fake.OpNewTarget, fake.OpRemoveTarget}
	if diff := cmp.Diff(want, seen); diff != "" {
		t.Errorf("hook ops mismatch (-want +got):\n%s", diff)
	}

	if diff := cmp.Diff(want, c.Calls()); diff != "" {
		t.Errorf("Calls() mismatch (-want +got):\n%s", diff)
	}
}

func TestClient_CanceledContext(t *testing.T) {
	t.Parallel()

	c := fake.New()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := c.NewTarget(ctx, targetName, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("NewTarget() error = %v, want context.Canceled", err)
	}
}

func TestClient_ResizeVirtualDisk(t *testing.T) {
	t.Parallel()

	c := fake.New()

	if err := c.ResizeVirtualDisk(t.Context(), diskPath, 2<<30); !errors.Is(err, targetserver.ErrNotFound) {
		t.Fatalf("ResizeVirtualDisk() error = %v, want ErrNotFound", err)
	}

	newDisk(t, c)

	if err := c.ResizeVirtualDisk(t.Context(), diskPath, 2<<30); err != nil {
		t.Fatalf("ResizeVirtualDisk() error = %v", err)
	}

	d, err := c.GetVirtualDisk(t.Context(), diskPath)
	if err != nil {
		t.Fatalf("GetVirtualDisk() error = %v", err)
	}

	if d.SizeBytes != 2<<30 {
		t.Errorf("SizeBytes = %d, want %d", d.SizeBytes, 2<<30)
	}
}

func TestClient_ListVirtualDisks(t *testing.T) {
	t.Parallel()

	c := fake.New()

	got, err := c.ListVirtualDisks(t.Context())
	if err != nil || len(got) != 0 {
		t.Fatalf("ListVirtualDisks() = %v, %v, want empty", got, err)
	}

	newDisk(t, c)

	got, err = c.ListVirtualDisks(t.Context())
	if err != nil {
		t.Fatalf("ListVirtualDisks() error = %v", err)
	}

	if len(got) != 1 || got[0].Path != diskPath {
		t.Errorf("ListVirtualDisks() = %v, want %s", got, diskPath)
	}
}

func TestClient_ListTargets(t *testing.T) {
	t.Parallel()

	c := fake.New()
	newTarget(t, c)

	got, err := c.ListTargets(t.Context())
	if err != nil {
		t.Fatalf("ListTargets() error = %v", err)
	}

	if len(got) != 1 || got[0].Name != targetName {
		t.Errorf("ListTargets() = %v, want %s", got, targetName)
	}
}

func TestClient_GetFreeSpace(t *testing.T) {
	t.Parallel()

	c := fake.New()
	c.SetFreeSpace(5 << 30)

	got, err := c.GetFreeSpace(t.Context(), diskPath)
	if err != nil || got != 5<<30 {
		t.Errorf("GetFreeSpace() = %d, %v, want %d", got, err, 5<<30)
	}
}
