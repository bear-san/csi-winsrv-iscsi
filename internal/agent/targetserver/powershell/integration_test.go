//go:build integration && windows

package powershell_test

import (
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"golang.org/x/sys/windows"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/powershell"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

const (
	integrationName = "csi-integration-test"
	integrationDesc = "csi integration test"
	integrationSize = 64 << 20
)

// TestIntegration_Lifecycle runs against the real iSCSI Target Server on the host.
// Set CSI_WINSRV_ISCSI_TEST_DIR to a dedicated empty directory on an NTFS or ReFS volume.
func TestIntegration_Lifecycle(t *testing.T) {
	t.Parallel()

	dir := os.Getenv("CSI_WINSRV_ISCSI_TEST_DIR")
	if dir == "" {
		t.Skip("CSI_WINSRV_ISCSI_TEST_DIR is not set")
	}

	// The target server creates files as SYSTEM, so a non-elevated shell can create a volume
	// but cannot delete its VHDX; the agent itself runs as LocalSystem.
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Fatal("run the integration test from an elevated (administrator) shell")
	}

	c, err := powershell.New(powershell.ExecRunner{}, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}

	path := strings.TrimSuffix(dir, `\`) + `\` + integrationName + ".vhdx"

	t.Cleanup(func() {
		ctx := t.Context()
		_ = c.RemoveLUNMapping(ctx, integrationName, path)
		_ = c.RemoveTarget(ctx, integrationName)
		_ = c.RemoveVirtualDisk(ctx, path)
		_ = c.DeleteFile(ctx, path)
	})

	integrationPrerequisites(t, c)
	integrationCreate(t, c, path)
	integrationInitiators(t, c)
	integrationChap(t, c)
	integrationInventory(t, c, path, dir)
	integrationRemove(t, c, path)
}

func integrationPrerequisites(t *testing.T, c *powershell.Client) {
	t.Helper()

	err := c.CheckPrerequisites(t.Context())
	if err != nil {
		t.Fatalf("CheckPrerequisites() error = %v", err)
	}

	portals, err := c.GetPortals(t.Context())
	if err != nil || len(portals) == 0 {
		t.Fatalf("GetPortals() = %v, %v", portals, err)
	}
}

func integrationCreate(t *testing.T, c *powershell.Client, path string) {
	t.Helper()

	opts := targetserver.NewVirtualDiskOptions{Path: path, SizeBytes: integrationSize, Description: integrationDesc}

	disk, err := c.NewVirtualDisk(t.Context(), opts)
	if err != nil {
		t.Fatalf("NewVirtualDisk() error = %v", err)
	}

	if disk.DiskType != targetserver.DiskTypeDynamic || disk.SizeBytes != integrationSize {
		t.Errorf("NewVirtualDisk() = %+v", disk)
	}

	_, err = c.NewVirtualDisk(t.Context(), opts)
	if !errors.Is(err, targetserver.ErrAlreadyExists) {
		t.Errorf("second NewVirtualDisk() error = %v, want ErrAlreadyExists", err)
	}

	_, err = c.NewTarget(t.Context(), integrationName, integrationDesc)
	if err != nil {
		t.Fatalf("NewTarget() error = %v", err)
	}

	err = c.AddLUNMapping(t.Context(), integrationName, path, 0)
	if err != nil {
		t.Fatalf("AddLUNMapping() error = %v", err)
	}
}

// integrationInitiators verifies design doc V1: Set-IscsiServerTarget -InitiatorIds replaces the whole list.
func integrationInitiators(t *testing.T, c *powershell.Client) {
	t.Helper()

	steps := [][]targetserver.InitiatorID{
		{{Method: "IQN", Value: "iqn.2004-10.com.example:a"}},
		{{Method: "IQN", Value: "iqn.2004-10.com.example:b"}},
		nil,
	}

	for _, ids := range steps {
		err := c.SetTargetInitiators(t.Context(), integrationName, ids)
		if err != nil {
			t.Fatalf("SetTargetInitiators(%v) error = %v", ids, err)
		}

		target, err := c.GetTarget(t.Context(), integrationName)
		if err != nil {
			t.Fatalf("GetTarget() error = %v", err)
		}

		if diff := cmp.Diff(ids, target.InitiatorIDs, cmpEmpty(), cmpMethodFold()); diff != "" {
			t.Errorf("InitiatorIDs after setting %v (-want +got):\n%s", ids, diff)
		}

		if target.Description != integrationDesc || target.IQN == "" || len(target.LUNMappings) != 1 {
			t.Errorf("GetTarget() = %+v", target)
		}
	}
}

// integrationChap verifies design doc V17: the CHAP switches can be set and cleared and are read back.
func integrationChap(t *testing.T, c *powershell.Client) {
	t.Helper()

	steps := []chap.Auth{
		{Initiator: chap.Credential{Username: "csi-integration", Secret: "secret-aaaaaa"}},
		{
			Initiator: chap.Credential{Username: "csi-integration", Secret: "secret-aaaaaa"},
			Target:    chap.Credential{Username: "csi-integration-target", Secret: "secret-bbbbbb"},
		},
		{},
	}

	for _, auth := range steps {
		err := c.SetTargetChap(t.Context(), integrationName, auth)
		if err != nil {
			t.Fatalf("SetTargetChap(%v) error = %v", auth, err)
		}

		target, err := c.GetTarget(t.Context(), integrationName)
		if err != nil {
			t.Fatalf("GetTarget() error = %v", err)
		}

		if target.ChapEnabled != auth.Enabled() || target.ReverseChapEnabled != auth.Mutual() {
			t.Errorf("after SetTargetChap(%v): ChapEnabled = %v, ReverseChapEnabled = %v",
				auth, target.ChapEnabled, target.ReverseChapEnabled)
		}
	}
}

func integrationInventory(t *testing.T, c *powershell.Client, path, dir string) {
	t.Helper()

	const grown = 2 * integrationSize

	err := c.ResizeVirtualDisk(t.Context(), path, grown)
	if err != nil {
		t.Fatalf("ResizeVirtualDisk() error = %v", err)
	}

	disk, err := c.GetVirtualDisk(t.Context(), path)
	if err != nil || disk.SizeBytes != grown {
		t.Errorf("GetVirtualDisk() after resize = %+v, %v, want %d bytes", disk, err, grown)
	}

	disks, err := c.ListVirtualDisks(t.Context())
	if err != nil || !slices.ContainsFunc(disks, func(d targetserver.VirtualDisk) bool {
		return strings.EqualFold(d.Path, path)
	}) {
		t.Errorf("ListVirtualDisks() = %+v, %v, want %s", disks, err, path)
	}

	targets, err := c.ListTargets(t.Context())
	if err != nil || !slices.ContainsFunc(targets, func(tg targetserver.Target) bool {
		return strings.EqualFold(tg.Name, integrationName) && len(tg.LUNMappings) == 1
	}) {
		t.Errorf("ListTargets() = %+v, %v, want %s", targets, err, integrationName)
	}

	free, err := c.GetFreeSpace(t.Context(), dir)
	if err != nil || free == 0 {
		t.Errorf("GetFreeSpace() = %d, %v, want a positive size", free, err)
	}
}

func integrationRemove(t *testing.T, c *powershell.Client, path string) {
	t.Helper()

	err := c.RemoveLUNMapping(t.Context(), integrationName, path)
	if err != nil {
		t.Fatalf("RemoveLUNMapping() error = %v", err)
	}

	err = c.RemoveTarget(t.Context(), integrationName)
	if err != nil {
		t.Fatalf("RemoveTarget() error = %v", err)
	}

	_, err = c.GetTarget(t.Context(), integrationName)
	if !errors.Is(err, targetserver.ErrNotFound) {
		t.Errorf("GetTarget() after removal error = %v, want ErrNotFound", err)
	}

	err = c.RemoveVirtualDisk(t.Context(), path)
	if err != nil {
		t.Fatalf("RemoveVirtualDisk() error = %v", err)
	}

	_, err = os.Stat(path)
	if err != nil {
		t.Errorf("Remove-IscsiVirtualDisk was expected to keep the file: %v", err)
	}

	err = c.DeleteFile(t.Context(), path)
	if err != nil {
		t.Fatalf("DeleteFile() error = %v", err)
	}

	_, err = os.Stat(path)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("file remains after DeleteFile: %v", err)
	}
}

// cmpMethodFold ignores the case of Method because Get-IscsiServerTarget reports the enum name ("Iqn"),
// while Set-IscsiServerTarget accepts any case.
func cmpMethodFold() cmp.Option {
	return cmp.Comparer(func(x, y targetserver.InitiatorID) bool {
		return strings.EqualFold(x.Method, y.Method) && x.Value == y.Value
	})
}

func cmpEmpty() cmp.Option {
	return cmp.FilterValues(func(x, y []targetserver.InitiatorID) bool {
		return len(x) == 0 && len(y) == 0
	}, cmp.Ignore())
}
