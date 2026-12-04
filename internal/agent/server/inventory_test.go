package server_test

import (
	"testing"

	"google.golang.org/grpc/codes"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/server"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver/fake"
)

func TestServer_ExpandVolume(t *testing.T) {
	t.Parallel()

	client := fake.New()
	c, _ := startServer(t, client, server.Config{})

	_, err := c.ExpandVolume(t.Context(), &agentv1.ExpandVolumeRequest{Name: volName, CapacityBytes: 2 * gib})
	wantCode(t, err, codes.NotFound)

	createVolume(t, c, client)

	resp, err := c.ExpandVolume(t.Context(), &agentv1.ExpandVolumeRequest{Name: volName, CapacityBytes: 2 * gib})
	if err != nil {
		t.Fatalf("ExpandVolume() error = %v", err)
	}

	if got := resp.GetVolume().GetCapacityBytes(); got != 2*gib {
		t.Errorf("CapacityBytes = %d, want %d", got, 2*gib)
	}

	_, err = c.ExpandVolume(t.Context(), &agentv1.ExpandVolumeRequest{Name: volName, CapacityBytes: 1 << 41})
	wantCode(t, err, codes.OutOfRange)

	_, err = c.ExpandVolume(t.Context(), &agentv1.ExpandVolumeRequest{Name: "Bad", CapacityBytes: gib})
	wantCode(t, err, codes.InvalidArgument)
}

func TestServer_ListVolumes(t *testing.T) {
	t.Parallel()

	client := fake.New()
	c, _ := startServer(t, client, server.Config{})
	createVolume(t, c, client)

	resp, err := c.ListVolumes(t.Context(), &agentv1.ListVolumesRequest{})
	if err != nil {
		t.Fatalf("ListVolumes() error = %v", err)
	}

	if len(resp.GetVolumes()) != 1 || resp.GetVolumes()[0].GetName() != volName {
		t.Errorf("ListVolumes() = %v, want %s", resp.GetVolumes(), volName)
	}

	client.SetError(fake.OpListTargets, errInjected)

	_, err = c.ListVolumes(t.Context(), &agentv1.ListVolumesRequest{})
	wantCode(t, err, codes.Internal)
}

func TestServer_GetCapacity(t *testing.T) {
	t.Parallel()

	client := fake.New()
	client.SetFreeSpace(10 * gib)
	c, _ := startServer(t, client, server.Config{})

	resp, err := c.GetCapacity(t.Context(), &agentv1.GetCapacityRequest{})
	if err != nil {
		t.Fatalf("GetCapacity() error = %v", err)
	}

	if resp.GetAvailableBytes() != 10*gib || resp.GetMaximumVolumeSizeBytes() != 1<<40 ||
		resp.GetMinimumVolumeSizeBytes() != 4<<20 {
		t.Errorf("GetCapacity() = %v", resp)
	}

	_, err = c.GetCapacity(t.Context(), &agentv1.GetCapacityRequest{Pool: "nope"})
	wantCode(t, err, codes.InvalidArgument)
}
