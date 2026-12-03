// Package orphans finds volumes on the agents that no PersistentVolume refers to, and the reverse.
//
// It reads PersistentVolumes from a file rather than the Kubernetes API, so that the driver stays
// independent of the CO.
package orphans

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	agentv1 "github.com/bear-san/csi-winsrv-iscsi/api/agent/v1"
	"github.com/bear-san/csi-winsrv-iscsi/internal/agentclient"
	"github.com/bear-san/csi-winsrv-iscsi/internal/volumeid"
)

const tablePadding = 2

// PersistentVolume is the part of a PersistentVolume that refers to a CSI volume.
type PersistentVolume struct {
	Name         string
	Driver       string
	VolumeHandle string
}

// ParsePersistentVolumes reads the output of "kubectl get pv -o json".
func ParsePersistentVolumes(r io.Reader) ([]PersistentVolume, error) {
	var list struct {
		Kind  string `json:"kind"`
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				CSI *struct {
					Driver       string `json:"driver"`
					VolumeHandle string `json:"volumeHandle"`
				} `json:"csi"`
			} `json:"spec"`
		} `json:"items"`
	}

	err := json.NewDecoder(r).Decode(&list)
	if err != nil {
		return nil, fmt.Errorf("decode PersistentVolume list: %w", err)
	}

	if list.Kind != "List" && list.Kind != "PersistentVolumeList" {
		return nil, fmt.Errorf("decode PersistentVolume list: kind is %q, want List", list.Kind)
	}

	pvs := make([]PersistentVolume, 0, len(list.Items))

	for _, item := range list.Items {
		if item.Spec.CSI == nil {
			continue
		}

		pvs = append(pvs, PersistentVolume{
			Name:         item.Metadata.Name,
			Driver:       item.Spec.CSI.Driver,
			VolumeHandle: item.Spec.CSI.VolumeHandle,
		})
	}

	return pvs, nil
}

// Agents lists the configured backends and resolves their agents.
type Agents interface {
	Backends() []string
	Resolve(backend string) (agentclient.Agent, error)
}

// Volume is a volume on an agent.
type Volume struct {
	VolumeID      string
	CSIName       string
	CapacityBytes int64
	Connected     bool
}

// Missing is a PersistentVolume whose volume is not on any agent.
type Missing struct {
	PersistentVolume PersistentVolume
	Reason           string
}

// Report is the result of [Find].
type Report struct {
	// Orphans are volumes that no PersistentVolume of the driver refers to.
	Orphans []Volume
	// Missing are PersistentVolumes of the driver whose volume was not found.
	Missing []Missing
}

// Find compares the volumes of every backend with the PersistentVolumes of driver.
func Find(ctx context.Context, agents Agents, pvs []PersistentVolume, driver string) (Report, error) {
	listed := make(map[string]Volume)

	for _, backend := range agents.Backends() {
		vols, err := list(ctx, agents, backend)
		if err != nil {
			return Report{}, err
		}

		for _, v := range vols {
			listed[v.VolumeID] = v
		}
	}

	var report Report

	referenced := make(map[string]bool)

	for _, pv := range pvs {
		if pv.Driver != driver {
			continue
		}

		referenced[pv.VolumeHandle] = true

		if _, ok := listed[pv.VolumeHandle]; !ok {
			report.Missing = append(report.Missing, Missing{PersistentVolume: pv, Reason: reasonMissing(agents, pv)})
		}
	}

	for id, v := range listed {
		if !referenced[id] {
			report.Orphans = append(report.Orphans, v)
		}
	}

	slices.SortFunc(report.Orphans, func(a, b Volume) int { return strings.Compare(a.VolumeID, b.VolumeID) })

	return report, nil
}

func list(ctx context.Context, agents Agents, backend string) ([]Volume, error) {
	agent, err := agents.Resolve(backend)
	if err != nil {
		return nil, fmt.Errorf("backend %s: %w", backend, err)
	}

	resp, err := agent.Client.ListVolumes(ctx, &agentv1.ListVolumesRequest{})
	if err != nil {
		return nil, fmt.Errorf("list volumes of backend %s: %w", backend, err)
	}

	vols := make([]Volume, 0, len(resp.GetVolumes()))
	for _, v := range resp.GetVolumes() {
		vols = append(vols, Volume{
			VolumeID:      volumeid.ID{Backend: backend, Pool: v.GetPool(), Name: v.GetName()}.String(),
			CSIName:       v.GetCsiName(),
			CapacityBytes: v.GetCapacityBytes(),
			Connected:     v.GetConnected(),
		})
	}

	return vols, nil
}

func reasonMissing(agents Agents, pv PersistentVolume) string {
	id, err := volumeid.Parse(pv.VolumeHandle)
	if err != nil {
		return "the volume handle is not a volume ID of this driver"
	}

	if _, err = agents.Resolve(id.Backend); err != nil {
		return "backend " + id.Backend + " is not configured"
	}

	return "the volume does not exist or is only partly provisioned"
}

// Write prints r as two aligned tables.
func Write(w io.Writer, r Report) error {
	tw := tabwriter.NewWriter(w, 0, 0, tablePadding, ' ', 0)

	_, _ = fmt.Fprintln(tw, "ORPHANED VOLUME\tCSI NAME\tCAPACITY BYTES\tCONNECTED")

	for _, v := range r.Orphans {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%t\n", v.VolumeID, v.CSIName, v.CapacityBytes, v.Connected)
	}

	_, _ = fmt.Fprintln(tw, "\nPERSISTENT VOLUME\tVOLUME HANDLE\tREASON")

	for _, m := range r.Missing {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", m.PersistentVolume.Name, m.PersistentVolume.VolumeHandle, m.Reason)
	}

	// Errors of the writes above are kept by the tabwriter and returned here.
	err := tw.Flush()
	if err != nil {
		return fmt.Errorf("write report: %w", err)
	}

	return nil
}
