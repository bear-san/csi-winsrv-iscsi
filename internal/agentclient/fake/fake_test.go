package fake_test

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient/fake"
)

const (
	iqnA = "iqn.2004-10.com.ubuntu:01:a"
	iqnB = "iqn.2004-10.com.ubuntu:01:b"
)

func create(t *testing.T, c *fake.Client) *agentv1.Volume {
	t.Helper()

	resp, err := c.CreateVolume(t.Context(), &agentv1.CreateVolumeRequest{
		Name: "pvc-1", CsiName: "pvc-1", CapacityBytes: 1<<30 + 1,
	})
	if err != nil {
		t.Fatalf("CreateVolume() error = %v", err)
	}

	return resp.GetVolume()
}

func TestClient_CreateVolume(t *testing.T) {
	t.Parallel()

	c := fake.New("default", "ssd")
	v := create(t, c)

	if v.GetPool() != "default" || v.GetCapacityBytes() != 1<<30+1<<20 ||
		v.GetVhdType() != agentv1.VhdType_VHD_TYPE_DYNAMIC || v.GetTargetIqn() == "" || len(v.GetPortals()) != 1 {
		t.Errorf("CreateVolume() = %v", v)
	}

	again := create(t, c)
	if again.GetTargetIqn() != v.GetTargetIqn() {
		t.Error("an identical CreateVolume() is not idempotent")
	}

	_, err := c.CreateVolume(
		t.Context(),
		&agentv1.CreateVolumeRequest{Name: "pvc-1", CsiName: "pvc-1", CapacityBytes: 2 << 30},
	)
	if status.Code(err) != codes.AlreadyExists {
		t.Errorf("CreateVolume() with a larger size error = %v, want AlreadyExists", err)
	}

	_, err = c.CreateVolume(t.Context(), &agentv1.CreateVolumeRequest{Pool: "hdd", Name: "pvc-2"})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("CreateVolume() in unknown pool error = %v, want InvalidArgument", err)
	}
}

func TestClient_GetVolume(t *testing.T) {
	t.Parallel()

	c := fake.New()
	create(t, c)

	resp, err := c.GetVolume(t.Context(), &agentv1.GetVolumeRequest{Pool: "default", Name: "pvc-1"})
	if err != nil || resp.GetVolume().GetName() != "pvc-1" {
		t.Errorf("GetVolume() = %v, %v", resp, err)
	}

	_, err = c.GetVolume(t.Context(), &agentv1.GetVolumeRequest{Pool: "default", Name: "pvc-2"})
	if status.Code(err) != codes.NotFound {
		t.Errorf("GetVolume(missing) error = %v, want NotFound", err)
	}
}

func TestClient_DeleteVolume(t *testing.T) {
	t.Parallel()

	c := fake.New()
	create(t, c)
	c.SetConnected("default", "pvc-1", true)

	req := &agentv1.DeleteVolumeRequest{Pool: "default", Name: "pvc-1"}

	if _, err := c.DeleteVolume(t.Context(), req); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("DeleteVolume(connected) error = %v, want FailedPrecondition", err)
	}

	c.SetConnected("default", "pvc-1", false)

	for range 2 {
		if _, err := c.DeleteVolume(t.Context(), req); err != nil {
			t.Errorf("DeleteVolume() error = %v", err)
		}
	}

	if c.Volume("default", "pvc-1") != nil {
		t.Error("volume remains after DeleteVolume()")
	}
}

func TestClient_Initiators(t *testing.T) {
	t.Parallel()

	c := fake.New()
	create(t, c)

	allow := func(iqn string, exclusive bool) error {
		_, err := c.AllowInitiator(t.Context(), &agentv1.AllowInitiatorRequest{
			Pool: "default", Name: "pvc-1", InitiatorIqn: iqn, Exclusive: exclusive,
		})

		return err
	}

	if err := allow(iqnA, true); err != nil {
		t.Fatal(err)
	}

	if err := allow(iqnA, true); err != nil {
		t.Errorf("repeated AllowInitiator() error = %v", err)
	}

	if err := allow(iqnB, true); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("exclusive AllowInitiator() error = %v, want FailedPrecondition", err)
	}

	if err := allow(iqnB, false); err != nil {
		t.Errorf("non-exclusive AllowInitiator() error = %v", err)
	}

	_, err := c.DenyInitiator(
		t.Context(),
		&agentv1.DenyInitiatorRequest{Pool: "default", Name: "pvc-1", InitiatorIqn: iqnA},
	)
	if err != nil {
		t.Fatal(err)
	}

	if diff := cmp.Diff([]string{iqnB}, c.Volume("default", "pvc-1").GetInitiatorIqns()); diff != "" {
		t.Errorf("InitiatorIqns mismatch (-want +got):\n%s", diff)
	}

	_, err = c.DenyInitiator(
		t.Context(),
		&agentv1.DenyInitiatorRequest{Pool: "default", Name: "pvc-9", InitiatorIqn: iqnA},
	)
	if err != nil {
		t.Errorf("DenyInitiator(missing volume) error = %v, want nil", err)
	}

	_, err = c.AllowInitiator(
		t.Context(),
		&agentv1.AllowInitiatorRequest{Pool: "default", Name: "pvc-9", InitiatorIqn: iqnA},
	)
	if status.Code(err) != codes.NotFound {
		t.Errorf("AllowInitiator(missing volume) error = %v, want NotFound", err)
	}
}

func TestClient_AllowInitiator_Chap(t *testing.T) {
	t.Parallel()

	creds := &agentv1.ChapCredentials{Username: "node", Secret: "secret-aaaaaa"}

	tests := map[string]struct {
		ignore             bool
		chap, reverse      *agentv1.ChapCredentials
		wantChap, wantRevC bool
	}{
		"none":         {},
		"one-way":      {chap: creds, wantChap: true},
		"mutual":       {chap: creds, reverse: creds, wantChap: true, wantRevC: true},
		"old agent":    {ignore: true, chap: creds, reverse: creds},
		"old, no CHAP": {ignore: true},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := fake.New()
			if tt.ignore {
				c.IgnoreChap()
			}

			create(t, c)

			resp, err := c.AllowInitiator(t.Context(), &agentv1.AllowInitiatorRequest{
				Pool: "default", Name: "pvc-1", InitiatorIqn: iqnA, Chap: tt.chap, ReverseChap: tt.reverse,
			})
			if err != nil {
				t.Fatalf("AllowInitiator() error = %v", err)
			}

			v := resp.GetVolume()
			if v.GetChapEnabled() != tt.wantChap || v.GetReverseChapEnabled() != tt.wantRevC {
				t.Errorf("AllowInitiator() CHAP = %v/%v, want %v/%v",
					v.GetChapEnabled(), v.GetReverseChapEnabled(), tt.wantChap, tt.wantRevC)
			}
		})
	}
}

func TestClient_SetError(t *testing.T) {
	t.Parallel()

	c := fake.New()
	injected := status.Error(codes.Unavailable, "down")
	c.SetError(fake.MethodGetInfo, injected)

	if _, err := c.GetInfo(t.Context(), &agentv1.GetInfoRequest{}); !errors.Is(err, injected) {
		t.Errorf("GetInfo() error = %v, want the injected error", err)
	}

	c.SetError(fake.MethodGetInfo, nil)

	resp, err := c.GetInfo(t.Context(), &agentv1.GetInfoRequest{})
	if err != nil || len(resp.GetPools()) != 1 {
		t.Errorf("GetInfo() = %v, %v", resp, err)
	}

	if diff := cmp.Diff([]fake.Method{fake.MethodGetInfo, fake.MethodGetInfo}, c.Calls()); diff != "" {
		t.Errorf("Calls() mismatch (-want +got):\n%s", diff)
	}
}

func TestClient_DefaultPool(t *testing.T) {
	t.Parallel()

	c := fake.New("default", "ssd")
	create(t, c)

	if _, err := c.GetVolume(t.Context(), &agentv1.GetVolumeRequest{Name: "pvc-1"}); err != nil {
		t.Errorf("GetVolume() without a pool error = %v, want the first pool to be used", err)
	}

	if _, err := c.GetVolume(
		t.Context(),
		&agentv1.GetVolumeRequest{Pool: "hdd", Name: "pvc-1"},
	); status.Code(
		err,
	) != codes.InvalidArgument {
		t.Errorf("GetVolume() in unknown pool error = %v, want InvalidArgument", err)
	}

	if _, err := c.DeleteVolume(
		t.Context(),
		&agentv1.DeleteVolumeRequest{Pool: "hdd", Name: "pvc-1"},
	); status.Code(
		err,
	) != codes.InvalidArgument {
		t.Errorf("DeleteVolume() in unknown pool error = %v, want InvalidArgument", err)
	}

	_, err := c.DenyInitiator(
		t.Context(),
		&agentv1.DenyInitiatorRequest{Pool: "hdd", Name: "pvc-1", InitiatorIqn: iqnA},
	)
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("DenyInitiator() in unknown pool error = %v, want InvalidArgument", err)
	}

	if _, err = c.DeleteVolume(t.Context(), &agentv1.DeleteVolumeRequest{Name: "pvc-1"}); err != nil {
		t.Fatal(err)
	}

	if c.Volume("default", "pvc-1") != nil {
		t.Error("DeleteVolume() without a pool did not use the first pool")
	}
}

func TestClient_ExpandVolume(t *testing.T) {
	t.Parallel()

	c := fake.New()
	create(t, c)

	resp, err := c.ExpandVolume(t.Context(), &agentv1.ExpandVolumeRequest{Name: "pvc-1", CapacityBytes: 2 << 30})
	if err != nil || resp.GetVolume().GetCapacityBytes() != 2<<30 {
		t.Fatalf("ExpandVolume() = %v, %v, want 2 GiB", resp, err)
	}

	resp, err = c.ExpandVolume(t.Context(), &agentv1.ExpandVolumeRequest{Name: "pvc-1", CapacityBytes: 1})
	if err != nil || resp.GetVolume().GetCapacityBytes() != 2<<30 {
		t.Errorf("ExpandVolume() to a smaller size = %v, %v, want unchanged", resp, err)
	}

	if again := create(t, c); again.GetCapacityBytes() != 2<<30 {
		t.Errorf("CreateVolume() after expansion = %v, want the expanded volume", again)
	}

	_, err = c.ExpandVolume(
		t.Context(),
		&agentv1.ExpandVolumeRequest{Name: "pvc-1", CapacityBytes: fake.MaxCapacity + 1},
	)
	if status.Code(err) != codes.OutOfRange {
		t.Errorf("ExpandVolume() above the maximum error = %v, want OutOfRange", err)
	}

	_, err = c.ExpandVolume(t.Context(), &agentv1.ExpandVolumeRequest{Name: "pvc-2", CapacityBytes: 1})
	if status.Code(err) != codes.NotFound {
		t.Errorf("ExpandVolume() of a missing volume error = %v, want NotFound", err)
	}
}

func TestClient_ListVolumes(t *testing.T) {
	t.Parallel()

	c := fake.New("default", "ssd")
	create(t, c)

	_, err := c.CreateVolume(t.Context(), &agentv1.CreateVolumeRequest{Pool: "ssd", Name: "pvc-0", CsiName: "pvc-0"})
	if err != nil {
		t.Fatal(err)
	}

	resp, err := c.ListVolumes(t.Context(), &agentv1.ListVolumesRequest{})
	if err != nil {
		t.Fatalf("ListVolumes() error = %v", err)
	}

	var got []string
	for _, v := range resp.GetVolumes() {
		got = append(got, v.GetPool()+"/"+v.GetName())
	}

	if diff := cmp.Diff([]string{"default/pvc-1", "ssd/pvc-0"}, got); diff != "" {
		t.Errorf("ListVolumes() mismatch (-want +got):\n%s", diff)
	}
}

func TestClient_GetCapacity(t *testing.T) {
	t.Parallel()

	c := fake.New()
	c.SetFreeBytes(10 << 30)

	resp, err := c.GetCapacity(t.Context(), &agentv1.GetCapacityRequest{})
	if err != nil || resp.GetAvailableBytes() != 10<<30 || resp.GetMaximumVolumeSizeBytes() != fake.MaxCapacity {
		t.Errorf("GetCapacity() = %v, %v", resp, err)
	}

	_, err = c.GetCapacity(t.Context(), &agentv1.GetCapacityRequest{Pool: "nope"})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("GetCapacity() of an unknown pool error = %v, want InvalidArgument", err)
	}
}
