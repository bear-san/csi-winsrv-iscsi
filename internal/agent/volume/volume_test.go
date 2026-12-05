package volume_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

const (
	poolPath = `D:\csi`
	volName  = "pvc-1"
	csiName  = "pvc-1"
	volPath  = `D:\csi\pvc-1.vhdx`
	iqnA     = "iqn.2004-10.com.ubuntu:01:aaaa"
	iqnB     = "iqn.2004-10.com.ubuntu:01:bbbb"
	gib      = 1 << 30
	portal   = "192.0.2.10:3260"
	desc     = "csi-winsrv-iscsi/v1 name=pvc-1"
)

var errInjected = errors.New("injected")

func newManager(t *testing.T) (*volume.Manager, *fake.Client) {
	t.Helper()

	client := fake.New()

	m, err := volume.NewManager(client, volume.Config{
		Pools: []volume.Pool{
			{Name: "default", Path: poolPath},
			{Name: "ssd", Path: `E:\csi`},
		},
		Portals:          []string{portal},
		MaxCapacityBytes: 1 << 40,
	})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}

	return m, client
}

func createVolume(t *testing.T, m *volume.Manager) *volume.Volume {
	t.Helper()

	v, err := m.Create(t.Context(), volume.CreateRequest{Name: volName, CSIName: csiName, CapacityBytes: gib})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	return v
}

func TestNewManager(t *testing.T) {
	t.Parallel()

	valid := volume.Config{
		Pools:            []volume.Pool{{Name: "default", Path: poolPath}},
		Portals:          []string{portal},
		MaxCapacityBytes: gib,
	}

	tests := []struct {
		name   string
		mutate func(*volume.Config)
		ok     bool
	}{
		{name: "valid", mutate: func(*volume.Config) {}, ok: true},
		{name: "no pools", mutate: func(c *volume.Config) { c.Pools = nil }},
		{name: "invalid pool name", mutate: func(c *volume.Config) { c.Pools[0].Name = "Default" }},
		{name: "invalid pool path", mutate: func(c *volume.Config) { c.Pools[0].Path = `\\srv\share` }},
		{name: "duplicate pool", mutate: func(c *volume.Config) { c.Pools = append(c.Pools, c.Pools[0]) }},
		{name: "no portals", mutate: func(c *volume.Config) { c.Portals = nil }},
		{name: "tiny max capacity", mutate: func(c *volume.Config) { c.MaxCapacityBytes = 1 }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := valid
			cfg.Pools = append([]volume.Pool(nil), valid.Pools...)
			tt.mutate(&cfg)

			_, err := volume.NewManager(fake.New(), cfg)
			if (err == nil) != tt.ok {
				t.Fatalf("NewManager() error = %v, want ok = %v", err, tt.ok)
			}

			if err != nil && !errors.Is(err, volume.ErrInvalidArgument) {
				t.Errorf("error = %v, want ErrInvalidArgument", err)
			}
		})
	}
}

func TestManager_PoolsAndPortals(t *testing.T) {
	t.Parallel()

	m, _ := newManager(t)

	if got := m.Pools(); len(got) != 2 || got[0].Name != "default" {
		t.Errorf("Pools() = %v", got)
	}

	if diff := cmp.Diff([]string{portal}, m.Portals()); diff != "" {
		t.Errorf("Portals() mismatch (-want +got):\n%s", diff)
	}
}

func TestManager_Create(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	got := createVolume(t, m)

	want := &volume.Volume{
		Pool:          "default",
		Name:          volName,
		CSIName:       csiName,
		CapacityBytes: gib,
		DiskType:      targetserver.DiskTypeDynamic,
		TargetIQN:     "iqn.1991-05.com.microsoft:fake-pvc-1-target",
		Portals:       []string{portal},
		LUN:           0,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Create() mismatch (-want +got):\n%s", diff)
	}

	tgt, err := client.GetTarget(t.Context(), volName)
	if err != nil {
		t.Fatalf("GetTarget() error = %v", err)
	}

	if len(tgt.InitiatorIDs) != 0 {
		t.Errorf("new target allows %v, want no initiator", tgt.InitiatorIDs)
	}

	if tgt.Description != desc {
		t.Errorf("target description = %q, want %q", tgt.Description, desc)
	}
}

func TestManager_Create_Idempotent(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	first := createVolume(t, m)
	before := len(client.Calls())

	second := createVolume(t, m)

	if diff := cmp.Diff(first, second); diff != "" {
		t.Errorf("second Create() mismatch (-first +second):\n%s", diff)
	}

	for _, op := range client.Calls()[before:] {
		if op == fake.OpNewVirtualDisk || op == fake.OpNewTarget || op == fake.OpAddLUNMapping {
			t.Errorf("second Create() called %s", op)
		}
	}
}

func TestManager_Create_FixedAndPool(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	v, err := m.Create(t.Context(), volume.CreateRequest{
		Pool:          "ssd",
		Name:          volName,
		CSIName:       csiName,
		CapacityBytes: gib,
		DiskType:      targetserver.DiskTypeFixed,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if v.Pool != "ssd" || v.DiskType != targetserver.DiskTypeFixed {
		t.Errorf("Create() = pool %q type %q, want ssd Fixed", v.Pool, v.DiskType)
	}

	if !client.FileExists(`E:\csi\pvc-1.vhdx`) {
		t.Error("VHDX was not created in the ssd pool")
	}
}

func TestManager_Create_ResumesAfterFailure(t *testing.T) {
	t.Parallel()

	for _, op := range []fake.Op{fake.OpNewTarget, fake.OpAddLUNMapping} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()

			m, client := newManager(t)
			client.SetError(op, errInjected)

			_, err := m.Create(t.Context(), volume.CreateRequest{Name: volName, CSIName: csiName, CapacityBytes: gib})
			if !errors.Is(err, errInjected) {
				t.Fatalf("Create() error = %v, want injected error", err)
			}

			client.SetError(op, nil)
			createVolume(t, m)
		})
	}
}

func TestManager_Create_Conflicts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		setup func(t *testing.T, m *volume.Manager, c *fake.Client)
		req   volume.CreateRequest
	}{
		{
			name:  "different csi name",
			setup: func(t *testing.T, m *volume.Manager, _ *fake.Client) { t.Helper(); createVolume(t, m) },
			req:   volume.CreateRequest{Name: volName, CSIName: "other", CapacityBytes: gib},
		},
		{
			name:  "larger capacity",
			setup: func(t *testing.T, m *volume.Manager, _ *fake.Client) { t.Helper(); createVolume(t, m) },
			req:   volume.CreateRequest{Name: volName, CSIName: csiName, CapacityBytes: 2 * gib},
		},
		{
			name:  "different disk type",
			setup: func(t *testing.T, m *volume.Manager, _ *fake.Client) { t.Helper(); createVolume(t, m) },
			req: volume.CreateRequest{
				Name: volName, CSIName: csiName, CapacityBytes: gib, DiskType: targetserver.DiskTypeFixed,
			},
		},
		{
			name: "stray file",
			setup: func(t *testing.T, _ *volume.Manager, c *fake.Client) {
				t.Helper()
				c.PutFile(volPath)
			},
			req: volume.CreateRequest{Name: volName, CSIName: csiName, CapacityBytes: gib},
		},
		{
			name: "unmanaged target",
			setup: func(t *testing.T, _ *volume.Manager, c *fake.Client) {
				t.Helper()

				if _, err := c.NewTarget(t.Context(), volName, "created by an administrator"); err != nil {
					t.Fatal(err)
				}
			},
			req: volume.CreateRequest{Name: volName, CSIName: csiName, CapacityBytes: gib},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			m, client := newManager(t)
			tt.setup(t, m, client)

			if _, err := m.Create(t.Context(), tt.req); !errors.Is(err, volume.ErrAlreadyExists) {
				t.Errorf("Create() error = %v, want ErrAlreadyExists", err)
			}
		})
	}
}

func TestManager_Create_TargetMapsAnotherDisk(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	if _, err := m.Create(t.Context(), volume.CreateRequest{
		Pool: "ssd", Name: volName, CSIName: csiName, CapacityBytes: gib,
	}); err != nil {
		t.Fatalf("Create() in ssd error = %v", err)
	}

	_, err := m.Create(t.Context(), volume.CreateRequest{Name: volName, CSIName: csiName, CapacityBytes: gib})
	if !errors.Is(err, volume.ErrAlreadyExists) {
		t.Errorf("Create() in default error = %v, want ErrAlreadyExists", err)
	}

	_, err = client.GetTarget(t.Context(), volName)
	if err != nil {
		t.Errorf("the ssd volume's target must survive: %v", err)
	}
}

func TestManager_Create_InvalidRequests(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	tests := []struct {
		name    string
		req     volume.CreateRequest
		wantErr error
	}{
		{
			name:    "unknown pool",
			req:     volume.CreateRequest{Pool: "x", Name: volName, CSIName: csiName},
			wantErr: volume.ErrInvalidArgument,
		},
		{
			name:    "bad name",
			req:     volume.CreateRequest{Name: "PVC", CSIName: csiName},
			wantErr: volume.ErrInvalidArgument,
		},
		{name: "bad csi name", req: volume.CreateRequest{Name: volName}, wantErr: volume.ErrInvalidArgument},
		{
			name:    "too large",
			req:     volume.CreateRequest{Name: volName, CSIName: csiName, CapacityBytes: 1<<40 + 1},
			wantErr: volume.ErrOutOfRange,
		},
		{
			name:    "differencing",
			req:     volume.CreateRequest{Name: volName, CSIName: csiName, DiskType: targetserver.DiskTypeDifferencing},
			wantErr: volume.ErrInvalidArgument,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if _, err := m.Create(t.Context(), tt.req); !errors.Is(err, tt.wantErr) {
				t.Errorf("Create() error = %v, want %v", err, tt.wantErr)
			}
		})
	}

	if calls := client.Calls(); len(calls) != 0 {
		t.Errorf("invalid requests reached the target server: %v", calls)
	}
}

func TestManager_Get(t *testing.T) {
	t.Parallel()

	m, _ := newManager(t)

	if _, err := m.Get(t.Context(), "default", volName); !errors.Is(err, volume.ErrNotFound) {
		t.Fatalf("Get() before Create error = %v, want ErrNotFound", err)
	}

	created := createVolume(t, m)

	got, err := m.Get(t.Context(), "default", volName)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}

	if diff := cmp.Diff(created, got); diff != "" {
		t.Errorf("Get() mismatch (-want +got):\n%s", diff)
	}

	_, err = m.Get(t.Context(), "ssd", volName)
	if !errors.Is(err, volume.ErrNotFound) {
		t.Errorf("Get() in another pool error = %v, want ErrNotFound", err)
	}

	_, err = m.Get(t.Context(), "default", "Bad")
	if !errors.Is(err, volume.ErrInvalidArgument) {
		t.Errorf("Get() with bad name error = %v, want ErrInvalidArgument", err)
	}
}

func TestManager_Get_Partial(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	client.SetError(fake.OpAddLUNMapping, errInjected)

	if _, err := m.Create(t.Context(), volume.CreateRequest{Name: volName, CSIName: csiName}); err == nil {
		t.Fatal("Create() succeeded, want failure")
	}

	if _, err := m.Get(t.Context(), "", volName); !errors.Is(err, volume.ErrNotFound) {
		t.Errorf("Get() of a partial volume error = %v, want ErrNotFound", err)
	}
}

func TestManager_Get_Unmanaged(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	if _, err := client.NewTarget(t.Context(), volName, "manual"); err != nil {
		t.Fatal(err)
	}

	if _, err := m.Get(t.Context(), "", volName); !errors.Is(err, volume.ErrNotManaged) {
		t.Errorf("Get() error = %v, want ErrNotManaged", err)
	}
}

func TestManager_Delete(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	for range 2 {
		if err := m.Delete(t.Context(), "default", volName); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}
	}

	if _, err := client.GetTarget(t.Context(), volName); !errors.Is(err, targetserver.ErrNotFound) {
		t.Errorf("target remains: %v", err)
	}

	if _, err := client.GetVirtualDisk(t.Context(), volPath); !errors.Is(err, targetserver.ErrNotFound) {
		t.Errorf("virtual disk remains: %v", err)
	}

	if client.FileExists(volPath) {
		t.Error("VHDX file remains")
	}
}

func TestManager_Delete_ResumesAfterFailure(t *testing.T) {
	t.Parallel()

	for _, op := range []fake.Op{fake.OpRemoveTarget, fake.OpRemoveVirtualDisk, fake.OpDeleteFile} {
		t.Run(string(op), func(t *testing.T) {
			t.Parallel()

			m, client := newManager(t)
			createVolume(t, m)
			client.SetError(op, errInjected)

			if err := m.Delete(t.Context(), "", volName); !errors.Is(err, errInjected) {
				t.Fatalf("Delete() error = %v, want injected error", err)
			}

			client.SetError(op, nil)

			if err := m.Delete(t.Context(), "", volName); err != nil {
				t.Fatalf("retried Delete() error = %v", err)
			}

			if client.FileExists(volPath) {
				t.Error("VHDX file remains after retry")
			}
		})
	}
}

func TestManager_Delete_Connected(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)
	client.SetConnected(volName, true)

	if err := m.Delete(t.Context(), "", volName); !errors.Is(err, volume.ErrFailedPrecondition) {
		t.Fatalf("Delete() error = %v, want ErrFailedPrecondition", err)
	}

	if !client.FileExists(volPath) {
		t.Error("VHDX file was deleted while in use")
	}
}

func TestManager_Delete_Unmanaged(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	if _, err := client.NewTarget(t.Context(), volName, "manual"); err != nil {
		t.Fatal(err)
	}

	if err := m.Delete(t.Context(), "", volName); !errors.Is(err, volume.ErrNotManaged) {
		t.Errorf("Delete() error = %v, want ErrNotManaged", err)
	}

	if _, err := client.GetTarget(t.Context(), volName); err != nil {
		t.Errorf("unmanaged target was removed: %v", err)
	}
}

func TestManager_Delete_UnmanagedVirtualDisk(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	if _, err := client.NewVirtualDisk(t.Context(), targetserver.NewVirtualDiskOptions{
		Path: volPath, SizeBytes: gib, Description: "manual",
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.Delete(t.Context(), "", volName); !errors.Is(err, volume.ErrNotManaged) {
		t.Errorf("Delete() error = %v, want ErrNotManaged", err)
	}

	if !client.FileExists(volPath) {
		t.Error("unmanaged VHDX file was deleted")
	}
}

func TestManager_Delete_KeepsSameNameInOtherPool(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	if _, err := m.Create(t.Context(), volume.CreateRequest{
		Pool: "ssd", Name: volName, CSIName: csiName, CapacityBytes: gib,
	}); err != nil {
		t.Fatal(err)
	}

	if err := m.Delete(t.Context(), "default", volName); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}

	if _, err := m.Get(t.Context(), "ssd", volName); err != nil {
		t.Errorf("ssd volume was affected: %v", err)
	}

	if !client.FileExists(`E:\csi\pvc-1.vhdx`) {
		t.Error("ssd VHDX was deleted")
	}
}

func TestManager_AllowInitiator(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	for range 2 {
		v, err := m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqnA, Exclusive: true})
		if err != nil {
			t.Fatalf("AllowInitiator() error = %v", err)
		}

		if diff := cmp.Diff([]string{iqnA}, v.InitiatorIQNs); diff != "" {
			t.Errorf("InitiatorIQNs mismatch (-want +got):\n%s", diff)
		}
	}

	tgt, err := client.GetTarget(t.Context(), volName)
	if err != nil {
		t.Fatal(err)
	}

	want := []targetserver.InitiatorID{{Method: "IQN", Value: iqnA}}
	if diff := cmp.Diff(want, tgt.InitiatorIDs); diff != "" {
		t.Errorf("InitiatorIDs mismatch (-want +got):\n%s", diff)
	}
}

func TestManager_AllowInitiator_CaseInsensitive(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	if _, err := m.AllowInitiator(
		t.Context(),
		volume.AllowRequest{Name: volName, IQN: iqnA, Exclusive: true},
	); err != nil {
		t.Fatal(err)
	}

	before := len(client.Calls())

	if _, err := m.AllowInitiator(
		t.Context(),
		volume.AllowRequest{Name: volName, IQN: "IQN.2004-10.COM.UBUNTU:01:AAAA", Exclusive: true},
	); err != nil {
		t.Fatalf("AllowInitiator() error = %v", err)
	}

	for _, op := range client.Calls()[before:] {
		if op == fake.OpSetTargetInitiators {
			t.Error("AllowInitiator() rewrote the list for an equivalent IQN")
		}
	}
}

// The real target server reports the method as the enum name "Iqn".
func TestManager_InitiatorMethodAsReported(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	err := client.SetTargetInitiators(t.Context(), volName, []targetserver.InitiatorID{{Method: "Iqn", Value: iqnA}})
	if err != nil {
		t.Fatal(err)
	}

	before := len(client.Calls())

	v, err := m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqnA, Exclusive: true})
	if err != nil {
		t.Fatalf("AllowInitiator() error = %v", err)
	}

	if diff := cmp.Diff([]string{iqnA}, v.InitiatorIQNs); diff != "" {
		t.Errorf("InitiatorIQNs mismatch (-want +got):\n%s", diff)
	}

	for _, op := range client.Calls()[before:] {
		if op == fake.OpSetTargetInitiators {
			t.Error("AllowInitiator() rewrote the list for an already allowed IQN")
		}
	}

	err = m.DenyInitiator(t.Context(), "", volName, iqnA)
	if err != nil {
		t.Fatalf("DenyInitiator() error = %v", err)
	}

	tgt, err := client.GetTarget(t.Context(), volName)
	if err != nil {
		t.Fatal(err)
	}

	if len(tgt.InitiatorIDs) != 0 {
		t.Errorf("InitiatorIDs after DenyInitiator() = %v, want none", tgt.InitiatorIDs)
	}
}

func TestManager_AllowInitiator_Exclusive(t *testing.T) {
	t.Parallel()

	m, _ := newManager(t)
	createVolume(t, m)

	if _, err := m.AllowInitiator(
		t.Context(),
		volume.AllowRequest{Name: volName, IQN: iqnA, Exclusive: true},
	); err != nil {
		t.Fatal(err)
	}

	_, err := m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqnB, Exclusive: true})
	if !errors.Is(err, volume.ErrFailedPrecondition) {
		t.Fatalf("AllowInitiator() error = %v, want ErrFailedPrecondition", err)
	}

	v, err := m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqnB})
	if err != nil {
		t.Fatalf("non-exclusive AllowInitiator() error = %v", err)
	}

	if diff := cmp.Diff([]string{iqnA, iqnB}, v.InitiatorIQNs); diff != "" {
		t.Errorf("InitiatorIQNs mismatch (-want +got):\n%s", diff)
	}
}

func TestManager_AllowInitiator_Errors(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)

	_, err := m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqnA, Exclusive: true})
	if !errors.Is(err, volume.ErrNotFound) {
		t.Errorf("AllowInitiator() on missing volume error = %v, want ErrNotFound", err)
	}

	_, err = m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: "not-an-iqn", Exclusive: true})
	if !errors.Is(err, volume.ErrInvalidArgument) {
		t.Errorf("AllowInitiator() with bad IQN error = %v, want ErrInvalidArgument", err)
	}

	createVolume(t, m)
	client.SetError(fake.OpSetTargetInitiators, errInjected)

	_, err = m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqnA, Exclusive: true})
	if !errors.Is(err, errInjected) {
		t.Errorf("AllowInitiator() error = %v, want injected error", err)
	}
}

func chapAuth(mutual bool) chap.Auth {
	a := chap.Auth{Initiator: chap.Credential{Username: "node", Secret: "secret-aaaaaa"}}
	if mutual {
		a.Target = chap.Credential{Username: "target", Secret: "secret-bbbbbb"}
	}

	return a
}

func TestManager_AllowInitiator_Chap(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	steps := []struct {
		name string
		auth chap.Auth
		// wantSet is whether CHAP is written; disabled CHAP is written only to turn it off.
		wantSet bool
	}{
		{name: "no CHAP", auth: chap.Auth{}, wantSet: false},
		{name: "one-way", auth: chapAuth(false), wantSet: true},
		{name: "again, since the secret may have changed", auth: chapAuth(false), wantSet: true},
		{name: "mutual", auth: chapAuth(true), wantSet: true},
		{name: "turned off", auth: chap.Auth{}, wantSet: true},
		{name: "already off", auth: chap.Auth{}, wantSet: false},
	}

	for _, step := range steps {
		before := len(client.Calls())

		v, err := m.AllowInitiator(
			t.Context(),
			volume.AllowRequest{Name: volName, IQN: iqnA, Exclusive: true, Auth: step.auth},
		)
		if err != nil {
			t.Fatalf("%s: AllowInitiator() error = %v", step.name, err)
		}

		if v.ChapEnabled != step.auth.Enabled() || v.ReverseChapEnabled != step.auth.Mutual() {
			t.Errorf("%s: volume CHAP = %v/%v", step.name, v.ChapEnabled, v.ReverseChapEnabled)
		}

		if got := slices.Contains(client.Calls()[before:], fake.OpSetTargetChap); got != step.wantSet {
			t.Errorf("%s: SetTargetChap called = %v, want %v", step.name, got, step.wantSet)
		}

		if diff := cmp.Diff(step.auth, client.Chap(volName)); step.wantSet && diff != "" {
			t.Errorf("%s: target CHAP mismatch (-want +got):\n%s", step.name, diff)
		}

		got, err := m.Get(t.Context(), "", volName)
		if err != nil {
			t.Fatal(err)
		}

		if got.ChapEnabled != step.auth.Enabled() || got.ReverseChapEnabled != step.auth.Mutual() {
			t.Errorf("%s: Get() CHAP = %v/%v", step.name, got.ChapEnabled, got.ReverseChapEnabled)
		}
	}
}

// CHAP must be in place before the IQN is allowed, or the initiator could log in without it.
func TestManager_AllowInitiator_ChapBeforeInitiators(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	before := len(client.Calls())

	_, err := m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqnA, Auth: chapAuth(false)})
	if err != nil {
		t.Fatalf("AllowInitiator() error = %v", err)
	}

	calls := client.Calls()[before:]
	if slices.Index(calls, fake.OpSetTargetChap) > slices.Index(calls, fake.OpSetTargetInitiators) {
		t.Errorf("calls = %v, want SetTargetChap before SetTargetInitiators", calls)
	}

	client.SetError(fake.OpSetTargetChap, errInjected)

	_, err = m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqnB, Auth: chapAuth(false)})
	if !errors.Is(err, errInjected) {
		t.Fatalf("AllowInitiator() error = %v, want injected error", err)
	}

	v, err := m.Get(t.Context(), "", volName)
	if err != nil {
		t.Fatal(err)
	}

	if slices.Contains(v.InitiatorIQNs, iqnB) {
		t.Error("the IQN was allowed although setting CHAP failed")
	}
}

func TestManager_AllowInitiator_ChapRejected(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	if _, err := m.AllowInitiator(
		t.Context(),
		volume.AllowRequest{Name: volName, IQN: iqnA, Exclusive: true},
	); err != nil {
		t.Fatal(err)
	}

	tests := map[string]struct {
		req  volume.AllowRequest
		want error
	}{
		"invalid credentials": {
			req: volume.AllowRequest{Name: volName, IQN: iqnA, Auth: chap.Auth{
				Initiator: chap.Credential{Username: "node", Secret: "short"},
			}},
			want: volume.ErrInvalidArgument,
		},
		"another initiator": {
			req:  volume.AllowRequest{Name: volName, IQN: iqnB, Exclusive: true, Auth: chapAuth(false)},
			want: volume.ErrFailedPrecondition,
		},
	}

	for name, tt := range tests {
		before := len(client.Calls())

		_, err := m.AllowInitiator(t.Context(), tt.req)
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: AllowInitiator() error = %v, want %v", name, err, tt.want)
		}

		if slices.Contains(client.Calls()[before:], fake.OpSetTargetChap) {
			t.Errorf("%s: CHAP was changed for a rejected request", name)
		}
	}
}

func TestManager_DenyInitiator(t *testing.T) {
	t.Parallel()

	m, client := newManager(t)
	createVolume(t, m)

	for _, iqn := range []string{iqnA, iqnB} {
		if _, err := m.AllowInitiator(t.Context(), volume.AllowRequest{Name: volName, IQN: iqn}); err != nil {
			t.Fatal(err)
		}
	}

	for range 2 {
		if err := m.DenyInitiator(t.Context(), "", volName, "IQN.2004-10.COM.UBUNTU:01:AAAA"); err != nil {
			t.Fatalf("DenyInitiator() error = %v", err)
		}
	}

	v, err := m.Get(t.Context(), "", volName)
	if err != nil {
		t.Fatal(err)
	}

	if diff := cmp.Diff([]string{iqnB}, v.InitiatorIQNs); diff != "" {
		t.Errorf("InitiatorIQNs mismatch (-want +got):\n%s", diff)
	}

	client.SetError(fake.OpSetTargetInitiators, errInjected)

	err = m.DenyInitiator(t.Context(), "", volName, iqnB)
	if !errors.Is(err, errInjected) {
		t.Errorf("DenyInitiator() error = %v, want injected error", err)
	}
}

func TestManager_DenyInitiator_MissingVolume(t *testing.T) {
	t.Parallel()

	m, _ := newManager(t)

	if err := m.DenyInitiator(t.Context(), "", volName, iqnA); err != nil {
		t.Errorf("DenyInitiator() error = %v, want nil", err)
	}

	if err := m.DenyInitiator(t.Context(), "", volName, "bad"); !errors.Is(err, volume.ErrInvalidArgument) {
		t.Errorf("DenyInitiator() with bad IQN error = %v, want ErrInvalidArgument", err)
	}
}
