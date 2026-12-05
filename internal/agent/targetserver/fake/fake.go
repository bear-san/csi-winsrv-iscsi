// Package fake provides an in-memory [targetserver.Client] for tests and development.
package fake

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

// Op identifies a [targetserver.Client] method.
type Op string

// Operations of [targetserver.Client].
const (
	OpCheckPrerequisites  Op = "CheckPrerequisites"
	OpGetPortals          Op = "GetPortals"
	OpGetVirtualDisk      Op = "GetVirtualDisk"
	OpNewVirtualDisk      Op = "NewVirtualDisk"
	OpRemoveVirtualDisk   Op = "RemoveVirtualDisk"
	OpDeleteFile          Op = "DeleteFile"
	OpResizeVirtualDisk   Op = "ResizeVirtualDisk"
	OpListVirtualDisks    Op = "ListVirtualDisks"
	OpGetFreeSpace        Op = "GetFreeSpace"
	OpListTargets         Op = "ListTargets"
	OpGetTarget           Op = "GetTarget"
	OpNewTarget           Op = "NewTarget"
	OpSetTargetInitiators Op = "SetTargetInitiators"
	OpSetTargetChap       Op = "SetTargetChap"
	OpRemoveTarget        Op = "RemoveTarget"
	OpAddLUNMapping       Op = "AddLUNMapping"
	OpRemoveLUNMapping    Op = "RemoveLUNMapping"
)

// Hook runs before every operation. A non-nil error fails the operation without changing state.
type Hook func(ctx context.Context, op Op) error

// Client is an in-memory iSCSI Target Server.
//
// It mirrors the real server where callers depend on it: removing a virtual disk leaves its file,
// and creating a virtual disk over an existing file fails.
type Client struct {
	mu      sync.Mutex
	disks   map[string]targetserver.VirtualDisk
	files   map[string]struct{}
	targets map[string]targetserver.Target
	auths   map[string]chap.Auth
	portals []targetserver.Portal
	free    uint64
	errs    map[Op]error
	hook    Hook
	calls   []Op
}

var _ targetserver.Client = (*Client)(nil)

// New returns an empty server that listens on the given portals.
func New(portals ...targetserver.Portal) *Client {
	return &Client{
		disks:   map[string]targetserver.VirtualDisk{},
		files:   map[string]struct{}{},
		targets: map[string]targetserver.Target{},
		auths:   map[string]chap.Auth{},
		portals: slices.Clone(portals),
		errs:    make(map[Op]error),
	}
}

// SetError makes every call of op fail with err until it is reset with a nil err.
func (c *Client) SetError(op Op, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err == nil {
		delete(c.errs, op)

		return
	}

	c.errs[op] = err
}

// SetHook installs a hook that runs before every operation.
func (c *Client) SetHook(hook Hook) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.hook = hook
}

// SetConnected sets whether an initiator has a session to the target.
func (c *Client) SetConnected(name string, connected bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(name)
	if t, ok := c.targets[key]; ok {
		t.Connected = connected
		c.targets[key] = t
	}
}

// SetFreeSpace sets the bytes GetFreeSpace reports for every path.
func (c *Client) SetFreeSpace(bytes uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.free = bytes
}

// PutFile creates a file that no virtual disk refers to.
func (c *Client) PutFile(path string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.files[normalize(path)] = struct{}{}
}

// FileExists reports whether a file exists at the path.
func (c *Client) FileExists(path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	_, ok := c.files[normalize(path)]

	return ok
}

// Calls returns the operations called so far, in order.
func (c *Client) Calls() []Op {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.calls)
}

// CheckPrerequisites implements [targetserver.Client].
func (c *Client) CheckPrerequisites(ctx context.Context) error {
	return c.begin(ctx, OpCheckPrerequisites)
}

// GetPortals implements [targetserver.Client].
func (c *Client) GetPortals(ctx context.Context) ([]targetserver.Portal, error) {
	if err := c.begin(ctx, OpGetPortals); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.portals), nil
}

// GetVirtualDisk implements [targetserver.Client].
func (c *Client) GetVirtualDisk(ctx context.Context, path string) (*targetserver.VirtualDisk, error) {
	if err := c.begin(ctx, OpGetVirtualDisk); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	d, ok := c.disks[normalize(path)]
	if !ok {
		return nil, fmt.Errorf("virtual disk %q: %w", path, targetserver.ErrNotFound)
	}

	return &d, nil
}

// NewVirtualDisk implements [targetserver.Client].
func (c *Client) NewVirtualDisk(
	ctx context.Context,
	opts targetserver.NewVirtualDiskOptions,
) (*targetserver.VirtualDisk, error) {
	if err := c.begin(ctx, OpNewVirtualDisk); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(opts.Path)
	if _, ok := c.files[key]; ok {
		return nil, fmt.Errorf("file %q: %w", opts.Path, targetserver.ErrAlreadyExists)
	}

	diskType := targetserver.DiskTypeDynamic
	if opts.Fixed {
		diskType = targetserver.DiskTypeFixed
	}

	d := targetserver.VirtualDisk{
		Path:        opts.Path,
		SizeBytes:   opts.SizeBytes,
		Description: opts.Description,
		DiskType:    diskType,
	}
	c.disks[key] = d
	c.files[key] = struct{}{}

	return &d, nil
}

// RemoveVirtualDisk implements [targetserver.Client].
func (c *Client) RemoveVirtualDisk(ctx context.Context, path string) error {
	if err := c.begin(ctx, OpRemoveVirtualDisk); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(path)
	if _, ok := c.disks[key]; !ok {
		return fmt.Errorf("virtual disk %q: %w", path, targetserver.ErrNotFound)
	}

	delete(c.disks, key)

	return nil
}

// DeleteFile implements [targetserver.Client].
func (c *Client) DeleteFile(ctx context.Context, path string) error {
	if err := c.begin(ctx, OpDeleteFile); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.files, normalize(path))

	return nil
}

// ResizeVirtualDisk implements [targetserver.Client].
func (c *Client) ResizeVirtualDisk(ctx context.Context, path string, sizeBytes uint64) error {
	if err := c.begin(ctx, OpResizeVirtualDisk); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(path)

	d, ok := c.disks[key]
	if !ok {
		return fmt.Errorf("virtual disk %q: %w", path, targetserver.ErrNotFound)
	}

	d.SizeBytes = sizeBytes
	c.disks[key] = d

	return nil
}

// ListVirtualDisks implements [targetserver.Client].
func (c *Client) ListVirtualDisks(ctx context.Context) ([]targetserver.VirtualDisk, error) {
	if err := c.begin(ctx, OpListVirtualDisks); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	disks := make([]targetserver.VirtualDisk, 0, len(c.disks))
	for _, key := range slices.Sorted(maps.Keys(c.disks)) {
		disks = append(disks, c.disks[key])
	}

	return disks, nil
}

// GetFreeSpace implements [targetserver.Client].
func (c *Client) GetFreeSpace(ctx context.Context, _ string) (uint64, error) {
	if err := c.begin(ctx, OpGetFreeSpace); err != nil {
		return 0, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	return c.free, nil
}

// ListTargets implements [targetserver.Client].
func (c *Client) ListTargets(ctx context.Context) ([]targetserver.Target, error) {
	if err := c.begin(ctx, OpListTargets); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	targets := make([]targetserver.Target, 0, len(c.targets))
	for _, key := range slices.Sorted(maps.Keys(c.targets)) {
		targets = append(targets, *cloneTarget(c.targets[key]))
	}

	return targets, nil
}

// GetTarget implements [targetserver.Client].
func (c *Client) GetTarget(ctx context.Context, name string) (*targetserver.Target, error) {
	if err := c.begin(ctx, OpGetTarget); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	t, ok := c.targets[normalize(name)]
	if !ok {
		return nil, fmt.Errorf("target %q: %w", name, targetserver.ErrNotFound)
	}

	return cloneTarget(t), nil
}

// NewTarget implements [targetserver.Client].
func (c *Client) NewTarget(ctx context.Context, name, description string) (*targetserver.Target, error) {
	if err := c.begin(ctx, OpNewTarget); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(name)
	if _, ok := c.targets[key]; ok {
		return nil, fmt.Errorf("target %q: %w", name, targetserver.ErrAlreadyExists)
	}

	t := targetserver.Target{
		Name:        name,
		IQN:         "iqn.1991-05.com.microsoft:fake-" + key + "-target",
		Description: description,
	}
	c.targets[key] = t

	return cloneTarget(t), nil
}

// SetTargetInitiators implements [targetserver.Client].
func (c *Client) SetTargetInitiators(ctx context.Context, name string, ids []targetserver.InitiatorID) error {
	if err := c.begin(ctx, OpSetTargetInitiators); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(name)

	t, ok := c.targets[key]
	if !ok {
		return fmt.Errorf("target %q: %w", name, targetserver.ErrNotFound)
	}

	t.InitiatorIDs = slices.Clone(ids)
	c.targets[key] = t

	return nil
}

// SetTargetChap implements [targetserver.Client].
func (c *Client) SetTargetChap(ctx context.Context, name string, auth chap.Auth) error {
	if err := c.begin(ctx, OpSetTargetChap); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(name)

	t, ok := c.targets[key]
	if !ok {
		return fmt.Errorf("target %q: %w", name, targetserver.ErrNotFound)
	}

	t.ChapEnabled = auth.Enabled()
	t.ReverseChapEnabled = auth.Mutual()
	c.targets[key] = t
	c.auths[key] = auth

	return nil
}

// Chap returns the CHAP credentials last set on the target, which the real server cannot report.
func (c *Client) Chap(name string) chap.Auth {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.auths[normalize(name)]
}

// RemoveTarget implements [targetserver.Client].
func (c *Client) RemoveTarget(ctx context.Context, name string) error {
	if err := c.begin(ctx, OpRemoveTarget); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(name)
	if _, ok := c.targets[key]; !ok {
		return fmt.Errorf("target %q: %w", name, targetserver.ErrNotFound)
	}

	delete(c.targets, key)
	delete(c.auths, key)

	return nil
}

// AddLUNMapping implements [targetserver.Client].
func (c *Client) AddLUNMapping(ctx context.Context, targetName, path string, lun uint32) error {
	if err := c.begin(ctx, OpAddLUNMapping); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(targetName)

	t, ok := c.targets[key]
	if !ok {
		return fmt.Errorf("target %q: %w", targetName, targetserver.ErrNotFound)
	}

	if _, diskFound := c.disks[normalize(path)]; !diskFound {
		return fmt.Errorf("virtual disk %q: %w", path, targetserver.ErrNotFound)
	}

	for _, m := range t.LUNMappings {
		if m.LUN == lun || strings.EqualFold(m.Path, path) {
			return fmt.Errorf("mapping of %q to %q: %w", path, targetName, targetserver.ErrAlreadyExists)
		}
	}

	t.LUNMappings = append(t.LUNMappings, targetserver.LUNMapping{Path: path, LUN: lun})
	c.targets[key] = t

	return nil
}

// RemoveLUNMapping implements [targetserver.Client].
func (c *Client) RemoveLUNMapping(ctx context.Context, targetName, path string) error {
	if err := c.begin(ctx, OpRemoveLUNMapping); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := normalize(targetName)

	t, ok := c.targets[key]
	if !ok {
		return fmt.Errorf("target %q: %w", targetName, targetserver.ErrNotFound)
	}

	n := len(t.LUNMappings)
	t.LUNMappings = slices.DeleteFunc(t.LUNMappings, func(m targetserver.LUNMapping) bool {
		return strings.EqualFold(m.Path, path)
	})

	if len(t.LUNMappings) == n {
		return fmt.Errorf("mapping of %q to %q: %w", path, targetName, targetserver.ErrNotFound)
	}

	c.targets[key] = t

	return nil
}

func (c *Client) begin(ctx context.Context, op Op) error {
	c.mu.Lock()
	c.calls = append(c.calls, op)
	hook := c.hook
	err := c.errs[op]
	c.mu.Unlock()

	// The hook runs without the lock so that it can block until the test releases it.
	if hook != nil {
		if hookErr := hook(ctx, op); hookErr != nil {
			return hookErr
		}
	}

	if err != nil {
		return err
	}

	return ctx.Err()
}

func normalize(s string) string {
	return strings.ToLower(s)
}

func cloneTarget(t targetserver.Target) *targetserver.Target {
	t.InitiatorIDs = slices.Clone(t.InitiatorIDs)
	t.LUNMappings = slices.Clone(t.LUNMappings)

	return &t
}
