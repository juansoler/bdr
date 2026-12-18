//go:build linux

package jobs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/juansoler/bdr/packages/contracts"
	proxsaveengine "github.com/juansoler/bdr/third_party/proxsave/engine"
)

func collectWithProxSave(ctx context.Context, env pveHostEnv, payload contracts.BackupPVEHostJobPayload) ([]byte, pveHostInfo, int, string, []string, error) {
	stagingDir, err := os.MkdirTemp("", "bdr-proxsave-*")
	if err != nil {
		return nil, pveHostInfo{}, 0, "", nil, err
	}
	defer os.RemoveAll(stagingDir)

	var logBuf bytes.Buffer
	out, err := proxsaveengine.CollectHostConfig(ctx, proxsaveengine.CollectOptions{
		StagingDir:      stagingDir,
		IncludeSecrets:  payload.IncludeSecrets,
		CustomPaths:     payload.CustomPaths,
		ExcludePatterns: payload.ExcludePatterns,
		LogWriter:       &logBuf,
	})
	if err != nil {
		return nil, pveHostInfo{}, 0, "", nil, err
	}

	archiveBytes, filesCount, err := packDirToTarZst(stagingDir)
	if err != nil {
		return nil, pveHostInfo{}, 0, "", nil, err
	}

	node := strings.TrimSpace(payload.Node)
	if node == "" {
		if h, err := os.Hostname(); err == nil && strings.TrimSpace(h) != "" {
			node = strings.TrimSpace(h)
		} else {
			node = "pve"
		}
	}

	info := pveHostInfo{
		Node:       node,
		PVEVersion: out.Version,
	}
	if b, err := os.ReadFile(filepath.Join(stagingDir, "etc/pve/corosync.conf")); err == nil {
		info.ClusterName = parseCorosyncClusterName(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(stagingDir, "etc/network/interfaces")); err == nil {
		info.Bridges = parseBridgesFromInterfaces(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(stagingDir, "etc/pve/storage.cfg")); err == nil {
		for _, sec := range parsePVEStorageConfig(string(b)) {
			shared := sec.Type == "nfs" || sec.Type == "cifs" || sec.Type == "pbs" || sec.Type == "iscsi" || sec.Type == "cephfs" || sec.Type == "rbd" || strings.Contains(sec.Raw, "shared 1")
			info.Storages = append(info.Storages, contracts.PVEStorageSummary{
				Storage: sec.ID,
				Type:    sec.Type,
				Shared:  shared,
			})
		}
	}

	var warnings []string
	if out.FilesFailed > 0 {
		warnings = append(warnings, "some optional host files failed to collect via ProxSave")
	}
	return archiveBytes, info, filesCount, out.ProxmoxType, warnings, nil
}
