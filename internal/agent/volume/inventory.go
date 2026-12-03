package volume

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
)

// Capacity is the space available for new volumes in a pool.
type Capacity struct {
	AvailableBytes     int64
	MaximumVolumeBytes int64
	MinimumVolumeBytes int64
}

// Expand grows the volume's virtual disk to at least requested bytes.
//
// It does nothing when the disk is already large enough, so a retry after success, or a request
// smaller than the current size, returns the volume unchanged; virtual disks are never shrunk.
func (m *Manager) Expand(ctx context.Context, poolName, name string, requested int64) (*Volume, error) {
	pool, err := m.resolve(poolName, name)
	if err != nil {
		return nil, err
	}

	size, err := capacityBytes(requested, m.maxCap)
	if err != nil {
		return nil, err
	}

	v, _, err := m.load(ctx, pool, name)
	if err != nil {
		return nil, err
	}

	if uint64(v.CapacityBytes) >= size { //nolint:gosec // load never returns a negative capacity.
		return v, nil
	}

	path := diskPath(pool.Path, name)

	// Whether a disk that an initiator is logged in to can be grown is design doc V15.
	err = m.client.ResizeVirtualDisk(ctx, path, size)
	if err != nil {
		return nil, mapNotFound(fmt.Errorf("resize virtual disk %s: %w", path, err))
	}

	v.CapacityBytes = clampInt64(size)

	return v, nil
}

// List returns every fully provisioned volume in the configured pools, ordered by pool and name.
//
// Resources without the management description, and half-created volumes, are left out.
func (m *Manager) List(ctx context.Context) ([]Volume, error) {
	targets, err := m.client.ListTargets(ctx)
	if err != nil {
		return nil, fmt.Errorf("list targets: %w", err)
	}

	disks, err := m.client.ListVirtualDisks(ctx)
	if err != nil {
		return nil, fmt.Errorf("list virtual disks: %w", err)
	}

	byPath := make(map[string]targetserver.VirtualDisk, len(disks))
	for _, d := range disks {
		byPath[strings.ToLower(d.Path)] = d
	}

	vols := make([]Volume, 0, len(targets))

	for i := range targets {
		if v, ok := m.volumeOf(&targets[i], byPath); ok {
			vols = append(vols, v)
		}
	}

	slices.SortFunc(vols, func(a, b Volume) int {
		return cmp.Or(cmp.Compare(a.Pool, b.Pool), cmp.Compare(a.Name, b.Name))
	})

	return vols, nil
}

// Capacity reports the free space of the pool's volume and the volume size limits.
func (m *Manager) Capacity(ctx context.Context, poolName string) (*Capacity, error) {
	pool, err := m.resolvePool(poolName)
	if err != nil {
		return nil, err
	}

	free, err := m.client.GetFreeSpace(ctx, pool.Path)
	if err != nil {
		return nil, fmt.Errorf("get free space of %s: %w", pool.Path, err)
	}

	return &Capacity{
		AvailableBytes:     clampInt64(free),
		MaximumVolumeBytes: m.maxCap,
		MinimumVolumeBytes: minCapacityBytes,
	}, nil
}

func (m *Manager) volumeOf(t *targetserver.Target, disks map[string]targetserver.VirtualDisk) (Volume, bool) {
	csiName, ok := parseDescription(t.Description)
	if !ok || validateName(t.Name) != nil || len(t.LUNMappings) != 1 || t.LUNMappings[0].LUN != LUN {
		return Volume{}, false
	}

	mapped := t.LUNMappings[0].Path

	poolIdx := slices.IndexFunc(m.pools, func(p Pool) bool {
		return strings.EqualFold(diskPath(p.Path, t.Name), mapped)
	})
	if poolIdx < 0 {
		return Volume{}, false
	}

	d, ok := disks[strings.ToLower(mapped)]
	if !ok || checkOwner(d.Description, csiName) != nil {
		return Volume{}, false
	}

	return Volume{
		Pool:          m.pools[poolIdx].Name,
		Name:          t.Name,
		CSIName:       csiName,
		CapacityBytes: clampInt64(d.SizeBytes),
		DiskType:      d.DiskType,
		TargetIQN:     t.IQN,
		Portals:       slices.Clone(m.portals),
		LUN:           LUN,
		InitiatorIQNs: initiatorIQNs(t.InitiatorIDs),
		Connected:     t.Connected,
	}, true
}
