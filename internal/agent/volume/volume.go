// Package volume composes iSCSI Target Server primitives into idempotent volume operations.
package volume

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

var (
	// ErrInvalidArgument is returned for malformed requests.
	ErrInvalidArgument = errors.New("invalid argument")
	// ErrOutOfRange is returned when the requested capacity is outside the supported range.
	ErrOutOfRange = errors.New("out of range")
	// ErrNotFound is returned when the volume does not exist or is not fully provisioned.
	ErrNotFound = errors.New("volume not found")
	// ErrAlreadyExists is returned when a resource with the same name exists but does not match the request.
	ErrAlreadyExists = errors.New("volume already exists with different attributes")
	// ErrNotManaged is returned when a resource with the volume's name was not created by this driver.
	ErrNotManaged = errors.New("resource is not managed by csi-winsrv-iscsi")
	// ErrFailedPrecondition is returned when the volume is in a state that does not allow the operation.
	ErrFailedPrecondition = errors.New("failed precondition")
)

// LUN is the logical unit number every volume is mapped to, since each volume has its own target.
const LUN uint32 = 0

// Pool is a directory that holds VHDX files.
type Pool struct {
	Name string
	Path string
}

// Config configures a [Manager].
type Config struct {
	// Pools must not be empty. The first pool is the default.
	Pools []Pool
	// Portals are "host:port" addresses returned to initiators.
	Portals          []string
	MaxCapacityBytes int64
}

// Volume is a provisioned volume.
type Volume struct {
	Pool          string
	Name          string
	CSIName       string
	CapacityBytes int64
	DiskType      targetserver.DiskType
	TargetIQN     string
	Portals       []string
	LUN           uint32
	InitiatorIQNs []string
	Connected     bool
	// ChapEnabled and ReverseChapEnabled report the target's CHAP settings.
	ChapEnabled        bool
	ReverseChapEnabled bool
}

// CreateRequest is the input of [Manager.Create].
type CreateRequest struct {
	// Pool defaults to the first configured pool when empty.
	Pool          string
	Name          string
	CSIName       string
	CapacityBytes int64
	// DiskType defaults to dynamic when empty.
	DiskType targetserver.DiskType
}

// Manager performs volume operations.
//
// Methods are idempotent but not safe to call concurrently for the same volume name; callers serialize them.
type Manager struct {
	client  targetserver.Client
	pools   []Pool
	portals []string
	maxCap  int64
}

// NewManager validates cfg and returns a Manager.
func NewManager(client targetserver.Client, cfg Config) (*Manager, error) {
	if len(cfg.Pools) == 0 {
		return nil, fmt.Errorf("%w: at least one pool is required", ErrInvalidArgument)
	}

	seen := map[string]bool{}

	for _, p := range cfg.Pools {
		if err := validatePoolName(p.Name); err != nil {
			return nil, err
		}

		if err := validatePoolPath(p.Path); err != nil {
			return nil, err
		}

		if seen[p.Name] {
			return nil, fmt.Errorf("%w: duplicate pool %q", ErrInvalidArgument, p.Name)
		}

		seen[p.Name] = true
	}

	if len(cfg.Portals) == 0 {
		return nil, fmt.Errorf("%w: at least one portal is required", ErrInvalidArgument)
	}

	if cfg.MaxCapacityBytes < minCapacityBytes {
		return nil, fmt.Errorf("%w: max capacity must be at least %d bytes", ErrInvalidArgument, minCapacityBytes)
	}

	return &Manager{
		client:  client,
		pools:   slices.Clone(cfg.Pools),
		portals: slices.Clone(cfg.Portals),
		maxCap:  cfg.MaxCapacityBytes,
	}, nil
}

// Pools returns the configured pools.
func (m *Manager) Pools() []Pool {
	return slices.Clone(m.pools)
}

// Portals returns the portals returned to initiators.
func (m *Manager) Portals() []string {
	return slices.Clone(m.portals)
}

// Create provisions a volume, or returns the existing one if it matches the request.
func (m *Manager) Create(ctx context.Context, req CreateRequest) (*Volume, error) {
	spec, err := m.newCreateSpec(req)
	if err != nil {
		return nil, err
	}

	err = m.ensureVirtualDisk(ctx, req.CSIName, spec.disk)
	if err != nil {
		return nil, err
	}

	t, err := m.ensureTarget(ctx, req.Name, req.CSIName, spec.disk.Description)
	if err != nil {
		return nil, err
	}

	err = m.ensureMapping(ctx, t, spec.disk.Path)
	if err != nil {
		return nil, err
	}

	v, _, err := m.load(ctx, spec.pool, req.Name)

	return v, err
}

// Get returns a fully provisioned volume.
func (m *Manager) Get(ctx context.Context, poolName, name string) (*Volume, error) {
	pool, err := m.resolve(poolName, name)
	if err != nil {
		return nil, err
	}

	v, _, err := m.load(ctx, pool, name)

	return v, err
}

// Delete removes the volume's target, virtual disk, and VHDX file. It succeeds if they do not exist.
func (m *Manager) Delete(ctx context.Context, poolName, name string) error {
	pool, err := m.resolve(poolName, name)
	if err != nil {
		return err
	}

	path := diskPath(pool.Path, name)

	err = m.deleteTarget(ctx, name, path)
	if err != nil {
		return err
	}

	err = m.deleteVirtualDisk(ctx, path)
	if err != nil {
		return err
	}

	// Remove-IscsiVirtualDisk leaves the VHDX file behind, so the file must be deleted separately.
	err = m.client.DeleteFile(ctx, path)
	if err != nil {
		return fmt.Errorf("delete %s: %w", path, err)
	}

	return nil
}

// AllowRequest is the input of [Manager.AllowInitiator].
type AllowRequest struct {
	// Pool defaults to the first configured pool when empty.
	Pool string
	Name string
	IQN  string
	// Exclusive makes the call fail with ErrFailedPrecondition if any other initiator is already allowed.
	Exclusive bool
	// Auth is the CHAP configuration the target must have. The zero value disables CHAP.
	Auth chap.Auth
}

// AllowInitiator configures CHAP and adds the IQN to the volume's access list.
func (m *Manager) AllowInitiator(ctx context.Context, req AllowRequest) (*Volume, error) {
	pool, err := m.resolveWithIQN(req.Pool, req.Name, req.IQN)
	if err != nil {
		return nil, err
	}

	err = req.Auth.Validate()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidArgument, err)
	}

	v, t, err := m.load(ctx, pool, req.Name)
	if err != nil {
		return nil, err
	}

	allowed := slices.ContainsFunc(v.InitiatorIQNs, func(s string) bool { return strings.EqualFold(s, req.IQN) })

	if !allowed && req.Exclusive && len(t.InitiatorIDs) > 0 {
		return nil, fmt.Errorf("%w: volume %s is already allowed for %s",
			ErrFailedPrecondition, req.Name, joinInitiatorIDs(t.InitiatorIDs))
	}

	// CHAP is set before the IQN is allowed so that the initiator never gets in without authenticating.
	err = m.ensureChap(ctx, t, req.Auth)
	if err != nil {
		return nil, err
	}

	v.ChapEnabled = req.Auth.Enabled()
	v.ReverseChapEnabled = req.Auth.Mutual()

	if allowed {
		return v, nil
	}

	ids := append(slices.Clone(t.InitiatorIDs), targetserver.InitiatorID{
		Method: targetserver.InitiatorMethodIQN,
		Value:  req.IQN,
	})

	// The whole list is written because Set-IscsiServerTarget replaces it (design doc V1).
	err = m.client.SetTargetInitiators(ctx, req.Name, ids)
	if err != nil {
		return nil, mapNotFound(fmt.Errorf("set initiators of %s: %w", req.Name, err))
	}

	v.InitiatorIQNs = append(v.InitiatorIQNs, req.IQN)

	return v, nil
}

// ensureChap always writes enabled CHAP because the secrets on the target cannot be read back to compare.
func (m *Manager) ensureChap(ctx context.Context, t *targetserver.Target, auth chap.Auth) error {
	if !auth.Enabled() && !t.ChapEnabled && !t.ReverseChapEnabled {
		return nil
	}

	err := m.client.SetTargetChap(ctx, t.Name, auth)
	if err != nil {
		return mapNotFound(fmt.Errorf("set CHAP of %s: %w", t.Name, err))
	}

	return nil
}

// DenyInitiator removes iqn from the volume's access list. It succeeds if the volume or the entry does not exist.
func (m *Manager) DenyInitiator(ctx context.Context, poolName, name, iqn string) error {
	pool, err := m.resolveWithIQN(poolName, name, iqn)
	if err != nil {
		return err
	}

	_, t, err := m.load(ctx, pool, name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	ids := slices.DeleteFunc(slices.Clone(t.InitiatorIDs), func(id targetserver.InitiatorID) bool {
		return id.IsIQN() && strings.EqualFold(id.Value, iqn)
	})
	if len(ids) == len(t.InitiatorIDs) {
		return nil
	}

	err = m.client.SetTargetInitiators(ctx, name, ids)
	if err != nil && !errors.Is(err, targetserver.ErrNotFound) {
		return fmt.Errorf("set initiators of %s: %w", name, err)
	}

	return nil
}

type createSpec struct {
	pool Pool
	disk targetserver.NewVirtualDiskOptions
}

func (m *Manager) newCreateSpec(req CreateRequest) (createSpec, error) {
	pool, err := m.resolve(req.Pool, req.Name)
	if err != nil {
		return createSpec{}, err
	}

	err = validateCSIName(req.CSIName)
	if err != nil {
		return createSpec{}, err
	}

	size, err := capacityBytes(req.CapacityBytes, m.maxCap)
	if err != nil {
		return createSpec{}, err
	}

	switch req.DiskType {
	case "", targetserver.DiskTypeDynamic, targetserver.DiskTypeFixed:
	case targetserver.DiskTypeDifferencing:
		return createSpec{}, fmt.Errorf("%w: unsupported disk type %q", ErrInvalidArgument, req.DiskType)
	default:
		return createSpec{}, fmt.Errorf("%w: unsupported disk type %q", ErrInvalidArgument, req.DiskType)
	}

	return createSpec{
		pool: pool,
		disk: targetserver.NewVirtualDiskOptions{
			Path:        diskPath(pool.Path, req.Name),
			SizeBytes:   size,
			Description: formatDescription(req.CSIName),
			Fixed:       req.DiskType == targetserver.DiskTypeFixed,
		},
	}, nil
}

func (m *Manager) resolve(poolName, name string) (Pool, error) {
	err := validateName(name)
	if err != nil {
		return Pool{}, err
	}

	return m.resolvePool(poolName)
}

func (m *Manager) resolvePool(poolName string) (Pool, error) {
	if poolName == "" {
		return m.pools[0], nil
	}

	for _, p := range m.pools {
		if p.Name == poolName {
			return p, nil
		}
	}

	return Pool{}, fmt.Errorf("%w: unknown pool %q", ErrInvalidArgument, poolName)
}

func (m *Manager) resolveWithIQN(poolName, name, iqn string) (Pool, error) {
	err := validateIQN(iqn)
	if err != nil {
		return Pool{}, err
	}

	return m.resolve(poolName, name)
}

func (m *Manager) ensureVirtualDisk(
	ctx context.Context,
	csiName string,
	opts targetserver.NewVirtualDiskOptions,
) error {
	d, err := m.client.GetVirtualDisk(ctx, opts.Path)
	if errors.Is(err, targetserver.ErrNotFound) {
		_, err = m.client.NewVirtualDisk(ctx, opts)
		if errors.Is(err, targetserver.ErrAlreadyExists) {
			return fmt.Errorf("%w: %s exists but is not an iSCSI virtual disk", ErrAlreadyExists, opts.Path)
		}

		if err != nil {
			return fmt.Errorf("create virtual disk %s: %w", opts.Path, err)
		}

		return nil
	}

	if err != nil {
		return fmt.Errorf("get virtual disk %s: %w", opts.Path, err)
	}

	err = checkOwner(d.Description, csiName)
	if err != nil {
		return fmt.Errorf("%w: virtual disk %s: %w", ErrAlreadyExists, opts.Path, err)
	}

	wantType := targetserver.DiskTypeDynamic
	if opts.Fixed {
		wantType = targetserver.DiskTypeFixed
	}

	if d.DiskType != wantType {
		return fmt.Errorf("%w: virtual disk %s is %s, requested %s", ErrAlreadyExists, opts.Path, d.DiskType, wantType)
	}

	// A larger disk is compatible because the volume may have been expanded after creation.
	if d.SizeBytes < opts.SizeBytes {
		return fmt.Errorf("%w: virtual disk %s has %d bytes, requested %d",
			ErrAlreadyExists, opts.Path, d.SizeBytes, opts.SizeBytes)
	}

	return nil
}

func (m *Manager) ensureTarget(ctx context.Context, name, csiName, desc string) (*targetserver.Target, error) {
	t, err := m.client.GetTarget(ctx, name)
	if errors.Is(err, targetserver.ErrNotFound) {
		t, err = m.client.NewTarget(ctx, name, desc)
		if err != nil {
			return nil, fmt.Errorf("create target %s: %w", name, err)
		}

		return t, nil
	}

	if err != nil {
		return nil, fmt.Errorf("get target %s: %w", name, err)
	}

	err = checkOwner(t.Description, csiName)
	if err != nil {
		return nil, fmt.Errorf("%w: target %s: %w", ErrAlreadyExists, name, err)
	}

	return t, nil
}

func (m *Manager) ensureMapping(ctx context.Context, t *targetserver.Target, path string) error {
	mapped := false

	for _, mp := range t.LUNMappings {
		if !strings.EqualFold(mp.Path, path) || mp.LUN != LUN {
			return fmt.Errorf("%w: target %s maps %s as LUN %d", ErrAlreadyExists, t.Name, mp.Path, mp.LUN)
		}

		mapped = true
	}

	if mapped {
		return nil
	}

	err := m.client.AddLUNMapping(ctx, t.Name, path, LUN)
	if err != nil {
		return fmt.Errorf("map %s to %s: %w", path, t.Name, err)
	}

	return nil
}

func (m *Manager) deleteTarget(ctx context.Context, name, path string) error {
	t, err := m.client.GetTarget(ctx, name)
	if errors.Is(err, targetserver.ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("get target %s: %w", name, err)
	}

	if _, ok := parseDescription(t.Description); !ok {
		return fmt.Errorf("target %s: %w", name, ErrNotManaged)
	}

	for _, mp := range t.LUNMappings {
		// A target that maps another disk belongs to a volume of the same name in another pool.
		if !strings.EqualFold(mp.Path, path) {
			return nil
		}
	}

	if t.Connected {
		return fmt.Errorf("%w: target %s still has an initiator session", ErrFailedPrecondition, name)
	}

	err = m.client.RemoveLUNMapping(ctx, name, path)
	if err != nil && !errors.Is(err, targetserver.ErrNotFound) {
		return fmt.Errorf("unmap %s from %s: %w", path, name, err)
	}

	err = m.client.RemoveTarget(ctx, name)
	if err != nil && !errors.Is(err, targetserver.ErrNotFound) {
		return fmt.Errorf("remove target %s: %w", name, err)
	}

	return nil
}

func (m *Manager) deleteVirtualDisk(ctx context.Context, path string) error {
	d, err := m.client.GetVirtualDisk(ctx, path)
	if errors.Is(err, targetserver.ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("get virtual disk %s: %w", path, err)
	}

	if _, ok := parseDescription(d.Description); !ok {
		return fmt.Errorf("virtual disk %s: %w", path, ErrNotManaged)
	}

	err = m.client.RemoveVirtualDisk(ctx, path)
	if err != nil && !errors.Is(err, targetserver.ErrNotFound) {
		return fmt.Errorf("remove virtual disk %s: %w", path, err)
	}

	return nil
}

func (m *Manager) load(ctx context.Context, pool Pool, name string) (*Volume, *targetserver.Target, error) {
	t, err := m.client.GetTarget(ctx, name)
	if err != nil {
		return nil, nil, mapNotFound(fmt.Errorf("get target %s: %w", name, err))
	}

	csiName, ok := parseDescription(t.Description)
	if !ok {
		return nil, nil, fmt.Errorf("target %s: %w", name, ErrNotManaged)
	}

	path := diskPath(pool.Path, name)

	if !slices.ContainsFunc(t.LUNMappings, func(mp targetserver.LUNMapping) bool {
		return strings.EqualFold(mp.Path, path) && mp.LUN == LUN
	}) {
		return nil, nil, fmt.Errorf("%w: target %s does not map %s", ErrNotFound, name, path)
	}

	d, err := m.client.GetVirtualDisk(ctx, path)
	if err != nil {
		return nil, nil, mapNotFound(fmt.Errorf("get virtual disk %s: %w", path, err))
	}

	err = checkOwner(d.Description, csiName)
	if err != nil {
		return nil, nil, fmt.Errorf("virtual disk %s: %w", path, err)
	}

	v := &Volume{
		Pool:          pool.Name,
		Name:          name,
		CSIName:       csiName,
		CapacityBytes: clampInt64(d.SizeBytes),
		DiskType:      d.DiskType,
		TargetIQN:     t.IQN,
		Portals:       slices.Clone(m.portals),
		LUN:           LUN,
		InitiatorIQNs: initiatorIQNs(t.InitiatorIDs),
		Connected:     t.Connected,

		ChapEnabled:        t.ChapEnabled,
		ReverseChapEnabled: t.ReverseChapEnabled,
	}

	return v, t, nil
}

func checkOwner(description, csiName string) error {
	owner, ok := parseDescription(description)
	if !ok {
		return ErrNotManaged
	}

	if owner != csiName {
		return fmt.Errorf("%w: owned by %q", ErrNotManaged, owner)
	}

	return nil
}

func mapNotFound(err error) error {
	if errors.Is(err, targetserver.ErrNotFound) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}

	return err
}

func initiatorIQNs(ids []targetserver.InitiatorID) []string {
	var iqns []string

	for _, id := range ids {
		if id.IsIQN() {
			iqns = append(iqns, id.Value)
		}
	}

	return iqns
}

func joinInitiatorIDs(ids []targetserver.InitiatorID) string {
	s := make([]string, 0, len(ids))
	for _, id := range ids {
		s = append(s, id.String())
	}

	return strings.Join(s, ", ")
}

func clampInt64(u uint64) int64 {
	if u > math.MaxInt64 {
		return math.MaxInt64
	}

	return int64(u)
}
