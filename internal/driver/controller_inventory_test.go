package driver_test

import (
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentfake "github.com/bear-san/csi-winsrv-iscsi/internal/agentclient/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/driver"
)

func expandRequest(required int64) *csi.ControllerExpandVolumeRequest {
	return &csi.ControllerExpandVolumeRequest{
		VolumeId:      volumeID,
		CapacityRange: &csi.CapacityRange{RequiredBytes: required},
	}
}

func TestController_ControllerExpandVolume(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)

	for range 2 {
		resp, err := c.ControllerExpandVolume(t.Context(), expandRequest(2*gib))
		if err != nil {
			t.Fatalf("ControllerExpandVolume() error = %v", err)
		}

		if resp.GetCapacityBytes() != 2*gib || !resp.GetNodeExpansionRequired() {
			t.Errorf("ControllerExpandVolume() = %v, want 2 GiB with node expansion", resp)
		}
	}

	if got := agent.Volume("default", volName).GetCapacityBytes(); got != 2*gib {
		t.Errorf("agent capacity = %d, want %d", got, 2*gib)
	}
}

func expandOf(id string, rng *csi.CapacityRange) *csi.ControllerExpandVolumeRequest {
	return &csi.ControllerExpandVolumeRequest{VolumeId: id, CapacityRange: rng}
}

func TestController_ControllerExpandVolume_Errors(t *testing.T) {
	t.Parallel()

	c, _ := newController(t)
	createVolume(t, c)

	badCapability := expandRequest(gib)
	badCapability.VolumeCapability = &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER},
	}

	oneGiB := &csi.CapacityRange{RequiredBytes: gib}

	tests := map[string]struct {
		req  *csi.ControllerExpandVolumeRequest
		want codes.Code
	}{
		"missing volume ID": {expandOf("", oneGiB), codes.InvalidArgument},
		"missing range":     {expandOf(volumeID, nil), codes.InvalidArgument},
		"bad capability":    {badCapability, codes.InvalidArgument},
		"limit below required": {
			expandOf(volumeID, &csi.CapacityRange{RequiredBytes: 2 * gib, LimitBytes: gib}),
			codes.InvalidArgument,
		},
		"malformed ID":    {expandOf("x", oneGiB), codes.NotFound},
		"unknown volume":  {expandOf("winsrv01/default/pvc-9", oneGiB), codes.NotFound},
		"unknown backend": {expandOf("other/default/pvc-1", oneGiB), codes.NotFound},
		"above agent max": {expandRequest(agentfake.MaxCapacity + gib), codes.OutOfRange},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := c.ControllerExpandVolume(t.Context(), tt.req)
			wantCode(t, err, tt.want)
		})
	}
}

func TestController_ControllerExpandVolume_AgentUnavailable(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)
	agent.SetError(agentfake.MethodExpandVolume, status.Error(codes.Unavailable, "down"))

	_, err := c.ControllerExpandVolume(t.Context(), expandRequest(2*gib))
	wantCode(t, err, codes.Unavailable)
}

func TestController_GetCapacity(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	agent.SetFreeBytes(50 * gib)

	resp, err := c.GetCapacity(t.Context(), &csi.GetCapacityRequest{
		VolumeCapabilities: []*csi.VolumeCapability{writer()},
		Parameters:         map[string]string{driver.ParamBackend: backend, driver.ParamPool: "ssd"},
	})
	if err != nil {
		t.Fatalf("GetCapacity() error = %v", err)
	}

	if resp.GetAvailableCapacity() != 50*gib || resp.GetMaximumVolumeSize().GetValue() != agentfake.MaxCapacity ||
		resp.GetMinimumVolumeSize().GetValue() != 4<<20 {
		t.Errorf("GetCapacity() = %v", resp)
	}
}

func TestController_GetCapacity_Zero(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	agent.SetFreeBytes(50 * gib)

	block := &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Block{Block: &csi.VolumeCapability_BlockVolume{}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER},
	}

	tests := map[string]*csi.GetCapacityRequest{
		"no parameters":          {},
		"unsupported capability": {VolumeCapabilities: []*csi.VolumeCapability{block}},
	}

	for name, req := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			resp, err := c.GetCapacity(t.Context(), req)
			if err != nil || resp.GetAvailableCapacity() != 0 {
				t.Errorf("GetCapacity() = %v, %v, want zero", resp, err)
			}
		})
	}
}

func TestController_GetCapacity_Errors(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	agent.SetError(agentfake.MethodGetCapacity, status.Error(codes.Unavailable, "down"))

	tests := map[string]struct {
		params map[string]string
		want   codes.Code
	}{
		"unknown parameter": {map[string]string{"foo": "bar"}, codes.InvalidArgument},
		"unknown backend":   {map[string]string{driver.ParamBackend: "other"}, codes.InvalidArgument},
		"agent unavailable": {map[string]string{driver.ParamBackend: backend}, codes.Unavailable},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := c.GetCapacity(t.Context(), &csi.GetCapacityRequest{Parameters: tt.params})
			wantCode(t, err, tt.want)
		})
	}
}

func createNamed(t *testing.T, c *driver.Controller, name string) string {
	t.Helper()

	req := createRequest()
	req.Name = name

	resp, err := c.CreateVolume(t.Context(), req)
	if err != nil {
		t.Fatalf("CreateVolume(%s) error = %v", name, err)
	}

	return resp.GetVolume().GetVolumeId()
}

func TestController_ListVolumes(t *testing.T) {
	t.Parallel()

	c, _ := newController(t)
	ids := []string{createNamed(t, c, "pvc-a"), createNamed(t, c, "pvc-b"), createNamed(t, c, "pvc-c")}

	_, err := c.ControllerPublishVolume(t.Context(), &csi.ControllerPublishVolumeRequest{
		VolumeId: ids[0], NodeId: nodeA, VolumeCapability: writer(),
	})
	if err != nil {
		t.Fatal(err)
	}

	var (
		got   []string
		token string
	)

	for {
		var resp *csi.ListVolumesResponse

		resp, err = c.ListVolumes(t.Context(), &csi.ListVolumesRequest{MaxEntries: 2, StartingToken: token})
		if err != nil {
			t.Fatalf("ListVolumes() error = %v", err)
		}

		for _, e := range resp.GetEntries() {
			got = append(got, e.GetVolume().GetVolumeId())

			if e.GetVolume().GetVolumeId() == ids[0] {
				if diff := cmp.Diff([]string{nodeA}, e.GetStatus().GetPublishedNodeIds()); diff != "" {
					t.Errorf("PublishedNodeIds mismatch (-want +got):\n%s", diff)
				}
			}
		}

		token = resp.GetNextToken()
		if token == "" {
			break
		}
	}

	if diff := cmp.Diff(ids, got); diff != "" {
		t.Errorf("ListVolumes() mismatch (-want +got):\n%s", diff)
	}
}

func TestController_ListVolumes_TokenOfDeletedVolume(t *testing.T) {
	t.Parallel()

	c, _ := newController(t)
	a := createNamed(t, c, "pvc-a")
	b := createNamed(t, c, "pvc-b")

	_, err := c.DeleteVolume(t.Context(), &csi.DeleteVolumeRequest{VolumeId: a})
	if err != nil {
		t.Fatal(err)
	}

	resp, err := c.ListVolumes(t.Context(), &csi.ListVolumesRequest{StartingToken: a})
	if err != nil {
		t.Fatalf("ListVolumes() error = %v", err)
	}

	if len(resp.GetEntries()) != 1 || resp.GetEntries()[0].GetVolume().GetVolumeId() != b {
		t.Errorf("ListVolumes() = %v, want only %s", resp.GetEntries(), b)
	}
}

func TestController_ListVolumes_Errors(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)

	_, err := c.ListVolumes(t.Context(), &csi.ListVolumesRequest{StartingToken: "invalid-token"})
	wantCode(t, err, codes.Aborted)

	_, err = c.ListVolumes(t.Context(), &csi.ListVolumesRequest{MaxEntries: -1})
	wantCode(t, err, codes.InvalidArgument)

	agent.SetError(agentfake.MethodListVolumes, status.Error(codes.Unavailable, "down"))

	_, err = c.ListVolumes(t.Context(), &csi.ListVolumesRequest{})
	wantCode(t, err, codes.Unavailable)
}
