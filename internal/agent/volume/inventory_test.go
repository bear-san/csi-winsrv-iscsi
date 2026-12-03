package volume_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
)

func TestManager_Expand(t *testing.T) {
	t.Parallel()

	m, _ := newManager(t)
	createVolume(t, m)

	v, err := m.Expand(t.Context(), "default", volName, 2*gib+1)
	if err != nil {
		t.Fatalf("Expand() error = %v", err)
	}

	const want = 2*gib + 1<<20
	if v.CapacityBytes != want {
		t.Errorf("CapacityBytes = %d, want %d (rounded up to MiB)", v.CapacityBytes, want)
	}

	got, err := m.Get(t.Context(), "default", volName)
	if err != nil || got.CapacityBytes != want {
		t.Errorf("Get() after Expand = %v, %v, want %d bytes", got, err, want)
	}
}

func TestManager_Expand_NoShrinkAndIdempotent(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	for _, size := range []int64{gib, gib / 2} {
		v, err := m.Expand(t.Context(), "", volName, size)
		if err != nil {
			t.Fatalf("Expand(%d) error = %v", size, err)
		}

		if v.CapacityBytes != gib {
			t.Errorf("Expand(%d) CapacityBytes = %d, want unchanged %d", size, v.CapacityBytes, gib)
		}
	}

	if slices.Contains(client.Calls(), fake.OpResizeVirtualDisk) {
		t.Error("Expand() resized a disk that was already large enough")
	}
}

func TestManager_Expand_Errors(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	if _, err := m.Expand(t.Context(), "", volName, 2*gib); !errors.Is(err, volume.ErrNotFound) {
		t.Errorf("Expand() of a missing volume error = %v, want ErrNotFound", err)
	}

	createVolume(t, m)

	if _, err := m.Expand(t.Context(), "", volName, 1<<41); !errors.Is(err, volume.ErrOutOfRange) {
		t.Errorf("Expand() above the maximum error = %v, want ErrOutOfRange", err)
	}

	if _, err := m.Expand(t.Context(), "", "Bad", gib); !errors.Is(err, volume.ErrInvalidArgument) {
		t.Errorf("Expand() with a bad name error = %v, want ErrInvalidArgument", err)
	}

	client.SetError(fake.OpResizeVirtualDisk, errInjected)

	if _, err := m.Expand(t.Context(), "", volName, 2*gib); !errors.Is(err, errInjected) {
		t.Errorf("Expand() error = %v, want the injected error", err)
	}

	client.SetError(fake.OpResizeVirtualDisk, nil)

	if _, err := m.Expand(t.Context(), "", volName, 2*gib); err != nil {
		t.Errorf("Expand() retry error = %v", err)
	}
}

func TestManager_List(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	got, err := m.List(t.Context())
	if err != nil || len(got) != 0 {
		t.Fatalf("List() = %v, %v, want empty", got, err)
	}

	created := createVolume(t, m)

	ssd, err := m.Create(t.Context(), volume.CreateRequest{Pool: "ssd", Name: "pvc-0", CSIName: "pvc-0"})
	if err != nil {
		t.Fatal(err)
	}

	// Leftovers that List must skip: a half-created volume, an unmanaged target, and a disk outside the pools.
	client.SetError(fake.OpAddLUNMapping, errInjected)

	if _, err = m.Create(t.Context(), volume.CreateRequest{Name: "pvc-2", CSIName: "pvc-2"}); err == nil {
		t.Fatal("Create() succeeded, want failure")
	}

	client.SetError(fake.OpAddLUNMapping, nil)
	addUnmanaged(t, client)

	got, err = m.List(t.Context())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}

	want := []volume.Volume{*created, *ssd}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("List() mismatch (-want +got):\n%s", diff)
	}
}

func addUnmanaged(t *testing.T, client *fake.Client) {
	t.Helper()

	ctx := t.Context()

	if _, err := client.NewTarget(ctx, "manual", "manual"); err != nil {
		t.Fatal(err)
	}

	other := `F:\other\pvc-3.vhdx`

	_, err := client.NewVirtualDisk(
		ctx,
		targetserver.NewVirtualDiskOptions{Path: other, SizeBytes: gib, Description: desc},
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = client.NewTarget(ctx, "pvc-3", desc); err != nil {
		t.Fatal(err)
	}

	if err = client.AddLUNMapping(ctx, "pvc-3", other, volume.LUN); err != nil {
		t.Fatal(err)
	}
}

func TestManager_List_Errors(t *testing.T) {
	t.Parallel()

	for _, op := range []fake.Op{fake.OpListTargets, fake.OpListVirtualDisks} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()

			m, client := newManager(t)
			client.SetError(op, errInjected)

			if _, err := m.List(t.Context()); !errors.Is(err, errInjected) {
				t.Errorf("List() error = %v, want the injected error", err)
			}
		})
	}
}

func TestManager_Capacity(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	client.SetFreeSpace(100 * gib)

	got, err := m.Capacity(t.Context(), "")
	if err != nil {
		t.Fatalf("Capacity() error = %v", err)
	}

	want := &volume.Capacity{AvailableBytes: 100 * gib, MaximumVolumeBytes: 1 << 40, MinimumVolumeBytes: 4 << 20}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Capacity() mismatch (-want +got):\n%s", diff)
	}

	if _, err = m.Capacity(t.Context(), "nope"); !errors.Is(err, volume.ErrInvalidArgument) {
		t.Errorf("Capacity() of an unknown pool error = %v, want ErrInvalidArgument", err)
	}

	client.SetError(fake.OpGetFreeSpace, errInjected)

	if _, err = m.Capacity(t.Context(), "ssd"); !errors.Is(err, errInjected) {
		t.Errorf("Capacity() error = %v, want the injected error", err)
	}
}
