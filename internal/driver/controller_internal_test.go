package driver

import (
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestCapacityFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		rng  *csi.CapacityRange
		want int64
		code codes.Code
	}{
		{name: "nil", rng: nil, want: defaultCapacityBytes},
		{name: "required", rng: &csi.CapacityRange{RequiredBytes: 10 * mib}, want: 10 * mib},
		{name: "rounded up", rng: &csi.CapacityRange{RequiredBytes: 10*mib + 1}, want: 11 * mib},
		{name: "minimum", rng: &csi.CapacityRange{RequiredBytes: 1}, want: minCapacityBytes},
		{name: "limit below default", rng: &csi.CapacityRange{LimitBytes: 100 * mib}, want: 100 * mib},
		{name: "limit rounds down", rng: &csi.CapacityRange{LimitBytes: 100*mib + 1}, want: 100 * mib},
		{
			name: "limit above minimum fits",
			rng:  &csi.CapacityRange{RequiredBytes: 1, LimitBytes: minCapacityBytes},
			want: minCapacityBytes,
		},
		{name: "limit too small", rng: &csi.CapacityRange{LimitBytes: mib}, code: codes.OutOfRange},
		{
			name: "limit below required",
			rng:  &csi.CapacityRange{RequiredBytes: 2 * mib, LimitBytes: mib},
			code: codes.InvalidArgument,
		},
		{name: "negative", rng: &csi.CapacityRange{RequiredBytes: -1}, code: codes.InvalidArgument},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := capacityFor(tt.rng)
			if status.Code(err) != tt.code {
				t.Fatalf("capacityFor() error = %v, want %s", err, tt.code)
			}

			if tt.code == codes.OK && got != tt.want {
				t.Errorf("capacityFor() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestParseVhdType(t *testing.T) {
	t.Parallel()

	for _, s := range []string{"dynamic", "fixed"} {
		if _, err := parseVhdType(s); err != nil {
			t.Errorf("parseVhdType(%q) error = %v", s, err)
		}
	}

	if _, err := parseVhdType("differencing"); status.Code(err) != codes.InvalidArgument {
		t.Errorf("parseVhdType(differencing) error = %v, want InvalidArgument", err)
	}
}

func TestParseParameters_InvalidPool(t *testing.T) {
	t.Parallel()

	_, err := parseParameters(map[string]string{ParamBackend: "winsrv01", ParamPool: "D:\\csi"})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("parseParameters() error = %v, want InvalidArgument", err)
	}
}

func TestAgentError(t *testing.T) {
	t.Parallel()

	err := agentError("winsrv01", status.Error(codes.ResourceExhausted, "disk full"))
	if status.Code(err) != codes.ResourceExhausted || status.Convert(err).Message() != "backend winsrv01: disk full" {
		t.Errorf("agentError() = %v", err)
	}
}
