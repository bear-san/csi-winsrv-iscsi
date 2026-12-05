// Package fake provides an in-memory agent for controller tests.
package fake

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
)

// Method names an RPC for error injection.
type Method string

// Methods of the agent API.
const (
	MethodGetInfo        Method = "GetInfo"
	MethodCreateVolume   Method = "CreateVolume"
	MethodGetVolume      Method = "GetVolume"
	MethodDeleteVolume   Method = "DeleteVolume"
	MethodAllowInitiator Method = "AllowInitiator"
	MethodDenyInitiator  Method = "DenyInitiator"
	MethodExpandVolume   Method = "ExpandVolume"
	MethodListVolumes    Method = "ListVolumes"
	MethodGetCapacity    Method = "GetCapacity"
)

// MaxCapacity is the largest volume the fake accepts.
const MaxCapacity = 1 << 40

const (
	mib            = 1 << 20
	minCapacity    = 4 * mib
	defaultPool    = "default"
	fakeIQNPrefix  = "iqn.1991-05.com.microsoft:fake-"
	fakeIQNSuffix  = "-target"
	defaultPortal  = "192.0.2.10:3260"
	keySeparator   = "/"
	notFoundFormat = "volume %s/%s not found"
)

// Client is an in-memory [agentv1.AgentServiceClient] that follows the agent's semantics.
type Client struct {
	pools   []string
	portals []string

	mu        sync.Mutex
	volumes   map[string]*agentv1.Volume
	freeBytes int64
	// ignoreChap mimics an agent that predates CHAP and ignores the request fields.
	ignoreChap bool
	errors     map[Method]error
	calls      []Method
}

var _ agentv1.AgentServiceClient = (*Client)(nil)

// New returns a Client with the pools; the first one is the default. Without pools it has "default".
func New(pools ...string) *Client {
	if len(pools) == 0 {
		pools = []string{defaultPool}
	}

	return &Client{
		pools:   pools,
		portals: []string{defaultPortal},
		volumes: make(map[string]*agentv1.Volume),
		errors:  make(map[Method]error),
	}
}

// SetError makes every later call of m fail with err until it is set to nil.
func (c *Client) SetError(m Method, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.errors[m] = err
}

// SetConnected sets whether an initiator has a session to the volume.
func (c *Client) SetConnected(pool, name string, connected bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if v, ok := c.volumes[key(pool, name)]; ok {
		v.Connected = connected
	}
}

// IgnoreChap makes AllowInitiator ignore CHAP like an agent that predates it.
func (c *Client) IgnoreChap() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.ignoreChap = true
}

// SetFreeBytes sets the free space GetCapacity reports for every pool.
func (c *Client) SetFreeBytes(n int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.freeBytes = n
}

// Volume returns a copy of the volume, or nil.
func (c *Client) Volume(pool, name string) *agentv1.Volume {
	c.mu.Lock()
	defer c.mu.Unlock()

	v, ok := c.volumes[key(pool, name)]
	if !ok {
		return nil
	}

	return cloneVolume(v)
}

// Calls returns the methods called so far, in order.
func (c *Client) Calls() []Method {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.calls)
}

// GetInfo implements [agentv1.AgentServiceClient].
func (c *Client) GetInfo(
	_ context.Context, _ *agentv1.GetInfoRequest, _ ...grpc.CallOption,
) (*agentv1.GetInfoResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodGetInfo)
	if err != nil {
		return nil, err
	}

	resp := &agentv1.GetInfoResponse{Version: "fake", Portals: slices.Clone(c.portals)}
	for _, p := range c.pools {
		resp.Pools = append(resp.Pools, &agentv1.Pool{Name: p})
	}

	return resp, nil
}

// CreateVolume implements [agentv1.AgentServiceClient].
func (c *Client) CreateVolume(
	_ context.Context, req *agentv1.CreateVolumeRequest, _ ...grpc.CallOption,
) (*agentv1.CreateVolumeResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodCreateVolume)
	if err != nil {
		return nil, err
	}

	pool, err := c.pool(req.GetPool())
	if err != nil {
		return nil, err
	}

	size := max(roundUpMiB(req.GetCapacityBytes()), minCapacity)
	vhdType := req.GetVhdType()

	if vhdType == agentv1.VhdType_VHD_TYPE_UNSPECIFIED {
		vhdType = agentv1.VhdType_VHD_TYPE_DYNAMIC
	}

	if v, ok := c.volumes[key(pool, req.GetName())]; ok {
		if v.GetCsiName() != req.GetCsiName() || v.GetCapacityBytes() < size || v.GetVhdType() != vhdType {
			return nil, status.Errorf(
				codes.AlreadyExists,
				"volume %s/%s exists with different attributes",
				pool,
				req.GetName(),
			)
		}

		return &agentv1.CreateVolumeResponse{Volume: cloneVolume(v)}, nil
	}

	v := &agentv1.Volume{
		Pool:          pool,
		Name:          req.GetName(),
		CsiName:       req.GetCsiName(),
		CapacityBytes: size,
		VhdType:       vhdType,
		TargetIqn:     fakeIQNPrefix + req.GetName() + fakeIQNSuffix,
		Portals:       slices.Clone(c.portals),
	}
	c.volumes[key(pool, req.GetName())] = v

	return &agentv1.CreateVolumeResponse{Volume: cloneVolume(v)}, nil
}

// GetVolume implements [agentv1.AgentServiceClient].
func (c *Client) GetVolume(
	_ context.Context, req *agentv1.GetVolumeRequest, _ ...grpc.CallOption,
) (*agentv1.GetVolumeResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodGetVolume)
	if err != nil {
		return nil, err
	}

	v, err := c.lookup(req.GetPool(), req.GetName())
	if err != nil {
		return nil, err
	}

	return &agentv1.GetVolumeResponse{Volume: cloneVolume(v)}, nil
}

// DeleteVolume implements [agentv1.AgentServiceClient].
func (c *Client) DeleteVolume(
	_ context.Context, req *agentv1.DeleteVolumeRequest, _ ...grpc.CallOption,
) (*agentv1.DeleteVolumeResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodDeleteVolume)
	if err != nil {
		return nil, err
	}

	pool, err := c.pool(req.GetPool())
	if err != nil {
		return nil, err
	}

	k := key(pool, req.GetName())

	if v, ok := c.volumes[k]; ok {
		if v.GetConnected() {
			return nil, status.Errorf(codes.FailedPrecondition, "volume %s is in use", k)
		}

		delete(c.volumes, k)
	}

	return &agentv1.DeleteVolumeResponse{}, nil
}

// AllowInitiator implements [agentv1.AgentServiceClient].
func (c *Client) AllowInitiator(
	_ context.Context, req *agentv1.AllowInitiatorRequest, _ ...grpc.CallOption,
) (*agentv1.AllowInitiatorResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodAllowInitiator)
	if err != nil {
		return nil, err
	}

	v, err := c.lookup(req.GetPool(), req.GetName())
	if err != nil {
		return nil, err
	}

	iqn := req.GetInitiatorIqn()
	allowed := slices.ContainsFunc(v.GetInitiatorIqns(), func(s string) bool { return strings.EqualFold(s, iqn) })

	if !allowed && req.GetExclusive() && len(v.GetInitiatorIqns()) > 0 {
		return nil, status.Errorf(codes.FailedPrecondition, "volume is already allowed for %v", v.GetInitiatorIqns())
	}

	if !c.ignoreChap {
		v.ChapEnabled = req.GetChap() != nil
		v.ReverseChapEnabled = req.GetReverseChap() != nil
	}

	if !allowed {
		v.InitiatorIqns = append(v.InitiatorIqns, iqn)
	}

	return &agentv1.AllowInitiatorResponse{Volume: cloneVolume(v)}, nil
}

// DenyInitiator implements [agentv1.AgentServiceClient].
func (c *Client) DenyInitiator(
	_ context.Context, req *agentv1.DenyInitiatorRequest, _ ...grpc.CallOption,
) (*agentv1.DenyInitiatorResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodDenyInitiator)
	if err != nil {
		return nil, err
	}

	pool, err := c.pool(req.GetPool())
	if err != nil {
		return nil, err
	}

	v, ok := c.volumes[key(pool, req.GetName())]
	if !ok {
		return &agentv1.DenyInitiatorResponse{}, nil
	}

	v.InitiatorIqns = slices.DeleteFunc(v.GetInitiatorIqns(), func(s string) bool {
		return strings.EqualFold(s, req.GetInitiatorIqn())
	})

	return &agentv1.DenyInitiatorResponse{}, nil
}

// ExpandVolume implements [agentv1.AgentServiceClient].
func (c *Client) ExpandVolume(
	_ context.Context, req *agentv1.ExpandVolumeRequest, _ ...grpc.CallOption,
) (*agentv1.ExpandVolumeResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodExpandVolume)
	if err != nil {
		return nil, err
	}

	if req.GetCapacityBytes() > MaxCapacity {
		return nil, status.Errorf(codes.OutOfRange, "capacity %d exceeds %d", req.GetCapacityBytes(), MaxCapacity)
	}

	v, err := c.lookup(req.GetPool(), req.GetName())
	if err != nil {
		return nil, err
	}

	v.CapacityBytes = max(v.GetCapacityBytes(), roundUpMiB(req.GetCapacityBytes()))

	return &agentv1.ExpandVolumeResponse{Volume: cloneVolume(v)}, nil
}

// ListVolumes implements [agentv1.AgentServiceClient].
func (c *Client) ListVolumes(
	_ context.Context, _ *agentv1.ListVolumesRequest, _ ...grpc.CallOption,
) (*agentv1.ListVolumesResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodListVolumes)
	if err != nil {
		return nil, err
	}

	resp := &agentv1.ListVolumesResponse{}
	for _, k := range slices.Sorted(maps.Keys(c.volumes)) {
		resp.Volumes = append(resp.Volumes, cloneVolume(c.volumes[k]))
	}

	return resp, nil
}

// GetCapacity implements [agentv1.AgentServiceClient].
func (c *Client) GetCapacity(
	_ context.Context, req *agentv1.GetCapacityRequest, _ ...grpc.CallOption,
) (*agentv1.GetCapacityResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.begin(MethodGetCapacity)
	if err != nil {
		return nil, err
	}

	if _, err = c.pool(req.GetPool()); err != nil {
		return nil, err
	}

	return &agentv1.GetCapacityResponse{
		AvailableBytes:         c.freeBytes,
		MaximumVolumeSizeBytes: MaxCapacity,
		MinimumVolumeSizeBytes: minCapacity,
	}, nil
}

func (c *Client) begin(m Method) error {
	c.calls = append(c.calls, m)

	return c.errors[m]
}

func (c *Client) pool(name string) (string, error) {
	if name == "" {
		return c.pools[0], nil
	}

	if !slices.Contains(c.pools, name) {
		return "", status.Errorf(codes.InvalidArgument, "unknown pool %q", name)
	}

	return name, nil
}

func (c *Client) lookup(poolName, name string) (*agentv1.Volume, error) {
	pool, err := c.pool(poolName)
	if err != nil {
		return nil, err
	}

	v, ok := c.volumes[key(pool, name)]
	if !ok {
		return nil, status.Errorf(codes.NotFound, notFoundFormat, pool, name)
	}

	return v, nil
}

func key(pool, name string) string {
	return pool + keySeparator + name
}

func roundUpMiB(n int64) int64 {
	return (n + mib - 1) / mib * mib
}

func cloneVolume(v *agentv1.Volume) *agentv1.Volume {
	c, ok := proto.Clone(v).(*agentv1.Volume)
	if !ok {
		panic(fmt.Sprintf("proto.Clone returned %T", c))
	}

	return c
}
