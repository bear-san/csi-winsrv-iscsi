package orphans_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient"
	agentfake "github.com/bear-san/csi-winsrv-iscsi/internal/agentclient/fake"
	"github.com/bear-san/csi-winsrv-iscsi/internal/orphans"
)

const driver = "winsrv-iscsi.csi.in-forest.cloud"

const pvList = `{
  "apiVersion": "v1",
  "kind": "List",
  "items": [
    {"metadata": {"name": "pvc-a"}, "spec": {"csi": {"driver": "winsrv-iscsi.csi.in-forest.cloud",
      "volumeHandle": "winsrv01/default/pvc-a"}}},
    {"metadata": {"name": "pvc-other"}, "spec": {"csi": {"driver": "other.csi.example.com",
      "volumeHandle": "winsrv01/default/pvc-b"}}},
    {"metadata": {"name": "local"}, "spec": {"hostPath": {"path": "/data"}}}
  ]
}`

func TestParsePersistentVolumes(t *testing.T) {
	t.Parallel()

	got, err := orphans.ParsePersistentVolumes(strings.NewReader(pvList))
	if err != nil {
		t.Fatalf("ParsePersistentVolumes() error = %v", err)
	}

	want := []orphans.PersistentVolume{
		{Name: "pvc-a", Driver: driver, VolumeHandle: "winsrv01/default/pvc-a"},
		{Name: "pvc-other", Driver: "other.csi.example.com", VolumeHandle: "winsrv01/default/pvc-b"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ParsePersistentVolumes() mismatch (-want +got):\n%s", diff)
	}
}

func TestParsePersistentVolumes_Invalid(t *testing.T) {
	t.Parallel()

	for name, data := range map[string]string{
		"not json":   "{",
		"not a list": `{"kind": "PersistentVolume"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := orphans.ParsePersistentVolumes(strings.NewReader(data)); err == nil {
				t.Error("ParsePersistentVolumes() succeeded")
			}
		})
	}
}

func newAgents(t *testing.T) (*agentclient.Set, *agentfake.Client) {
	t.Helper()

	agent := agentfake.New()

	for _, name := range []string{"pvc-a", "pvc-b"} {
		_, err := agent.CreateVolume(t.Context(), &agentv1.CreateVolumeRequest{Name: name, CsiName: name})
		if err != nil {
			t.Fatal(err)
		}
	}

	return agentclient.NewSet(map[string]agentclient.Agent{"winsrv01": {Client: agent}}), agent
}

func TestFind(t *testing.T) {
	t.Parallel()

	agents, _ := newAgents(t)
	pvs := []orphans.PersistentVolume{
		{Name: "pvc-a", Driver: driver, VolumeHandle: "winsrv01/default/pvc-a"},
		{Name: "pvc-gone", Driver: driver, VolumeHandle: "winsrv01/default/pvc-gone"},
		{Name: "pvc-elsewhere", Driver: driver, VolumeHandle: "winsrv09/default/pvc-x"},
		{Name: "pvc-foreign", Driver: driver, VolumeHandle: "not-an-id"},
		// A PV of another driver does not keep pvc-b from being an orphan.
		{Name: "pvc-other", Driver: "other.csi.example.com", VolumeHandle: "winsrv01/default/pvc-b"},
	}

	got, err := orphans.Find(t.Context(), agents, pvs, driver)
	if err != nil {
		t.Fatalf("Find() error = %v", err)
	}

	want := orphans.Report{
		Orphans: []orphans.Volume{{VolumeID: "winsrv01/default/pvc-b", CSIName: "pvc-b", CapacityBytes: 4 << 20}},
		Missing: []orphans.Missing{
			{PersistentVolume: pvs[1], Reason: "the volume does not exist or is only partly provisioned"},
			{PersistentVolume: pvs[2], Reason: "backend winsrv09 is not configured"},
			{PersistentVolume: pvs[3], Reason: "the volume handle is not a volume ID of this driver"},
		},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Find() mismatch (-want +got):\n%s", diff)
	}
}

func TestFind_AgentError(t *testing.T) {
	t.Parallel()

	agents, agent := newAgents(t)
	agent.SetError(agentfake.MethodListVolumes, status.Error(codes.Unavailable, "down"))

	_, err := orphans.Find(t.Context(), agents, nil, driver)
	if status.Code(errors.Unwrap(err)) != codes.Unavailable {
		t.Errorf("Find() error = %v, want the agent failure", err)
	}
}

func TestWrite(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	err := orphans.Write(&buf, orphans.Report{
		Orphans: []orphans.Volume{{VolumeID: "winsrv01/default/pvc-b", CSIName: "pvc-b", CapacityBytes: 1}},
		Missing: []orphans.Missing{{
			PersistentVolume: orphans.PersistentVolume{Name: "pvc-gone", VolumeHandle: "winsrv01/default/pvc-gone"},
			Reason:           "gone",
		}},
	})
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	for _, want := range []string{"ORPHANED VOLUME", "winsrv01/default/pvc-b", "PERSISTENT VOLUME", "pvc-gone", "gone"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("Write() output lacks %q:\n%s", want, buf.String())
		}
	}
}
