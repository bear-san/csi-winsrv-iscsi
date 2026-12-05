package driver_test

import (
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/testing/protocmp"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient"
	agentfake "github.com/bear-san/csi-winsrv-iscsi/internal/agentclient/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
	"github.com/bear-san/csi-winsrv-iscsi/internal/driver"
)

const (
	backend  = "winsrv01"
	volName  = "pvc-1"
	volumeID = "winsrv01/default/pvc-1"
	nodeA    = "iqn.2004-10.com.ubuntu:01:a"
	nodeB    = "iqn.2004-10.com.ubuntu:01:b"
	gib      = 1 << 30
)

func newController(t *testing.T, portals ...string) (*driver.Controller, *agentfake.Client) {
	t.Helper()

	agent := agentfake.New("default", "ssd")
	set := agentclient.NewSet(map[string]agentclient.Agent{backend: {Client: agent, Portals: portals}})

	return driver.NewController(set), agent
}

func mountCapability(mode csi.VolumeCapability_AccessMode_Mode, fsType string) *csi.VolumeCapability {
	return &csi.VolumeCapability{
		AccessType: &csi.VolumeCapability_Mount{Mount: &csi.VolumeCapability_MountVolume{FsType: fsType}},
		AccessMode: &csi.VolumeCapability_AccessMode{Mode: mode},
	}
}

func writer() *csi.VolumeCapability {
	return mountCapability(csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER, "")
}

func createRequest() *csi.CreateVolumeRequest {
	return &csi.CreateVolumeRequest{
		Name:               volName,
		CapacityRange:      &csi.CapacityRange{RequiredBytes: gib},
		VolumeCapabilities: []*csi.VolumeCapability{writer()},
		Parameters:         map[string]string{driver.ParamBackend: backend},
	}
}

func createVolume(t *testing.T, c *driver.Controller) *csi.Volume {
	t.Helper()

	resp, err := c.CreateVolume(t.Context(), createRequest())
	if err != nil {
		t.Fatalf("CreateVolume() error = %v", err)
	}

	return resp.GetVolume()
}

func wantCode(t *testing.T, err error, code codes.Code) {
	t.Helper()

	if status.Code(err) != code {
		t.Errorf("error = %v, want code %s", err, code)
	}
}

func TestController_CreateVolume(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)

	for range 2 {
		got := createVolume(t, c)
		want := &csi.Volume{
			VolumeId:      volumeID,
			CapacityBytes: gib,
			VolumeContext: map[string]string{driver.ContextBackend: backend, driver.ContextPool: "default"},
		}

		if diff := cmp.Diff(want, got, protocmp.Transform()); diff != "" {
			t.Errorf("CreateVolume() mismatch (-want +got):\n%s", diff)
		}
	}

	if v := agent.Volume("default", volName); v.GetCsiName() != volName {
		t.Errorf("agent volume = %v", v)
	}
}

func TestController_CreateVolume_Parameters(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	req := createRequest()
	req.Name = "Sanity Volume"
	req.CapacityRange = nil
	req.Parameters = map[string]string{
		driver.ParamBackend:                         backend,
		driver.ParamPool:                            "ssd",
		driver.ParamVhdType:                         "fixed",
		"csi.storage.k8s.io/pvc/name":               "data",
		"csi.storage.k8s.io/provisioner-secret-ref": "ignored",
	}

	resp, err := c.CreateVolume(t.Context(), req)
	if err != nil {
		t.Fatalf("CreateVolume() error = %v", err)
	}

	v := resp.GetVolume()
	if v.GetCapacityBytes() != gib || v.GetVolumeContext()[driver.ContextPool] != "ssd" {
		t.Errorf("CreateVolume() = %v, want the 1 GiB default in pool ssd", v)
	}

	id := v.GetVolumeId()
	name := id[len("winsrv01/ssd/"):]

	if got := agent.Volume(
		"ssd",
		name,
	); got.GetVhdType() != agentv1.VhdType_VHD_TYPE_FIXED ||
		got.GetCsiName() != req.GetName() {
		t.Errorf("agent volume = %v", got)
	}
}

func TestController_CreateVolume_Existing(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*csi.CreateVolumeRequest)
		want   codes.Code
	}{
		{name: "range covers existing", mutate: func(r *csi.CreateVolumeRequest) {
			r.CapacityRange = &csi.CapacityRange{RequiredBytes: gib / 2, LimitBytes: 2 * gib}
		}, want: codes.OK},
		{name: "larger", mutate: func(r *csi.CreateVolumeRequest) {
			r.CapacityRange = &csi.CapacityRange{RequiredBytes: 2 * gib}
		}, want: codes.AlreadyExists},
		{name: "below limit", mutate: func(r *csi.CreateVolumeRequest) {
			r.CapacityRange = &csi.CapacityRange{LimitBytes: gib / 2}
		}, want: codes.AlreadyExists},
		{name: "other vhd type", mutate: func(r *csi.CreateVolumeRequest) {
			r.Parameters[driver.ParamVhdType] = "fixed"
		}, want: codes.AlreadyExists},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c, _ := newController(t)
			createVolume(t, c)

			req := createRequest()
			tt.mutate(req)

			_, err := c.CreateVolume(t.Context(), req)
			wantCode(t, err, tt.want)
		})
	}
}

func TestController_CreateVolume_NameCollision(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)

	_, err := agent.CreateVolume(
		t.Context(),
		&agentv1.CreateVolumeRequest{Name: volName, CsiName: "other", CapacityBytes: gib},
	)
	if err != nil {
		t.Fatal(err)
	}

	_, err = c.CreateVolume(t.Context(), createRequest())
	wantCode(t, err, codes.AlreadyExists)
}

func TestController_CreateVolume_Invalid(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		mutate func(*csi.CreateVolumeRequest)
		want   codes.Code
	}{
		"no name": {mutate: func(r *csi.CreateVolumeRequest) { r.Name = "" }, want: codes.InvalidArgument},
		"no capabilities": {
			mutate: func(r *csi.CreateVolumeRequest) { r.VolumeCapabilities = nil },
			want:   codes.InvalidArgument,
		},
		"multi node": {mutate: func(r *csi.CreateVolumeRequest) {
			r.VolumeCapabilities = []*csi.VolumeCapability{
				mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_MULTI_WRITER, ""),
			}
		}, want: codes.InvalidArgument},
		"content source": {mutate: func(r *csi.CreateVolumeRequest) {
			r.VolumeContentSource = &csi.VolumeContentSource{}
		}, want: codes.InvalidArgument},
		"no backend": {mutate: func(r *csi.CreateVolumeRequest) {
			r.Parameters = nil
		}, want: codes.InvalidArgument},
		"unknown backend": {mutate: func(r *csi.CreateVolumeRequest) {
			r.Parameters[driver.ParamBackend] = "winsrv02"
		}, want: codes.InvalidArgument},
		"unknown pool on agent": {mutate: func(r *csi.CreateVolumeRequest) {
			r.Parameters[driver.ParamPool] = "hdd"
		}, want: codes.InvalidArgument},
		"limit below minimum": {mutate: func(r *csi.CreateVolumeRequest) {
			r.CapacityRange = &csi.CapacityRange{LimitBytes: 1}
		}, want: codes.OutOfRange},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, _ := newController(t)
			req := createRequest()
			tt.mutate(req)

			_, err := c.CreateVolume(t.Context(), req)
			wantCode(t, err, tt.want)
		})
	}
}

func TestController_CreateVolume_AgentErrors(t *testing.T) {
	t.Parallel()

	for _, m := range []agentfake.Method{agentfake.MethodGetVolume, agentfake.MethodCreateVolume} {
		t.Run(string(m), func(t *testing.T) {
			t.Parallel()

			c, agent := newController(t)
			agent.SetError(m, status.Error(codes.Unavailable, "connection refused"))

			_, err := c.CreateVolume(t.Context(), createRequest())
			wantCode(t, err, codes.Unavailable)
		})
	}
}

func TestController_DeleteVolume(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)

	for _, id := range []string{volumeID, volumeID, "reallyfakevolumeid"} {
		_, err := c.DeleteVolume(t.Context(), &csi.DeleteVolumeRequest{VolumeId: id})
		if err != nil {
			t.Errorf("DeleteVolume(%q) error = %v", id, err)
		}
	}

	if agent.Volume("default", volName) != nil {
		t.Error("volume remains after DeleteVolume()")
	}
}

func TestController_DeleteVolume_Errors(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)

	_, err := c.DeleteVolume(t.Context(), &csi.DeleteVolumeRequest{})
	wantCode(t, err, codes.InvalidArgument)

	_, err = c.DeleteVolume(t.Context(), &csi.DeleteVolumeRequest{VolumeId: "winsrv02/default/pvc-1"})
	wantCode(t, err, codes.FailedPrecondition)

	agent.SetConnected("default", volName, true)

	_, err = c.DeleteVolume(t.Context(), &csi.DeleteVolumeRequest{VolumeId: volumeID})
	wantCode(t, err, codes.FailedPrecondition)
}

func publishRequest(node string) *csi.ControllerPublishVolumeRequest {
	return &csi.ControllerPublishVolumeRequest{VolumeId: volumeID, NodeId: node, VolumeCapability: writer()}
}

func TestController_ControllerPublishVolume(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)

	for range 2 {
		resp, err := c.ControllerPublishVolume(t.Context(), publishRequest(nodeA))
		if err != nil {
			t.Fatalf("ControllerPublishVolume() error = %v", err)
		}

		want := map[string]string{
			driver.PublishTargetIQN: "iqn.1991-05.com.microsoft:fake-pvc-1-target",
			driver.PublishPortals:   "192.0.2.10:3260",
			driver.PublishLUN:       "0",
		}
		if diff := cmp.Diff(want, resp.GetPublishContext()); diff != "" {
			t.Errorf("PublishContext mismatch (-want +got):\n%s", diff)
		}
	}

	if diff := cmp.Diff([]string{nodeA}, agent.Volume("default", volName).GetInitiatorIqns()); diff != "" {
		t.Errorf("allowed initiators mismatch (-want +got):\n%s", diff)
	}

	_, err := c.ControllerPublishVolume(t.Context(), publishRequest(nodeB))
	wantCode(t, err, codes.FailedPrecondition)
}

func TestController_ControllerPublishVolume_PortalOverride(t *testing.T) {
	t.Parallel()

	c, _ := newController(t, "198.51.100.1:3260", "198.51.100.2:3260")
	createVolume(t, c)

	resp, err := c.ControllerPublishVolume(t.Context(), publishRequest(nodeA))
	if err != nil {
		t.Fatal(err)
	}

	if got := resp.GetPublishContext()[driver.PublishPortals]; got != "198.51.100.1:3260,198.51.100.2:3260" {
		t.Errorf("portals = %q, want the configured override", got)
	}
}

func chapSecrets(mutual bool) map[string]string {
	s := map[string]string{chap.KeyUsername: "node", chap.KeyPassword: "secret-aaaaaa", "unrelated": "x"}
	if mutual {
		s[chap.KeyUsernameIn] = "target"
		s[chap.KeyPasswordIn] = "secret-bbbbbb"
	}

	return s
}

func TestController_ControllerPublishVolume_Chap(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)

	steps := []struct {
		name              string
		secrets           map[string]string
		wantChap, wantRev bool
	}{
		{name: "one-way", secrets: chapSecrets(false), wantChap: true},
		{name: "mutual", secrets: chapSecrets(true), wantChap: true, wantRev: true},
		{name: "none", secrets: nil},
	}

	for _, step := range steps {
		req := publishRequest(nodeA)
		req.Secrets = step.secrets

		if _, err := c.ControllerPublishVolume(t.Context(), req); err != nil {
			t.Fatalf("%s: ControllerPublishVolume() error = %v", step.name, err)
		}

		v := agent.Volume("default", volName)
		if v.GetChapEnabled() != step.wantChap || v.GetReverseChapEnabled() != step.wantRev {
			t.Errorf("%s: target CHAP = %v/%v, want %v/%v",
				step.name, v.GetChapEnabled(), v.GetReverseChapEnabled(), step.wantChap, step.wantRev)
		}
	}
}

func TestController_ControllerPublishVolume_ChapErrors(t *testing.T) {
	t.Parallel()

	t.Run("invalid secrets", func(t *testing.T) {
		t.Parallel()

		c, agent := newController(t)
		createVolume(t, c)

		req := publishRequest(nodeA)
		req.Secrets = map[string]string{chap.KeyUsername: "node", chap.KeyPassword: "short"}

		_, err := c.ControllerPublishVolume(t.Context(), req)
		wantCode(t, err, codes.InvalidArgument)

		if got := agent.Volume("default", volName).GetInitiatorIqns(); len(got) != 0 {
			t.Errorf("allowed initiators = %v, want none after a rejected request", got)
		}
	})

	t.Run("agent without CHAP", func(t *testing.T) {
		t.Parallel()

		c, agent := newController(t)
		agent.IgnoreChap()
		createVolume(t, c)

		req := publishRequest(nodeA)
		req.Secrets = chapSecrets(false)

		_, err := c.ControllerPublishVolume(t.Context(), req)
		wantCode(t, err, codes.FailedPrecondition)

		if _, err = c.ControllerPublishVolume(t.Context(), publishRequest(nodeA)); err != nil {
			t.Errorf("ControllerPublishVolume() without CHAP error = %v", err)
		}
	})
}

func TestController_ControllerPublishVolume_Invalid(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		req  *csi.ControllerPublishVolumeRequest
		want codes.Code
	}{
		"no volume ID": {
			req:  &csi.ControllerPublishVolumeRequest{NodeId: nodeA, VolumeCapability: writer()},
			want: codes.InvalidArgument,
		},
		"no node ID": {
			req:  &csi.ControllerPublishVolumeRequest{VolumeId: volumeID, VolumeCapability: writer()},
			want: codes.InvalidArgument,
		},
		"no capability": {
			req:  &csi.ControllerPublishVolumeRequest{VolumeId: volumeID, NodeId: nodeA},
			want: codes.InvalidArgument,
		},
		"malformed ID": {
			req:  &csi.ControllerPublishVolumeRequest{VolumeId: "x", NodeId: nodeA, VolumeCapability: writer()},
			want: codes.NotFound,
		},
		"unknown backend": {
			req: &csi.ControllerPublishVolumeRequest{
				VolumeId:         "winsrv02/default/pvc-1",
				NodeId:           nodeA,
				VolumeCapability: writer(),
			},
			want: codes.NotFound,
		},
		"missing volume": {
			req: &csi.ControllerPublishVolumeRequest{
				VolumeId:         "winsrv01/default/pvc-9",
				NodeId:           nodeA,
				VolumeCapability: writer(),
			},
			want: codes.NotFound,
		},
		"node not IQN": {req: publishRequest("some-fake-node-id"), want: codes.NotFound},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, _ := newController(t)
			createVolume(t, c)

			_, err := c.ControllerPublishVolume(t.Context(), tt.req)
			wantCode(t, err, tt.want)
		})
	}
}

func TestController_ControllerUnpublishVolume(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)

	if _, err := c.ControllerPublishVolume(t.Context(), publishRequest(nodeA)); err != nil {
		t.Fatal(err)
	}

	requests := []*csi.ControllerUnpublishVolumeRequest{
		{VolumeId: volumeID, NodeId: nodeA},
		{VolumeId: volumeID, NodeId: nodeA},
		{VolumeId: volumeID, NodeId: "not-an-iqn"},
		{VolumeId: "reallyfakevolumeid", NodeId: nodeA},
		{VolumeId: "winsrv01/default/pvc-9"},
	}

	for _, req := range requests {
		if _, err := c.ControllerUnpublishVolume(t.Context(), req); err != nil {
			t.Errorf("ControllerUnpublishVolume(%v) error = %v", req, err)
		}
	}

	if got := agent.Volume("default", volName).GetInitiatorIqns(); len(got) != 0 {
		t.Errorf("allowed initiators = %v, want none", got)
	}
}

func TestController_ControllerUnpublishVolume_AllNodes(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)

	for _, n := range []string{nodeA, nodeB} {
		_, err := agent.AllowInitiator(
			t.Context(),
			&agentv1.AllowInitiatorRequest{Pool: "default", Name: volName, InitiatorIqn: n},
		)
		if err != nil {
			t.Fatal(err)
		}
	}

	_, err := c.ControllerUnpublishVolume(t.Context(), &csi.ControllerUnpublishVolumeRequest{VolumeId: volumeID})
	if err != nil {
		t.Fatalf("ControllerUnpublishVolume() error = %v", err)
	}

	if got := agent.Volume("default", volName).GetInitiatorIqns(); len(got) != 0 {
		t.Errorf("allowed initiators = %v, want none", got)
	}
}

func TestController_ControllerUnpublishVolume_Errors(t *testing.T) {
	t.Parallel()

	c, agent := newController(t)
	createVolume(t, c)

	_, err := c.ControllerUnpublishVolume(t.Context(), &csi.ControllerUnpublishVolumeRequest{})
	wantCode(t, err, codes.InvalidArgument)

	_, err = c.ControllerUnpublishVolume(
		t.Context(),
		&csi.ControllerUnpublishVolumeRequest{VolumeId: "winsrv02/default/pvc-1"},
	)
	wantCode(t, err, codes.FailedPrecondition)

	agent.SetError(agentfake.MethodDenyInitiator, status.Error(codes.Unavailable, "down"))

	_, err = c.ControllerUnpublishVolume(
		t.Context(),
		&csi.ControllerUnpublishVolumeRequest{VolumeId: volumeID, NodeId: nodeA},
	)
	wantCode(t, err, codes.Unavailable)

	agent.SetError(agentfake.MethodGetVolume, status.Error(codes.Unavailable, "down"))

	_, err = c.ControllerUnpublishVolume(t.Context(), &csi.ControllerUnpublishVolumeRequest{VolumeId: volumeID})
	wantCode(t, err, codes.Unavailable)
}

func TestController_ValidateVolumeCapabilities(t *testing.T) {
	t.Parallel()

	c, _ := newController(t)
	createVolume(t, c)

	tests := map[string]struct {
		caps      []*csi.VolumeCapability
		params    map[string]string
		confirmed bool
	}{
		"writer": {caps: []*csi.VolumeCapability{writer()}, confirmed: true},
		"reader xfs": {caps: []*csi.VolumeCapability{
			mountCapability(csi.VolumeCapability_AccessMode_SINGLE_NODE_READER_ONLY, "xfs"),
		}, confirmed: true},
		"with parameters": {
			caps: []*csi.VolumeCapability{
				writer(),
			},
			params:    map[string]string{driver.ParamBackend: backend},
			confirmed: true,
		},
		"multi node": {caps: []*csi.VolumeCapability{
			mountCapability(csi.VolumeCapability_AccessMode_MULTI_NODE_READER_ONLY, ""),
		}},
		"btrfs": {
			caps: []*csi.VolumeCapability{mountCapability(csi.VolumeCapability_AccessMode_SINGLE_NODE_WRITER, "btrfs")},
		},
		"bad parameter": {caps: []*csi.VolumeCapability{writer()}, params: map[string]string{"color": "blue"}},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			resp, err := c.ValidateVolumeCapabilities(t.Context(), &csi.ValidateVolumeCapabilitiesRequest{
				VolumeId: volumeID, VolumeCapabilities: tt.caps, Parameters: tt.params,
			})
			if err != nil {
				t.Fatalf("ValidateVolumeCapabilities() error = %v", err)
			}

			if (resp.GetConfirmed() != nil) != tt.confirmed || (!tt.confirmed && resp.GetMessage() == "") {
				t.Errorf("ValidateVolumeCapabilities() = %v, want confirmed = %v", resp, tt.confirmed)
			}
		})
	}
}

func TestController_ValidateVolumeCapabilities_Errors(t *testing.T) {
	t.Parallel()

	c, _ := newController(t)

	tests := map[string]struct {
		req  *csi.ValidateVolumeCapabilitiesRequest
		want codes.Code
	}{
		"no volume ID": {
			req:  &csi.ValidateVolumeCapabilitiesRequest{VolumeCapabilities: []*csi.VolumeCapability{writer()}},
			want: codes.InvalidArgument,
		},
		"no capabilities": {
			req:  &csi.ValidateVolumeCapabilitiesRequest{VolumeId: volumeID},
			want: codes.InvalidArgument,
		},
		"missing volume": {
			req: &csi.ValidateVolumeCapabilitiesRequest{
				VolumeId:           volumeID,
				VolumeCapabilities: []*csi.VolumeCapability{writer()},
			},
			want: codes.NotFound,
		},
		"malformed ID": {
			req: &csi.ValidateVolumeCapabilitiesRequest{
				VolumeId:           "x",
				VolumeCapabilities: []*csi.VolumeCapability{writer()},
			},
			want: codes.NotFound,
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := c.ValidateVolumeCapabilities(t.Context(), tt.req)
			wantCode(t, err, tt.want)
		})
	}
}

func TestController_ControllerGetCapabilities(t *testing.T) {
	t.Parallel()

	c, _ := newController(t)

	resp, err := c.ControllerGetCapabilities(t.Context(), &csi.ControllerGetCapabilitiesRequest{})
	if err != nil {
		t.Fatal(err)
	}

	var got []csi.ControllerServiceCapability_RPC_Type
	for _, c := range resp.GetCapabilities() {
		got = append(got, c.GetRpc().GetType())
	}

	want := []csi.ControllerServiceCapability_RPC_Type{
		csi.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME,
		csi.ControllerServiceCapability_RPC_PUBLISH_UNPUBLISH_VOLUME,
		csi.ControllerServiceCapability_RPC_EXPAND_VOLUME,
		csi.ControllerServiceCapability_RPC_GET_CAPACITY,
		csi.ControllerServiceCapability_RPC_LIST_VOLUMES,
		csi.ControllerServiceCapability_RPC_LIST_VOLUMES_PUBLISHED_NODES,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("capabilities mismatch (-want +got):\n%s", diff)
	}
}

func TestController_Unimplemented(t *testing.T) {
	t.Parallel()

	c, _ := newController(t)

	_, err := c.CreateSnapshot(t.Context(), &csi.CreateSnapshotRequest{})
	wantCode(t, err, codes.Unimplemented)
}
