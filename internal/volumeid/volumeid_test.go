package volumeid_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/bear-san/csi-winsrv-iscsi/internal/volumeid"
)

func TestParse(t *testing.T) {
	t.Parallel()

	got, err := volumeid.Parse("winsrv01/default/pvc-0b5f")
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	want := volumeid.ID{Backend: "winsrv01", Pool: "default", Name: "pvc-0b5f"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Parse() mismatch (-want +got):\n%s", diff)
	}

	if got.String() != "winsrv01/default/pvc-0b5f" {
		t.Errorf("String() = %q", got.String())
	}
}

func TestParse_Invalid(t *testing.T) {
	t.Parallel()

	tests := []string{
		"",
		"reallyfakevolumeid",
		"winsrv01/pvc-1",
		"winsrv01/default/pvc-1/extra",
		"WINSRV01/default/pvc-1",
		"winsrv01/default/PVC-1",
		"winsrv01//pvc-1",
		"winsrv01/" + strings.Repeat("p", 21) + "/pvc-1",
		"winsrv01/default/" + strings.Repeat("n", 64),
		"winsrv01/default/-pvc",
	}

	for _, s := range tests {
		t.Run(s, func(t *testing.T) {
			t.Parallel()

			if _, err := volumeid.Parse(s); !errors.Is(err, volumeid.ErrInvalid) {
				t.Errorf("Parse(%q) error = %v, want ErrInvalid", s, err)
			}
		})
	}
}

func TestValidLabel(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		"winsrv01":              true,
		"a":                     true,
		strings.Repeat("a", 20): true,
		strings.Repeat("a", 21): false,
		"":                      false,
		"Winsrv":                false,
		"-a":                    false,
		"a-":                    false,
	}

	for s, want := range tests {
		if got := volumeid.ValidLabel(s); got != want {
			t.Errorf("ValidLabel(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestNameFor(t *testing.T) {
	t.Parallel()

	if got := volumeid.NameFor("pvc-0b5f"); got != "pvc-0b5f" {
		t.Errorf("NameFor(valid) = %q, want it verbatim", got)
	}

	long := strings.Repeat("Sanity", 20)
	hashed := volumeid.NameFor(long)

	if !strings.HasPrefix(hashed, "csi-") || len(hashed) != len("csi-")+32 {
		t.Errorf("NameFor(%q) = %q, want csi- and 32 hex digits", long, hashed)
	}

	if volumeid.NameFor(long) != hashed {
		t.Error("NameFor() is not deterministic")
	}

	if volumeid.NameFor(long+"x") == hashed {
		t.Error("NameFor() maps different names to the same name")
	}

	id := volumeid.ID{Backend: "b", Pool: "p", Name: hashed}
	if err := id.Validate(); err != nil {
		t.Errorf("a derived name must form a valid ID: %v", err)
	}
}
