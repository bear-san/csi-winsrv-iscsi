package targetserver_test

import (
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/agent/targetserver"
)

func TestInitiatorID_String(t *testing.T) {
	t.Parallel()

	id := targetserver.InitiatorID{Method: "IQN", Value: "iqn.1993-08.org.debian:01:abc"}
	if got, want := id.String(), "IQN:iqn.1993-08.org.debian:01:abc"; got != want {
		t.Errorf("String() = %q, want %q", got, want)
	}
}

func TestInitiatorID_IsIQN(t *testing.T) {
	t.Parallel()

	tests := []struct {
		method string
		want   bool
	}{
		{method: "IQN", want: true},
		{method: "iqn", want: true},
		{method: "Iqn", want: true},
		{method: "IPAddress", want: false},
		{method: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			t.Parallel()

			id := targetserver.InitiatorID{Method: tt.method, Value: "x"}
			if got := id.IsIQN(); got != tt.want {
				t.Errorf("IsIQN() = %v, want %v", got, tt.want)
			}
		})
	}
}
