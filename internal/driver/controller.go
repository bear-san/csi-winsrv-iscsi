package driver

import (
	"context"
	"strconv"
	"strings"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
	"github.com/bear-san/csi-winsrv-iscsi/internal/iqn"
	"github.com/bear-san/csi-winsrv-iscsi/internal/keylock"
	"github.com/bear-san/csi-winsrv-iscsi/internal/volumeid"
)

// StorageClass parameters.
const (
	ParamBackend = "backend"
	ParamPool    = "pool"
	ParamVhdType = "vhdType"

	// reservedParamPrefix marks parameters the external-provisioner adds; they are not ours to validate.
	reservedParamPrefix = "csi.storage.k8s.io/"

	vhdTypeDynamic = "dynamic"
	vhdTypeFixed   = "fixed"
)

const (
	mib = 1 << 20
	// minCapacityBytes matches the agent, which rounds smaller requests up to this size.
	minCapacityBytes     = 4 * mib
	defaultCapacityBytes = 1 << 30
	portalSeparator      = ","
)

// AgentResolver returns the agent of a backend.
type AgentResolver interface {
	Resolve(backend string) (agentclient.Agent, error)
	// Backends returns every configured backend in a stable order.
	Backends() []string
}

// Controller implements [csi.ControllerServer].
type Controller struct {
	csi.UnimplementedControllerServer

	agents AgentResolver
	locks  keylock.Set
}

var _ csi.ControllerServer = (*Controller)(nil)

// NewController returns a Controller.
func NewController(agents AgentResolver) *Controller {
	return &Controller{agents: agents}
}

type parameters struct {
	backend string
	pool    string
	vhdType agentv1.VhdType
}

// CreateVolume implements [csi.ControllerServer].
func (c *Controller) CreateVolume(
	ctx context.Context,
	req *csi.CreateVolumeRequest,
) (*csi.CreateVolumeResponse, error) {
	name := req.GetName()

	err := requireField(name, "name")
	if err != nil {
		return nil, err
	}

	err = validateCapabilities(req.GetVolumeCapabilities())
	if err != nil {
		return nil, err
	}

	if req.GetVolumeContentSource() != nil {
		return nil, status.Error(codes.InvalidArgument, "volume content sources are not supported")
	}

	params, err := parseParameters(req.GetParameters())
	if err != nil {
		return nil, err
	}

	capacity, err := capacityFor(req.GetCapacityRange())
	if err != nil {
		return nil, err
	}

	agent, err := c.agents.Resolve(params.backend)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "parameter %s: %v", ParamBackend, err)
	}

	release, ok := c.locks.TryLock("name/" + name)
	if !ok {
		return nil, abortedError(name)
	}
	defer release()

	v, err := c.ensureVolume(ctx, agent, params, name, capacity, req.GetCapacityRange())
	if err != nil {
		return nil, err
	}

	id := volumeid.ID{Backend: params.backend, Pool: v.GetPool(), Name: v.GetName()}

	return &csi.CreateVolumeResponse{Volume: &csi.Volume{
		VolumeId:      id.String(),
		CapacityBytes: v.GetCapacityBytes(),
		VolumeContext: map[string]string{ContextBackend: params.backend, ContextPool: v.GetPool()},
	}}, nil
}

// ensureVolume looks the volume up first so that an existing volume satisfying the request is returned
// even when its size differs from what this request would create.
func (c *Controller) ensureVolume(
	ctx context.Context,
	agent agentclient.Agent,
	params parameters,
	name string,
	capacity int64,
	rng *csi.CapacityRange,
) (*agentv1.Volume, error) {
	volName := volumeid.NameFor(name)

	got, err := agent.Client.GetVolume(ctx, &agentv1.GetVolumeRequest{Pool: params.pool, Name: volName})

	if err == nil {
		return got.GetVolume(), checkCompatible(got.GetVolume(), params, name, rng)
	}

	if status.Code(err) != codes.NotFound {
		return nil, agentError(params.backend, err)
	}

	created, err := agent.Client.CreateVolume(ctx, &agentv1.CreateVolumeRequest{
		Pool:          params.pool,
		Name:          volName,
		CsiName:       name,
		CapacityBytes: capacity,
		VhdType:       params.vhdType,
	})
	if err != nil {
		return nil, agentError(params.backend, err)
	}

	return created.GetVolume(), nil
}

func checkCompatible(v *agentv1.Volume, params parameters, name string, rng *csi.CapacityRange) error {
	if v.GetCsiName() != name {
		return status.Errorf(codes.AlreadyExists, "volume %s belongs to %q", v.GetName(), v.GetCsiName())
	}

	size := v.GetCapacityBytes()
	if size < rng.GetRequiredBytes() || (rng.GetLimitBytes() > 0 && size > rng.GetLimitBytes()) {
		return status.Errorf(codes.AlreadyExists, "volume %s exists with %d bytes", name, size)
	}

	if params.vhdType != agentv1.VhdType_VHD_TYPE_UNSPECIFIED && params.vhdType != v.GetVhdType() {
		return status.Errorf(codes.AlreadyExists, "volume %s exists as %s", name, v.GetVhdType())
	}

	return nil
}

// DeleteVolume implements [csi.ControllerServer].
func (c *Controller) DeleteVolume(
	ctx context.Context,
	req *csi.DeleteVolumeRequest,
) (*csi.DeleteVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err != nil {
		return nil, err
	}

	id, err := volumeid.Parse(req.GetVolumeId())
	if err != nil {
		// A malformed ID was never issued by this driver, so there is nothing to delete.
		return &csi.DeleteVolumeResponse{}, nil
	}

	agent, err := c.resolveExisting(id)
	if err != nil {
		return nil, err
	}

	release, ok := c.locks.TryLock(id.String())
	if !ok {
		return nil, abortedError(id.String())
	}
	defer release()

	_, err = agent.Client.DeleteVolume(ctx, &agentv1.DeleteVolumeRequest{Pool: id.Pool, Name: id.Name})
	if err != nil {
		return nil, agentError(id.Backend, err)
	}

	return &csi.DeleteVolumeResponse{}, nil
}

// ControllerPublishVolume implements [csi.ControllerServer].
func (c *Controller) ControllerPublishVolume(
	ctx context.Context, req *csi.ControllerPublishVolumeRequest,
) (*csi.ControllerPublishVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err == nil {
		err = requireField(req.GetNodeId(), "node ID")
	}

	if err == nil {
		err = validateCapability(req.GetVolumeCapability())
	}
	if err != nil {
		return nil, err
	}

	auth, err := chap.FromSecrets(req.GetSecrets())
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "secrets: %v", err)
	}

	id, agent, err := c.lookup(req.GetVolumeId())
	if err != nil {
		return nil, err
	}

	// Node IDs are initiator names; anything else cannot be a node of this driver.
	err = iqn.Validate(req.GetNodeId())
	if err != nil {
		return nil, status.Errorf(codes.NotFound, "node %q: %v", req.GetNodeId(), err)
	}

	release, ok := c.locks.TryLock(id.String())
	if !ok {
		return nil, abortedError(id.String())
	}
	defer release()

	resp, err := agent.Client.AllowInitiator(ctx, &agentv1.AllowInitiatorRequest{
		Pool:         id.Pool,
		Name:         id.Name,
		InitiatorIqn: req.GetNodeId(),
		Exclusive:    true,
		Chap:         toProtoCredentials(auth.Initiator),
		ReverseChap:  toProtoCredentials(auth.Target),
	})
	if err != nil {
		return nil, agentError(id.Backend, err)
	}

	v := resp.GetVolume()

	// An agent that predates CHAP ignores the credentials and would leave the target open to any login.
	if v.GetChapEnabled() != auth.Enabled() || v.GetReverseChapEnabled() != auth.Mutual() {
		return nil, status.Errorf(codes.FailedPrecondition,
			"backend %s did not apply the requested CHAP settings; upgrade its agent", id.Backend)
	}

	portals := agent.Portals
	if len(portals) == 0 {
		portals = v.GetPortals()
	}

	if len(portals) == 0 {
		return nil, status.Errorf(codes.FailedPrecondition, "backend %s reports no iSCSI portal", id.Backend)
	}

	return &csi.ControllerPublishVolumeResponse{PublishContext: map[string]string{
		PublishTargetIQN: v.GetTargetIqn(),
		PublishPortals:   strings.Join(portals, portalSeparator),
		PublishLUN:       strconv.FormatUint(uint64(v.GetLun()), 10),
	}}, nil
}

// toProtoCredentials returns nil for an unset credential, which the agent reads as "disabled".
func toProtoCredentials(c chap.Credential) *agentv1.ChapCredentials {
	if c.IsZero() {
		return nil
	}

	return &agentv1.ChapCredentials{Username: c.Username, Secret: c.Secret}
}

// ControllerUnpublishVolume implements [csi.ControllerServer].
func (c *Controller) ControllerUnpublishVolume(
	ctx context.Context, req *csi.ControllerUnpublishVolumeRequest,
) (*csi.ControllerUnpublishVolumeResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err != nil {
		return nil, err
	}

	id, err := volumeid.Parse(req.GetVolumeId())
	if err != nil {
		return &csi.ControllerUnpublishVolumeResponse{}, nil
	}

	agent, err := c.resolveExisting(id)
	if err != nil {
		return nil, err
	}

	release, ok := c.locks.TryLock(id.String())
	if !ok {
		return nil, abortedError(id.String())
	}
	defer release()

	initiators, err := c.initiatorsToDeny(ctx, agent, id, req.GetNodeId())
	if err != nil {
		return nil, err
	}

	for _, name := range initiators {
		_, err = agent.Client.DenyInitiator(ctx, &agentv1.DenyInitiatorRequest{
			Pool: id.Pool, Name: id.Name, InitiatorIqn: name,
		})
		if err != nil {
			return nil, agentError(id.Backend, err)
		}
	}

	return &csi.ControllerUnpublishVolumeResponse{}, nil
}

// initiatorsToDeny returns nodeID alone, or every allowed initiator when nodeID is empty,
// which the CSI spec defines as unpublishing from all nodes.
func (c *Controller) initiatorsToDeny(
	ctx context.Context, agent agentclient.Agent, id volumeid.ID, nodeID string,
) ([]string, error) {
	if nodeID != "" {
		if iqn.Validate(nodeID) != nil {
			return nil, nil //nolint:nilerr // A name that is not an IQN was never allowed, so nothing is denied.
		}

		return []string{nodeID}, nil
	}

	resp, err := agent.Client.GetVolume(ctx, &agentv1.GetVolumeRequest{Pool: id.Pool, Name: id.Name})
	if status.Code(err) == codes.NotFound {
		return nil, nil
	}

	if err != nil {
		return nil, agentError(id.Backend, err)
	}

	return resp.GetVolume().GetInitiatorIqns(), nil
}

// ValidateVolumeCapabilities implements [csi.ControllerServer].
func (c *Controller) ValidateVolumeCapabilities(
	ctx context.Context, req *csi.ValidateVolumeCapabilitiesRequest,
) (*csi.ValidateVolumeCapabilitiesResponse, error) {
	err := requireField(req.GetVolumeId(), "volume ID")
	if err != nil {
		return nil, err
	}

	if len(req.GetVolumeCapabilities()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "volume capabilities are required")
	}

	id, agent, err := c.lookup(req.GetVolumeId())
	if err != nil {
		return nil, err
	}

	_, err = agent.Client.GetVolume(ctx, &agentv1.GetVolumeRequest{Pool: id.Pool, Name: id.Name})
	if err != nil {
		return nil, agentError(id.Backend, err)
	}

	err = validateCapabilities(req.GetVolumeCapabilities())
	if err == nil && len(req.GetParameters()) > 0 {
		_, err = parseParameters(req.GetParameters())
	}

	if err != nil {
		return &csi.ValidateVolumeCapabilitiesResponse{Message: status.Convert(err).Message()}, nil
	}

	return &csi.ValidateVolumeCapabilitiesResponse{Confirmed: &csi.ValidateVolumeCapabilitiesResponse_Confirmed{
		VolumeContext:      req.GetVolumeContext(),
		VolumeCapabilities: req.GetVolumeCapabilities(),
		Parameters:         req.GetParameters(),
	}}, nil
}

// ControllerGetCapabilities implements [csi.ControllerServer].
func (c *Controller) ControllerGetCapabilities(
	context.Context, *csi.ControllerGetCapabilitiesRequest,
) (*csi.ControllerGetCapabilitiesResponse, error) {
	types := []csi.ControllerServiceCapability_RPC_Type{
		csi.ControllerServiceCapability_RPC_CREATE_DELETE_VOLUME,
		csi.ControllerServiceCapability_RPC_PUBLISH_UNPUBLISH_VOLUME,
		csi.ControllerServiceCapability_RPC_EXPAND_VOLUME,
		csi.ControllerServiceCapability_RPC_GET_CAPACITY,
		csi.ControllerServiceCapability_RPC_LIST_VOLUMES,
		csi.ControllerServiceCapability_RPC_LIST_VOLUMES_PUBLISHED_NODES,
	}

	resp := &csi.ControllerGetCapabilitiesResponse{}
	for _, t := range types {
		resp.Capabilities = append(resp.Capabilities, &csi.ControllerServiceCapability{
			Type: &csi.ControllerServiceCapability_Rpc{Rpc: &csi.ControllerServiceCapability_RPC{Type: t}},
		})
	}

	return resp, nil
}

// lookup resolves a volume ID that must refer to an existing volume.
func (c *Controller) lookup(volumeID string) (volumeid.ID, agentclient.Agent, error) {
	id, err := volumeid.Parse(volumeID)
	if err != nil {
		return volumeid.ID{}, agentclient.Agent{}, status.Errorf(codes.NotFound, "volume %q: %v", volumeID, err)
	}

	agent, err := c.agents.Resolve(id.Backend)
	if err != nil {
		return volumeid.ID{}, agentclient.Agent{}, status.Errorf(codes.NotFound, "volume %q: %v", volumeID, err)
	}

	return id, agent, nil
}

// resolveExisting refuses to treat a volume on an unconfigured backend as gone: the backend may have been
// removed from the configuration by mistake, and reporting success would leak the volume.
func (c *Controller) resolveExisting(id volumeid.ID) (agentclient.Agent, error) {
	agent, err := c.agents.Resolve(id.Backend)
	if err != nil {
		return agentclient.Agent{}, status.Errorf(codes.FailedPrecondition, "volume %s: %v", id, err)
	}

	return agent, nil
}

func parseParameters(in map[string]string) (parameters, error) {
	p, err := parseOptionalParameters(in)
	if err != nil {
		return parameters{}, err
	}

	if p.backend == "" {
		return parameters{}, status.Errorf(codes.InvalidArgument, "parameter %s is required", ParamBackend)
	}

	return p, nil
}

// parseOptionalParameters validates parameters but leaves the backend empty when it is not given.
func parseOptionalParameters(in map[string]string) (parameters, error) {
	var p parameters

	for k, v := range in {
		switch {
		case k == ParamBackend:
			p.backend = v
		case k == ParamPool:
			if !volumeid.ValidLabel(v) {
				return parameters{}, status.Errorf(codes.InvalidArgument, "parameter %s: invalid pool %q", ParamPool, v)
			}

			p.pool = v
		case k == ParamVhdType:
			t, err := parseVhdType(v)
			if err != nil {
				return parameters{}, err
			}

			p.vhdType = t
		case strings.HasPrefix(k, reservedParamPrefix):
		default:
			return parameters{}, status.Errorf(codes.InvalidArgument, "unknown parameter %q", k)
		}
	}

	return p, nil
}

func parseVhdType(s string) (agentv1.VhdType, error) {
	switch s {
	case vhdTypeDynamic:
		return agentv1.VhdType_VHD_TYPE_DYNAMIC, nil
	case vhdTypeFixed:
		return agentv1.VhdType_VHD_TYPE_FIXED, nil
	default:
		return agentv1.VhdType_VHD_TYPE_UNSPECIFIED,
			status.Errorf(
				codes.InvalidArgument,
				"parameter %s must be %s or %s",
				ParamVhdType,
				vhdTypeDynamic,
				vhdTypeFixed,
			)
	}
}

// capacityFor returns the size to request from the agent, rounded the same way the agent rounds it,
// so that the limit is checked against the size that will actually be allocated.
func capacityFor(r *csi.CapacityRange) (int64, error) {
	required, limit := r.GetRequiredBytes(), r.GetLimitBytes()

	if required < 0 || limit < 0 {
		return 0, status.Error(codes.InvalidArgument, "capacity must not be negative")
	}

	if limit > 0 && limit < required {
		return 0, status.Error(codes.InvalidArgument, "limit_bytes is smaller than required_bytes")
	}

	size := required
	if size == 0 {
		size = defaultCapacityBytes
		if limit > 0 && limit < size {
			// Rounding down keeps a limit that is not a MiB multiple satisfiable.
			size = limit / mib * mib
		}
	}

	size = max((size+mib-1)/mib*mib, minCapacityBytes)
	if limit > 0 && size > limit {
		return 0, status.Errorf(
			codes.OutOfRange,
			"the smallest allocatable size %d exceeds limit_bytes %d",
			size,
			limit,
		)
	}

	return size, nil
}

// agentError keeps the agent's code, which the agent API defines to match CSI, and names the backend.
func agentError(backend string, err error) error {
	st := status.Convert(err)

	return status.Errorf(st.Code(), "backend %s: %s", backend, st.Message())
}
