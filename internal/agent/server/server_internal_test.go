package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/volume"
)

func TestCodeOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		err  error
		want codes.Code
	}{
		{err: volume.ErrInvalidArgument, want: codes.InvalidArgument},
		{err: volume.ErrOutOfRange, want: codes.OutOfRange},
		{err: volume.ErrAlreadyExists, want: codes.AlreadyExists},
		{err: fmt.Errorf("%w: %w", volume.ErrAlreadyExists, volume.ErrNotManaged), want: codes.AlreadyExists},
		{err: volume.ErrNotFound, want: codes.NotFound},
		{err: volume.ErrNotManaged, want: codes.FailedPrecondition},
		{err: volume.ErrFailedPrecondition, want: codes.FailedPrecondition},
		{err: fmt.Errorf("op: %w", context.DeadlineExceeded), want: codes.DeadlineExceeded},
		{err: context.Canceled, want: codes.Canceled},
		{err: errors.New("boom"), want: codes.Internal},
	}

	for _, tt := range tests {
		t.Run(tt.err.Error(), func(t *testing.T) {
			t.Parallel()

			if got := codeOf(tt.err); got != tt.want {
				t.Errorf("codeOf(%v) = %s, want %s", tt.err, got, tt.want)
			}
		})
	}
}

func TestToStatus(t *testing.T) {
	t.Parallel()

	if err := toStatus(nil); err != nil {
		t.Errorf("toStatus(nil) = %v", err)
	}

	original := status.Error(codes.Aborted, "busy")
	if got := toStatus(original); !errors.Is(got, original) {
		t.Errorf("toStatus(status) = %v, want it unchanged", got)
	}

	got := toStatus(fmt.Errorf("create: %w", volume.ErrNotFound))
	if status.Code(got) != codes.NotFound || status.Convert(got).Message() != "create: volume not found" {
		t.Errorf("toStatus() = %v", got)
	}
}

func TestToVhdType(t *testing.T) {
	t.Parallel()

	tests := map[targetserver.DiskType]agentv1.VhdType{
		targetserver.DiskTypeDynamic:      agentv1.VhdType_VHD_TYPE_DYNAMIC,
		targetserver.DiskTypeFixed:        agentv1.VhdType_VHD_TYPE_FIXED,
		targetserver.DiskTypeDifferencing: agentv1.VhdType_VHD_TYPE_UNSPECIFIED,
		"":                                agentv1.VhdType_VHD_TYPE_UNSPECIFIED,
	}

	for in, want := range tests {
		if got := toVhdType(in); got != want {
			t.Errorf("toVhdType(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestFromVhdType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   agentv1.VhdType
		want targetserver.DiskType
		code codes.Code
	}{
		{in: agentv1.VhdType_VHD_TYPE_UNSPECIFIED, want: "", code: codes.OK},
		{in: agentv1.VhdType_VHD_TYPE_DYNAMIC, want: targetserver.DiskTypeDynamic, code: codes.OK},
		{in: agentv1.VhdType_VHD_TYPE_FIXED, want: targetserver.DiskTypeFixed, code: codes.OK},
		{in: agentv1.VhdType(42), want: "", code: codes.InvalidArgument},
	}

	for _, tt := range tests {
		got, err := fromVhdType(tt.in)
		if got != tt.want || status.Code(err) != tt.code {
			t.Errorf("fromVhdType(%d) = %q, %v, want %q, %s", tt.in, got, err, tt.want, tt.code)
		}
	}
}

func TestToProtoVolume(t *testing.T) {
	t.Parallel()

	v := &volume.Volume{
		Pool:          "default",
		Name:          "pvc-1",
		CSIName:       "pvc-1",
		CapacityBytes: 1 << 30,
		DiskType:      targetserver.DiskTypeFixed,
		TargetIQN:     "iqn.1991-05.com.microsoft:t",
		Portals:       []string{"192.0.2.10:3260"},
		LUN:           0,
		InitiatorIQNs: []string{"iqn.2004-10.com.ubuntu:01:a"},
		Connected:     true,
	}

	got := toProtoVolume(v)
	if got.GetPool() != v.Pool || got.GetName() != v.Name || got.GetCsiName() != v.CSIName ||
		got.GetCapacityBytes() != v.CapacityBytes || got.GetVhdType() != agentv1.VhdType_VHD_TYPE_FIXED ||
		got.GetTargetIqn() != v.TargetIQN || len(got.GetPortals()) != 1 || got.GetLun() != 0 ||
		len(got.GetInitiatorIqns()) != 1 || !got.GetConnected() {
		t.Errorf("toProtoVolume() = %v", got)
	}
}

func TestKeyLocks(t *testing.T) {
	t.Parallel()

	l := keyLocks{held: map[string]struct{}{}}

	release, ok := l.tryLock("a")
	if !ok {
		t.Fatal("tryLock(a) = false on a free key")
	}

	if _, ok = l.tryLock("a"); ok {
		t.Error("tryLock(a) = true while held")
	}

	releaseB, ok := l.tryLock("b")
	if !ok {
		t.Error("tryLock(b) = false, want keys to be independent")
	}

	release()
	releaseB()

	if _, ok = l.tryLock("a"); !ok {
		t.Error("tryLock(a) = false after release")
	}
}

func TestWithSlot(t *testing.T) {
	t.Parallel()

	s := &Server{slots: make(chan struct{}, 1), logger: slog.New(slog.DiscardHandler)}

	got, err := withSlot(t.Context(), s, func(context.Context) (int, error) { return 1, nil })
	if err != nil || got != 1 {
		t.Fatalf("withSlot() = %d, %v", got, err)
	}

	if len(s.slots) != 0 {
		t.Fatal("slot was not released")
	}

	s.slots <- struct{}{}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	called := false

	_, err = withSlot(ctx, s, func(context.Context) (int, error) {
		called = true

		return 0, nil
	})
	if !errors.Is(err, context.Canceled) || called {
		t.Errorf("withSlot() with no free slot = %v, called = %v; want context.Canceled without calling", err, called)
	}
}

func TestNew_DefaultConcurrency(t *testing.T) {
	t.Parallel()

	s := New(nil, slog.New(slog.DiscardHandler), Config{})
	if cap(s.slots) != defaultMaxConcurrentOperations {
		t.Errorf("slots = %d, want %d", cap(s.slots), defaultMaxConcurrentOperations)
	}

	if err := s.Drain(t.Context()); err != nil {
		t.Errorf("Drain() with no operations error = %v", err)
	}
}
