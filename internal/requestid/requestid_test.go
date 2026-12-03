package requestid_test

import (
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/requestid"
)

func TestNew(t *testing.T) {
	t.Parallel()

	a, b := requestid.New(), requestid.New()
	if len(a) != 16 || a == b {
		t.Errorf("New() = %q, %q, want distinct 16 hex digit IDs", a, b)
	}
}

func TestWithFrom(t *testing.T) {
	t.Parallel()

	if got := requestid.From(t.Context()); got != "" {
		t.Errorf("From(empty) = %q", got)
	}

	ctx := requestid.With(t.Context(), "abc")
	if got := requestid.From(ctx); got != "abc" {
		t.Errorf("From() = %q, want abc", got)
	}
}
