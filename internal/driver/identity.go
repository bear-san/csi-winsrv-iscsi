package driver

import (
	"context"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// Identity implements [csi.IdentityServer].
type Identity struct {
	csi.UnimplementedIdentityServer

	name       string
	version    string
	controller bool
}

var _ csi.IdentityServer = (*Identity)(nil)

// NewIdentity returns an Identity. controller reports whether the process serves the Controller service.
func NewIdentity(name, version string, controller bool) *Identity {
	return &Identity{name: name, version: version, controller: controller}
}

// GetPluginInfo implements [csi.IdentityServer].
func (i *Identity) GetPluginInfo(context.Context, *csi.GetPluginInfoRequest) (*csi.GetPluginInfoResponse, error) {
	return &csi.GetPluginInfoResponse{Name: i.name, VendorVersion: i.version}, nil
}

// GetPluginCapabilities implements [csi.IdentityServer].
func (i *Identity) GetPluginCapabilities(
	context.Context, *csi.GetPluginCapabilitiesRequest,
) (*csi.GetPluginCapabilitiesResponse, error) {
	resp := &csi.GetPluginCapabilitiesResponse{}
	if i.controller {
		resp.Capabilities = append(resp.Capabilities, &csi.PluginCapability{
			Type: &csi.PluginCapability_Service_{Service: &csi.PluginCapability_Service{
				Type: csi.PluginCapability_Service_CONTROLLER_SERVICE,
			}},
		}, &csi.PluginCapability{
			// Online expansion depends on growing a disk with an active session (design doc V15).
			Type: &csi.PluginCapability_VolumeExpansion_{VolumeExpansion: &csi.PluginCapability_VolumeExpansion{
				Type: csi.PluginCapability_VolumeExpansion_ONLINE,
			}},
		})
	}

	return resp, nil
}

// Probe implements [csi.IdentityServer]. It stays cheap because the sidecars call it often;
// backend reachability surfaces as UNAVAILABLE on the operations themselves.
func (i *Identity) Probe(context.Context, *csi.ProbeRequest) (*csi.ProbeResponse, error) {
	return &csi.ProbeResponse{Ready: wrapperspb.Bool(true)}, nil
}
