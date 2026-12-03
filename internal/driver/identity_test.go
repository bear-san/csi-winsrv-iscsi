package driver_test

import (
	"testing"

	"github.com/container-storage-interface/spec/lib/go/csi"

	"github.com/bear-san/csi-winsrv-iscsi/internal/driver"
)

func TestIdentity(t *testing.T) {
	t.Parallel()

	for _, controller := range []bool{true, false} {
		id := driver.NewIdentity("winsrv-iscsi.csi.in-forest.cloud", "v0.1.0", controller)

		info, err := id.GetPluginInfo(t.Context(), &csi.GetPluginInfoRequest{})
		if err != nil || info.GetName() != "winsrv-iscsi.csi.in-forest.cloud" || info.GetVendorVersion() != "v0.1.0" {
			t.Errorf("GetPluginInfo() = %v, %v", info, err)
		}

		caps, err := id.GetPluginCapabilities(t.Context(), &csi.GetPluginCapabilitiesRequest{})
		if err != nil {
			t.Fatal(err)
		}

		hasController := len(caps.GetCapabilities()) == 1 &&
			caps.GetCapabilities()[0].GetService().GetType() == csi.PluginCapability_Service_CONTROLLER_SERVICE
		if hasController != controller {
			t.Errorf("GetPluginCapabilities() = %v, want controller service = %v", caps, controller)
		}

		probe, err := id.Probe(t.Context(), &csi.ProbeRequest{})
		if err != nil || !probe.GetReady().GetValue() {
			t.Errorf("Probe() = %v, %v", probe, err)
		}
	}
}
