package volume

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestValidateName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		ok    bool
	}{
		{name: "kubernetes pvc name", input: "pvc-0b5f6d1e-2c3a-4b5c-8d9e-0f1a2b3c4d5e", ok: true},
		{name: "single char", input: "a", ok: true},
		{name: "63 chars", input: strings.Repeat("a", 63), ok: true},
		{name: "64 chars", input: strings.Repeat("a", 64), ok: false},
		{name: "empty", input: "", ok: false},
		{name: "upper case", input: "PVC-1", ok: false},
		{name: "leading hyphen", input: "-pvc", ok: false},
		{name: "trailing hyphen", input: "pvc-", ok: false},
		{name: "path traversal", input: `..\pvc`, ok: false},
		{name: "dot", input: "pvc.1", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := validateName(tt.input)
			if (err == nil) != tt.ok {
				t.Errorf("validateName(%q) error = %v, want ok = %v", tt.input, err, tt.ok)
			}

			if err != nil && !errors.Is(err, ErrInvalidArgument) {
				t.Errorf("error = %v, want ErrInvalidArgument", err)
			}
		})
	}
}

func TestValidatePoolName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input string
		ok    bool
	}{
		{input: "default", ok: true},
		{input: "ssd-01", ok: true},
		{input: strings.Repeat("a", 20), ok: true},
		{input: strings.Repeat("a", 21), ok: false},
		{input: "", ok: false},
		{input: "Default", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()

			if err := validatePoolName(tt.input); (err == nil) != tt.ok {
				t.Errorf("validatePoolName(%q) error = %v, want ok = %v", tt.input, err, tt.ok)
			}
		})
	}
}

func TestValidateCSIName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		ok    bool
	}{
		{name: "pvc name", input: "pvc-0b5f6d1e", ok: true},
		{name: "128 bytes", input: strings.Repeat("a", 128), ok: true},
		{name: "129 bytes", input: strings.Repeat("a", 129), ok: false},
		{name: "empty", input: "", ok: false},
		{name: "newline", input: "pvc\nname=evil", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if err := validateCSIName(tt.input); (err == nil) != tt.ok {
				t.Errorf("validateCSIName(%q) error = %v, want ok = %v", tt.input, err, tt.ok)
			}
		})
	}
}

func TestValidateIQN(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		ok    bool
	}{
		{name: "ubuntu", input: "iqn.2004-10.com.ubuntu:01:8f3a1b2c3d4e", ok: true},
		{name: "without suffix", input: "iqn.1993-08.org.debian", ok: true},
		{name: "upper case", input: "IQN.1993-08.ORG.DEBIAN:01:ABC", ok: true},
		{name: "eui", input: "eui.02004567A425678D", ok: true},
		{name: "naa 64bit", input: "naa.52004567BA64678D", ok: true},
		{name: "naa 128bit", input: "naa.62004567BA64678D0123456789ABCDEF", ok: true},
		{name: "too long", input: "iqn.2004-10.com.ubuntu:" + strings.Repeat("a", 201), ok: false},
		{name: "space", input: "iqn.2004-10.com.ubuntu:01 a", ok: false},
		{name: "semicolon", input: "iqn.2004-10.com.ubuntu:01;Remove-Item", ok: true},
		{name: "not an iqn", input: "192.0.2.1", ok: false},
		{name: "empty", input: "", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if err := validateIQN(tt.input); (err == nil) != tt.ok {
				t.Errorf("validateIQN(%q) error = %v, want ok = %v", tt.input, err, tt.ok)
			}
		})
	}
}

func TestValidatePoolPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		ok    bool
	}{
		{name: "nested", input: `D:\iSCSIVirtualDisks\csi`, ok: true},
		{name: "trailing separator", input: `D:\csi\`, ok: true},
		{name: "drive root", input: `D:\`, ok: true},
		{name: "relative", input: `csi\disks`, ok: false},
		{name: "unc", input: `\\server\share`, ok: false},
		{name: "drive relative", input: `D:csi`, ok: false},
		{name: "parent", input: `D:\csi\..\windows`, ok: false},
		{name: "empty segment", input: `D:\csi\\disks`, ok: false},
		{name: "forward slash", input: `D:\csi/disks`, ok: false},
		{name: "stream", input: `D:\csi:stream`, ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if err := validatePoolPath(tt.input); (err == nil) != tt.ok {
				t.Errorf("validatePoolPath(%q) error = %v, want ok = %v", tt.input, err, tt.ok)
			}
		})
	}
}

func TestCapacityBytes(t *testing.T) {
	t.Parallel()

	const maxBytes = 1 << 40

	tests := []struct {
		name      string
		requested int64
		want      uint64
		wantErr   error
	}{
		{name: "zero uses minimum", requested: 0, want: minCapacityBytes},
		{name: "below minimum", requested: 1, want: minCapacityBytes},
		{name: "exact MiB", requested: 1 << 30, want: 1 << 30},
		{name: "rounds up to MiB", requested: 1<<30 + 1, want: 1<<30 + mib},
		{name: "maximum", requested: maxBytes, want: maxBytes},
		{name: "above maximum", requested: maxBytes + 1, wantErr: ErrOutOfRange},
		{name: "overflow", requested: math.MaxInt64, wantErr: ErrOutOfRange},
		{name: "negative", requested: -1, wantErr: ErrInvalidArgument},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := capacityBytes(tt.requested, maxBytes)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("capacityBytes(%d) error = %v, want %v", tt.requested, err, tt.wantErr)
			}

			if got != tt.want {
				t.Errorf("capacityBytes(%d) = %d, want %d", tt.requested, got, tt.want)
			}
		})
	}
}

func TestFormatAndParseDescription(t *testing.T) {
	t.Parallel()

	desc := formatDescription("pvc-1")
	if want := "csi-winsrv-iscsi/v1 name=pvc-1"; desc != want {
		t.Errorf("formatDescription() = %q, want %q", desc, want)
	}

	got, ok := parseDescription(desc)
	if !ok || got != "pvc-1" {
		t.Errorf("parseDescription(%q) = %q, %v, want pvc-1, true", desc, got, ok)
	}
}

func TestParseDescription_Unmanaged(t *testing.T) {
	t.Parallel()

	for _, desc := range []string{"", "user created target", "csi-winsrv-iscsi/v1 name=", "csi-winsrv-iscsi/v2 name=x"} {
		if got, ok := parseDescription(desc); ok {
			t.Errorf("parseDescription(%q) = %q, true, want false", desc, got)
		}
	}
}

func TestDiskPath(t *testing.T) {
	t.Parallel()

	for _, pool := range []string{`D:\csi`, `D:\csi\`} {
		if got, want := diskPath(pool, "pvc-1"), `D:\csi\pvc-1.vhdx`; got != want {
			t.Errorf("diskPath(%q) = %q, want %q", pool, got, want)
		}
	}
}

func TestClampInt64(t *testing.T) {
	t.Parallel()

	if got := clampInt64(1 << 30); got != 1<<30 {
		t.Errorf("clampInt64(1<<30) = %d", got)
	}

	if got := clampInt64(math.MaxUint64); got != math.MaxInt64 {
		t.Errorf("clampInt64(MaxUint64) = %d, want MaxInt64", got)
	}
}
