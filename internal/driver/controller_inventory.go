package driver

import (
	"context"
	"slices"
	"strings"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/volumeid"
)

// ControllerExpandVolume implements [csi.ControllerServer].
func (c *Controller) ControllerExpandVolume(
	ctx context.Context, req *csi.ControllerExpandVolumeRequest,
) (*csi.ControllerExpandVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err != nil {
		return nil, err
	}

	if req.GetCapacityRange() == nil {
		return nil, status.Error(codes.InvalidArgument, "capacity range is required")
	}

	if req.GetVolumeCapability() != nil {
		err = validateCapability(req.GetVolumeCapability())
		if err != nil {
			return nil, err
		}
	}

	capacity, err := capacityFor(req.GetCapacityRange())
	if err != nil {
		return nil, err
	}

	id, agent, err := c.lookup(req.GetVolumeId())
	if err != nil {
		return nil, err
	}

	release, ok := c.locks.TryLock(id.String())
	if !ok {
		return nil, abortedError(id.String())
	}
	defer release()

	resp, err := agent.Client.ExpandVolume(ctx, &agentv1.ExpandVolumeRequest{
		Pool: id.Pool, Name: id.Name, CapacityBytes: capacity,
	})
	if err != nil {
		return nil, agentError(id.Backend, err)
	}

	// The node always has to rescan the session to see the new size, even for raw block volumes.
	return &csi.ControllerExpandVolumeResponse{
		CapacityBytes:         resp.GetVolume().GetCapacityBytes(),
		NodeExpansionRequired: true,
	}, nil
}

// GetCapacity implements [csi.ControllerServer].
//
// For dynamic VHDX files the free space is a conservative estimate, since they grow only as data is written.
func (c *Controller) GetCapacity(ctx context.Context, req *csi.GetCapacityRequest) (*csi.GetCapacityResponse, error) {
	caps := req.GetVolumeCapabilities()

	supported := len(caps) == 0 || validateCapabilities(caps) == nil
	if !supported {
		// No volume with these capabilities can be created, which the spec expresses as zero capacity.
		return &csi.GetCapacityResponse{}, nil
	}

	params, err := parseOptionalParameters(req.GetParameters())
	if err != nil {
		return nil, err
	}

	// Without a backend CreateVolume fails, so nothing can be provisioned with these parameters.
	if params.backend == "" {
		return &csi.GetCapacityResponse{}, nil
	}

	agent, err := c.agents.Resolve(params.backend)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "parameter %s: %v", ParamBackend, err)
	}

	resp, err := agent.Client.GetCapacity(ctx, &agentv1.GetCapacityRequest{Pool: params.pool})
	if err != nil {
		return nil, agentError(params.backend, err)
	}

	return &csi.GetCapacityResponse{
		AvailableCapacity: resp.GetAvailableBytes(),
		MaximumVolumeSize: wrapperspb.Int64(resp.GetMaximumVolumeSizeBytes()),
		MinimumVolumeSize: wrapperspb.Int64(resp.GetMinimumVolumeSizeBytes()),
	}, nil
}

// ListVolumes implements [csi.ControllerServer].
//
// The token is the last volume ID of the previous page, so a page boundary survives volumes being
// created or deleted between calls.
func (c *Controller) ListVolumes(ctx context.Context, req *csi.ListVolumesRequest) (*csi.ListVolumesResponse, error) {
	if req.GetMaxEntries() < 0 {
		return nil, status.Error(codes.InvalidArgument, "max_entries must not be negative")
	}

	token := req.GetStartingToken()
	if token != "" {
		if _, err := volumeid.Parse(token); err != nil {
			return nil, status.Errorf(codes.Aborted, "invalid starting token %q", token)
		}
	}

	entries, err := c.listAll(ctx)
	if err != nil {
		return nil, err
	}

	start, _ := slices.BinarySearchFunc(entries, token, func(e *csi.ListVolumesResponse_Entry, t string) int {
		return strings.Compare(e.GetVolume().GetVolumeId(), t)
	})
	if start < len(entries) && token != "" && entries[start].GetVolume().GetVolumeId() == token {
		start++
	}

	entries = entries[start:]

	resp := &csi.ListVolumesResponse{Entries: entries}
	if n := int(req.GetMaxEntries()); n > 0 && len(entries) > n {
		resp.Entries = entries[:n]
		resp.NextToken = entries[n-1].GetVolume().GetVolumeId()
	}

	return resp, nil
}

// listAll fails when any backend fails, because an incomplete list would make the CO treat volumes as gone.
func (c *Controller) listAll(ctx context.Context) ([]*csi.ListVolumesResponse_Entry, error) {
	var entries []*csi.ListVolumesResponse_Entry

	for _, backend := range c.agents.Backends() {
		agent, err := c.agents.Resolve(backend)
		if err != nil {
			return nil, status.Errorf(codes.Internal, "backend %s: %v", backend, err)
		}

		resp, err := agent.Client.ListVolumes(ctx, &agentv1.ListVolumesRequest{})
		if err != nil {
			return nil, agentError(backend, err)
		}

		for _, v := range resp.GetVolumes() {
			id := volumeid.ID{Backend: backend, Pool: v.GetPool(), Name: v.GetName()}
			if id.Validate() != nil {
				continue
			}

			entries = append(entries, &csi.ListVolumesResponse_Entry{
				Volume: &csi.Volume{
					VolumeId:      id.String(),
					CapacityBytes: v.GetCapacityBytes(),
					VolumeContext: map[string]string{ContextBackend: backend, ContextPool: v.GetPool()},
				},
				// Node IDs are initiator IQNs, so the access list is the set of nodes the volume is published to.
				Status: &csi.ListVolumesResponse_VolumeStatus{PublishedNodeIds: v.GetInitiatorIqns()},
			})
		}
	}

	slices.SortFunc(entries, func(a, b *csi.ListVolumesResponse_Entry) int {
		return strings.Compare(a.GetVolume().GetVolumeId(), b.GetVolume().GetVolumeId())
	})

	return entries, nil
}
