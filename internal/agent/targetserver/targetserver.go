// Package targetserver defines the primitive operations on a Windows Server iSCSI Target Server.
package targetserver

import (
	"context"
	"errors"
	"strings"

	"github.com/bear-san/csi-winsrv-iscsi/internal/chap"
)

var (
	// ErrNotFound is returned when the requested virtual disk or target does not exist.
	ErrNotFound = errors.New("not found")
	// ErrAlreadyExists is returned when creating a virtual disk, file, or target that already exists.
	ErrAlreadyExists = errors.New("already exists")
	// ErrPrerequisite is returned when the iSCSI Target Server role is not usable on the host.
	ErrPrerequisite = errors.New("prerequisite not satisfied")
)

// DiskType is the allocation type of a VHDX file.
type DiskType string

const (
	// DiskTypeDynamic is a dynamically expanding VHDX.
	DiskTypeDynamic DiskType = "Dynamic"
	// DiskTypeFixed is a fully allocated VHDX.
	DiskTypeFixed DiskType = "Fixed"
	// DiskTypeDifferencing is a differencing VHDX.
	DiskTypeDifferencing DiskType = "Differencing"
)

// InitiatorMethodIQN is the InitiatorIds method that identifies an initiator by its IQN.
const InitiatorMethodIQN = "IQN"

// VirtualDisk is an iSCSI virtual disk (IscsiVirtualDisk).
type VirtualDisk struct {
	Path        string   `json:"path"`
	SizeBytes   uint64   `json:"sizeBytes,string"`
	Description string   `json:"description"`
	DiskType    DiskType `json:"diskType"`
}

// InitiatorID is an entry of a target's InitiatorIds, such as IQN:iqn.1993-08.org.debian:01:abc.
type InitiatorID struct {
	Method string `json:"method"`
	Value  string `json:"value"`
}

// String returns the "Method:Value" form accepted by Set-IscsiServerTarget.
func (i InitiatorID) String() string {
	return i.Method + ":" + i.Value
}

// IsIQN reports whether the entry identifies an initiator by IQN.
func (i InitiatorID) IsIQN() bool {
	return strings.EqualFold(i.Method, InitiatorMethodIQN)
}

// LUNMapping is a virtual disk mapped to a target.
type LUNMapping struct {
	Path string `json:"path"`
	LUN  uint32 `json:"lun"`
}

// Target is an iSCSI target (IscsiServerTarget).
type Target struct {
	Name         string        `json:"name"`
	IQN          string        `json:"iqn"`
	Description  string        `json:"description"`
	InitiatorIDs []InitiatorID `json:"initiatorIds"`
	LUNMappings  []LUNMapping  `json:"lunMappings"`
	Connected    bool          `json:"connected"`
	// ChapEnabled and ReverseChapEnabled report the CHAP settings; the credentials cannot be read back.
	ChapEnabled        bool `json:"chapEnabled"`
	ReverseChapEnabled bool `json:"reverseChapEnabled"`
}

// Portal is an address the iSCSI Target Server listens on.
type Portal struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
}

// NewVirtualDiskOptions are the parameters of [Client.NewVirtualDisk].
type NewVirtualDiskOptions struct {
	Path        string
	SizeBytes   uint64
	Description string
	Fixed       bool
}

// Client performs primitive operations on the iSCSI Target Server.
//
// Methods do not compose operations; callers own idempotency and ordering.
// Paths and target names are compared case-insensitively, as Windows does.
type Client interface {
	// CheckPrerequisites returns ErrPrerequisite if the iSCSI Target Server cannot be managed.
	CheckPrerequisites(ctx context.Context) error
	// GetPortals returns the enabled portals of the iSCSI Target Server.
	GetPortals(ctx context.Context) ([]Portal, error)

	// GetVirtualDisk returns ErrNotFound if no virtual disk has the path.
	GetVirtualDisk(ctx context.Context, path string) (*VirtualDisk, error)
	// NewVirtualDisk returns ErrAlreadyExists if a file already exists at the path.
	NewVirtualDisk(ctx context.Context, opts NewVirtualDiskOptions) (*VirtualDisk, error)
	// RemoveVirtualDisk removes the virtual disk object but leaves its file. Returns ErrNotFound if absent.
	RemoveVirtualDisk(ctx context.Context, path string) error
	// DeleteFile deletes a file. Succeeds if the file does not exist.
	DeleteFile(ctx context.Context, path string) error
	// ResizeVirtualDisk changes the size of a virtual disk. Returns ErrNotFound if absent.
	ResizeVirtualDisk(ctx context.Context, path string, sizeBytes uint64) error
	// ListVirtualDisks returns every virtual disk on the server.
	ListVirtualDisks(ctx context.Context) ([]VirtualDisk, error)
	// GetFreeSpace returns the bytes available on the volume that holds path.
	GetFreeSpace(ctx context.Context, path string) (uint64, error)

	// GetTarget returns ErrNotFound if no target has the name.
	GetTarget(ctx context.Context, name string) (*Target, error)
	// NewTarget creates a target that no initiator can access. Returns ErrAlreadyExists if present.
	NewTarget(ctx context.Context, name, description string) (*Target, error)
	// SetTargetInitiators replaces the target's whole InitiatorIds list. Returns ErrNotFound if absent.
	SetTargetInitiators(ctx context.Context, name string, ids []InitiatorID) error
	// SetTargetChap makes the target require CHAP as auth says, or disables CHAP for the zero Auth.
	// Returns ErrNotFound if absent.
	SetTargetChap(ctx context.Context, name string, auth chap.Auth) error
	// RemoveTarget returns ErrNotFound if absent.
	RemoveTarget(ctx context.Context, name string) error
	// ListTargets returns every target on the server.
	ListTargets(ctx context.Context) ([]Target, error)

	// AddLUNMapping maps a virtual disk to a target. Returns ErrNotFound if either is absent.
	AddLUNMapping(ctx context.Context, targetName, path string, lun uint32) error
	// RemoveLUNMapping unmaps a virtual disk from a target. Returns ErrNotFound if either is absent.
	RemoveLUNMapping(ctx context.Context, targetName, path string) error
}
