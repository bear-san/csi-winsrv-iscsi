package iqn_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/bear-san/csi-winsrv-iscsi/internal/iqn"
)

func TestValidate(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		"iqn.2004-10.com.ubuntu:01:8f3a":                  true,
		"IQN.1991-05.COM.MICROSOFT:WINSRV01-PVC-1-TARGET": true,
		"iqn.2004-10.com.ubuntu":                          true,
		"eui.0123456789abcdef":                            true,
		"naa.0123456789abcdef":                            true,
		"naa.0123456789abcdef0123456789abcdef":            true,
		"":                                                false,
		"some-fake-node-id":                               false,
		"iqn.2004-10.com.ubuntu:with space":               false,
		"iqn.04-10.com.ubuntu":                            false,
		"eui.0123":                                        false,
		"iqn.2004-10.com.ubuntu:" + strings.Repeat("a", 201): false,
	}

	for name, valid := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := iqn.Validate(name)
			if valid && err != nil {
				t.Errorf("Validate() error = %v, want nil", err)
			}

			if !valid && !errors.Is(err, iqn.ErrInvalid) {
				t.Errorf("Validate() error = %v, want ErrInvalid", err)
			}
		})
	}
}
