// Package server implements the agent's gRPC service.
package server

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
	"github.com/bear-san/csi-winsrv-iscsi/internal/keylock"
)

const defaultMaxConcurrentOperations = 4

// Config configures a [Server].
type Config struct {
	Version string
	// MaxConcurrentOperations limits operations running against the iSCSI Target Server. Defaults to 4.
	MaxConcurrentOperations int
	// OperationTimeout bounds a single mutating operation. Zero means no limit.
	OperationTimeout time.Duration
}

// Server implements [agentv1.AgentServiceServer].
//
// Mutating operations run detached from the request so that a caller timing out does not abort
// a half-finished operation; retries meanwhile get ABORTED, and retries after completion see the result.
type Server struct {
	agentv1.UnimplementedAgentServiceServer

	manager   *volume.Manager
	logger    *slog.Logger
	version   string
	opTimeout time.Duration

	locks keylock.Set
	slots chan struct{}
	ops   sync.WaitGroup

	// opsCtx outlives requests on purpose: it bounds detached operations and is canceled only by Drain.
	opsCtx    context.Context //nolint:containedctx // Lifetime of detached operations, not of a request.
	cancelOps context.CancelFunc
}

var _ agentv1.AgentServiceServer = (*Server)(nil)

// New returns a Server.
func New(manager *volume.Manager, logger *slog.Logger, cfg Config) *Server {
	limit := cfg.MaxConcurrentOperations
	if limit <= 0 {
		limit = defaultMaxConcurrentOperations
	}

	opsCtx, cancel := context.WithCancel(context.Background())

	return &Server{
		manager:   manager,
		logger:    logger,
		version:   cfg.Version,
		opTimeout: cfg.OperationTimeout,
		slots:     make(chan struct{}, limit),
		opsCtx:    opsCtx,
		cancelOps: cancel,
	}
}

// Drain waits for detached operations to finish. When ctx ends first, it cancels them and waits again.
func (s *Server) Drain(ctx context.Context) error {
	done := make(chan struct{})

	go func() {
		s.ops.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.cancelOps()

		return nil
	case <-ctx.Done():
		s.cancelOps()
		<-done

		return ctx.Err()
	}
}

// GetInfo implements [agentv1.AgentServiceServer].
func (s *Server) GetInfo(context.Context, *agentv1.GetInfoRequest) (*agentv1.GetInfoResponse, error) {
	pools := s.manager.Pools()

	resp := &agentv1.GetInfoResponse{
		Version: s.version,
		Pools:   make([]*agentv1.Pool, 0, len(pools)),
		Portals: s.manager.Portals(),
	}
	for _, p := range pools {
		resp.Pools = append(resp.Pools, &agentv1.Pool{Name: p.Name})
	}

	return resp, nil
}

// CreateVolume implements [agentv1.AgentServiceServer].
func (s *Server) CreateVolume(
	ctx context.Context,
	req *agentv1.CreateVolumeRequest,
) (*agentv1.CreateVolumeResponse, error) {
	diskType, err := fromVhdType(req.GetVhdType())
	if err != nil {
		return nil, err
	}

	v, err := runDetached(ctx, s, req.GetName(), func(opCtx context.Context) (*volume.Volume, error) {
		return s.manager.Create(opCtx, volume.CreateRequest{
			Pool:          req.GetPool(),
			Name:          req.GetName(),
			CSIName:       req.GetCsiName(),
			CapacityBytes: req.GetCapacityBytes(),
			DiskType:      diskType,
		})
	})
	if err != nil {
		return nil, err
	}

	return &agentv1.CreateVolumeResponse{Volume: toProtoVolume(v)}, nil
}

// GetVolume implements [agentv1.AgentServiceServer].
func (s *Server) GetVolume(ctx context.Context, req *agentv1.GetVolumeRequest) (*agentv1.GetVolumeResponse, error) {
	v, err := s.manager.Get(ctx, req.GetPool(), req.GetName())
	if err != nil {
		return nil, toStatus(err)
	}

	return &agentv1.GetVolumeResponse{Volume: toProtoVolume(v)}, nil
}

// DeleteVolume implements [agentv1.AgentServiceServer].
func (s *Server) DeleteVolume(
	ctx context.Context,
	req *agentv1.DeleteVolumeRequest,
) (*agentv1.DeleteVolumeResponse, error) {
	_, err := runDetached(ctx, s, req.GetName(), func(opCtx context.Context) (struct{}, error) {
		return struct{}{}, s.manager.Delete(opCtx, req.GetPool(), req.GetName())
	})
	if err != nil {
		return nil, err
	}

	return &agentv1.DeleteVolumeResponse{}, nil
}

// AllowInitiator implements [agentv1.AgentServiceServer].
func (s *Server) AllowInitiator(
	ctx context.Context,
	req *agentv1.AllowInitiatorRequest,
) (*agentv1.AllowInitiatorResponse, error) {
	v, err := runDetached(ctx, s, req.GetName(), func(opCtx context.Context) (*volume.Volume, error) {
		return s.manager.AllowInitiator(opCtx, volume.AllowRequest{
			Pool:      req.GetPool(),
			Name:      req.GetName(),
			IQN:       req.GetInitiatorIqn(),
			Exclusive: req.GetExclusive(),
			Auth: chap.Auth{
				Initiator: fromProtoCredentials(req.GetChap()),
				Target:    fromProtoCredentials(req.GetReverseChap()),
			},
		})
	})
	if err != nil {
		return nil, err
	}

	return &agentv1.AllowInitiatorResponse{Volume: toProtoVolume(v)}, nil
}

// DenyInitiator implements [agentv1.AgentServiceServer].
func (s *Server) DenyInitiator(
	ctx context.Context,
	req *agentv1.DenyInitiatorRequest,
) (*agentv1.DenyInitiatorResponse, error) {
	_, err := runDetached(ctx, s, req.GetName(), func(opCtx context.Context) (struct{}, error) {
		return struct{}{}, s.manager.DenyInitiator(opCtx, req.GetPool(), req.GetName(), req.GetInitiatorIqn())
	})
	if err != nil {
		return nil, err
	}

	return &agentv1.DenyInitiatorResponse{}, nil
}

// ExpandVolume implements [agentv1.AgentServiceServer].
func (s *Server) ExpandVolume(
	ctx context.Context,
	req *agentv1.ExpandVolumeRequest,
) (*agentv1.ExpandVolumeResponse, error) {
	v, err := runDetached(ctx, s, req.GetName(), func(opCtx context.Context) (*volume.Volume, error) {
		return s.manager.Expand(opCtx, req.GetPool(), req.GetName(), req.GetCapacityBytes())
	})
	if err != nil {
		return nil, err
	}

	return &agentv1.ExpandVolumeResponse{Volume: toProtoVolume(v)}, nil
}

// ListVolumes implements [agentv1.AgentServiceServer].
func (s *Server) ListVolumes(ctx context.Context, _ *agentv1.ListVolumesRequest) (*agentv1.ListVolumesResponse, error) {
	vols, err := s.manager.List(ctx)
	if err != nil {
		return nil, toStatus(err)
	}

	resp := &agentv1.ListVolumesResponse{Volumes: make([]*agentv1.Volume, 0, len(vols))}
	for i := range vols {
		resp.Volumes = append(resp.Volumes, toProtoVolume(&vols[i]))
	}

	return resp, nil
}

// GetCapacity implements [agentv1.AgentServiceServer].
func (s *Server) GetCapacity(
	ctx context.Context,
	req *agentv1.GetCapacityRequest,
) (*agentv1.GetCapacityResponse, error) {
	c, err := s.manager.Capacity(ctx, req.GetPool())
	if err != nil {
		return nil, toStatus(err)
	}

	return &agentv1.GetCapacityResponse{
		AvailableBytes:         c.AvailableBytes,
		MaximumVolumeSizeBytes: c.MaximumVolumeBytes,
		MinimumVolumeSizeBytes: c.MinimumVolumeBytes,
	}, nil
}

func runDetached[T any](ctx context.Context, s *Server, key string, op func(context.Context) (T, error)) (T, error) {
	var zero T

	release, ok := s.locks.TryLock(key)
	if !ok {
		return zero, status.Errorf(codes.Aborted, "an operation on volume %q is already in progress", key)
	}

	type result struct {
		value T
		err   error
	}

	done := make(chan result, 1)

	s.ops.Go(func() {
		defer release()

		opCtx, cancel := s.operationContext(ctx)
		defer cancel()

		value, err := withSlot(opCtx, s, op)
		if ctx.Err() != nil {
			s.logger.InfoContext(opCtx, "operation finished after the caller gave up",
				slog.String("volume", key), slog.Any("error", err))
		}

		done <- result{value: value, err: toStatus(err)}
	})

	select {
	case r := <-done:
		return r.value, r.err
	case <-ctx.Done():
		return zero, status.FromContextError(ctx.Err()).Err()
	}
}

func (s *Server) operationContext(reqCtx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(reqCtx))
	stop := context.AfterFunc(s.opsCtx, cancel)

	cancelAll := func() {
		stop()
		cancel()
	}

	if s.opTimeout <= 0 {
		return ctx, cancelAll
	}

	ctx, cancelTimeout := context.WithTimeout(ctx, s.opTimeout)

	return ctx, func() {
		cancelTimeout()
		cancelAll()
	}
}

func withSlot[T any](ctx context.Context, s *Server, op func(context.Context) (T, error)) (T, error) {
	select {
	case s.slots <- struct{}{}:
	case <-ctx.Done():
		var zero T

		return zero, ctx.Err()
	}

	defer func() { <-s.slots }()

	return op(ctx)
}

func toStatus(err error) error {
	if err == nil {
		return nil
	}

	if _, ok := status.FromError(err); ok {
		return err
	}

	return status.Error(codeOf(err), err.Error())
}

func codeOf(err error) codes.Code {
	switch {
	case errors.Is(err, volume.ErrInvalidArgument):
		return codes.InvalidArgument
	case errors.Is(err, volume.ErrOutOfRange):
		return codes.OutOfRange
	// Checked before ErrNotManaged because Create reports a name collision as both.
	case errors.Is(err, volume.ErrAlreadyExists):
		return codes.AlreadyExists
	case errors.Is(err, volume.ErrNotFound):
		return codes.NotFound
	case errors.Is(err, volume.ErrNotManaged), errors.Is(err, volume.ErrFailedPrecondition):
		return codes.FailedPrecondition
	case errors.Is(err, context.DeadlineExceeded):
		return codes.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		return codes.Canceled
	default:
		return codes.Internal
	}
}

func toProtoVolume(v *volume.Volume) *agentv1.Volume {
	return &agentv1.Volume{
		Pool:          v.Pool,
		Name:          v.Name,
		CsiName:       v.CSIName,
		CapacityBytes: v.CapacityBytes,
		VhdType:       toVhdType(v.DiskType),
		TargetIqn:     v.TargetIQN,
		Portals:       v.Portals,
		Lun:           v.LUN,
		InitiatorIqns: v.InitiatorIQNs,
		Connected:     v.Connected,

		ChapEnabled:        v.ChapEnabled,
		ReverseChapEnabled: v.ReverseChapEnabled,
	}
}

func fromProtoCredentials(c *agentv1.ChapCredentials) chap.Credential {
	return chap.Credential{Username: c.GetUsername(), Secret: c.GetSecret()}
}

func toVhdType(t targetserver.DiskType) agentv1.VhdType {
	switch t {
	case targetserver.DiskTypeDynamic:
		return agentv1.VhdType_VHD_TYPE_DYNAMIC
	case targetserver.DiskTypeFixed:
		return agentv1.VhdType_VHD_TYPE_FIXED
	case targetserver.DiskTypeDifferencing:
		return agentv1.VhdType_VHD_TYPE_UNSPECIFIED
	default:
		return agentv1.VhdType_VHD_TYPE_UNSPECIFIED
	}
}

func fromVhdType(t agentv1.VhdType) (targetserver.DiskType, error) {
	switch t {
	case agentv1.VhdType_VHD_TYPE_UNSPECIFIED:
		return "", nil
	case agentv1.VhdType_VHD_TYPE_DYNAMIC:
		return targetserver.DiskTypeDynamic, nil
	case agentv1.VhdType_VHD_TYPE_FIXED:
		return targetserver.DiskTypeFixed, nil
	default:
		return "", status.Errorf(codes.InvalidArgument, "unknown vhd type %d", t)
	}
}
