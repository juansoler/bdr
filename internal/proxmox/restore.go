package proxmox

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// RunRestore orchestrates the 4-stage disaster recovery restore from manifest.json:
//  1. Host config (with pre-restore rollback tarball + --skip-network)
//  2. ZFS datasets (parent-before-child + mountpoint restoration)
//  3. VMs and LXCs (qmrestore/pct restore or zfs receive + .conf)
//  4. Post-restore Scan() validation against the original manifest
func RunRestore(ctx context.Context, env Env, opts RestoreOptions) (*RestoreReport, error) {
	env = env.withDefaults()
	if strings.TrimSpace(opts.ManifestPath) == "" {
		return nil, fmt.Errorf("--manifest is required")
	}

	manifest, err := ReadManifest(opts.ManifestPath)
	if err != nil {
		return nil, err
	}
	baseDir := filepath.Dir(opts.ManifestPath)
	if err := VerifyManifestArtifacts(baseDir, manifest); err != nil {
		return nil, fmt.Errorf("pre-restore verification failed: %w", err)
	}

	stages := normalizeRestoreStages(opts.Stages)
	report := &RestoreReport{
		JobID:  manifest.JobID,
		DryRun: opts.DryRun,
		Status: "ok",
	}

	if opts.DryRun {
		report.Status = "planned"
		for _, st := range stages {
			report.Stages = append(report.Stages, planRestoreStage(st, manifest, opts))
		}
		return report, nil
	}

	lock, err := AcquireLock(env.LockPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Release() }()

	for _, st := range stages {
		switch st {
		case "host":
			res, serr := restoreHostStage(ctx, env, baseDir, manifest, opts)
			report.Stages = append(report.Stages, res)
			if serr != nil {
				report.Status = "failed"
				return report, serr
			}
		case "datasets":
			res, serr := restoreDatasetsStage(ctx, env, baseDir, manifest, opts)
			report.Stages = append(report.Stages, res)
			if serr != nil {
				report.Status = "failed"
				return report, serr
			}
		case "guests":
			res, serr := restoreGuestsStage(ctx, env, baseDir, manifest, opts)
			report.Stages = append(report.Stages, res)
			if serr != nil {
				report.Status = "failed"
				return report, serr
			}
		case "verify":
			res, diff, serr := verifyRestoreStage(ctx, env, manifest, opts)
			report.Stages = append(report.Stages, res)
			report.Validation = diff
			if serr != nil {
				report.Status = "failed"
				return report, serr
			}
			if len(diff.MissingDatasets) > 0 || len(diff.MountpointMismatch) > 0 || len(diff.MissingGuests) > 0 {
				report.Status = "mismatch"
			}
		}
	}

	return report, nil
}

func normalizeRestoreStages(stages []string) []string {
	if len(stages) == 0 {
		return []string{"host", "datasets", "guests", "verify"}
	}
	var out []string
	for _, s := range stages {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func planRestoreStage(stage string, m *Manifest, opts RestoreOptions) RestoreStageResult {
	res := RestoreStageResult{Stage: stage, Status: "planned"}
	switch stage {
	case "host":
		if m.HostConfig == nil {
			res.Status = "skipped"
			return res
		}
		res.Applied = append(res.Applied, "host_config:"+m.HostConfig.Artifact)
		if opts.SkipNetwork {
			res.Skipped = append(res.Skipped, "etc/network/interfaces", "etc/pve/corosync.conf")
		}
	case "datasets":
		for _, ds := range sortDatasetsForRestore(m.Datasets) {
			res.Applied = append(res.Applied, remapDatasetPool(ds.Dataset, opts.PoolMap))
		}
	case "guests":
		for _, v := range m.Volumes {
			if v.VMID > 0 {
				res.Applied = append(res.Applied, fmt.Sprintf("%s:%d", v.GuestType, v.VMID))
			}
		}
	case "verify":
		res.Applied = append(res.Applied, "post-restore pve scan diff")
	}
	return res
}

func restoreHostStage(_ context.Context, env Env, baseDir string, m *Manifest, opts RestoreOptions) (RestoreStageResult, error) {
	res := RestoreStageResult{Stage: "host", Status: "ok"}
	if m.HostConfig == nil || m.HostConfig.Artifact == "" {
		res.Status = "skipped"
		return res, nil
	}

	// Create pre-restore rollback tarball of current /etc/pve and /etc/fstab.
	if err := os.MkdirAll(env.RollbackDir, 0o750); err != nil {
		return res, fmt.Errorf("create rollback dir: %w", err)
	}
	rbPath := filepath.Join(env.RollbackDir, fmt.Sprintf("bdr-pve-rollback-%s.tar.zst", env.Now().UTC().Format("20060102-150405")))
	if err := createHostRollbackTarZst(env, rbPath); err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("rollback tarball skipped: %v", err))
	} else {
		res.RollbackPath = rbPath
	}

	artPath := filepath.Join(baseDir, filepath.FromSlash(m.HostConfig.Artifact))
	data, err := os.ReadFile(artPath)
	if err != nil {
		res.Status = "failed"
		return res, fmt.Errorf("read host archive %s: %w", artPath, err)
	}
	if m.HostConfig.Encrypted {
		plain, derr := decryptBytesWithAge(data, opts.AgeSecretKey)
		if derr != nil {
			res.Status = "failed"
			return res, derr
		}
		data = plain
	}

	zr, err := zstd.NewReader(bytes.NewReader(data))
	if err != nil {
		res.Status = "failed"
		return res, fmt.Errorf("open zstd host archive: %w", err)
	}
	defer zr.Close()

	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			res.Status = "failed"
			return res, fmt.Errorf("read host archive tar: %w", err)
		}
		if hdr.Typeflag == tar.TypeDir {
			continue
		}
		clean := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(hdr.Name)), "./")
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			continue
		}

		if opts.SkipNetwork && isNetworkConfigPath(clean) {
			res.Skipped = append(res.Skipped, clean)
			continue
		}

		targetPath, allowed := resolveHostRestoreTarget(env, clean)
		if !allowed {
			res.Skipped = append(res.Skipped, clean)
			continue
		}
		content, rerr := io.ReadAll(tr)
		if rerr != nil {
			res.Status = "failed"
			return res, rerr
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o750); err != nil {
			res.Status = "failed"
			return res, err
		}
		mode := os.FileMode(hdr.Mode)
		if mode == 0 {
			mode = 0o640
		}
		if err := writeFileAtomic(targetPath, content, mode); err != nil {
			res.Status = "failed"
			return res, err
		}
		res.Applied = append(res.Applied, clean)
	}

	return res, nil
}

func isNetworkConfigPath(rel string) bool {
	return rel == "etc/network/interfaces" ||
		strings.HasPrefix(rel, "etc/network/interfaces.d/") ||
		rel == "etc/pve/corosync.conf" ||
		rel == "pve/corosync.conf" ||
		rel == "system/etc/network/interfaces"
}

func resolveHostRestoreTarget(env Env, rel string) (string, bool) {
	switch {
	case strings.HasPrefix(rel, "etc/pve/"):
		sub := strings.TrimPrefix(rel, "etc/pve/")
		if isSafePVEHostFile(sub) {
			return filepath.Join(env.PVEDir, filepath.FromSlash(sub)), true
		}
	case strings.HasPrefix(rel, "pve/"):
		sub := strings.TrimPrefix(rel, "pve/")
		if isSafePVEHostFile(sub) {
			return filepath.Join(env.PVEDir, filepath.FromSlash(sub)), true
		}
	case rel == "etc/fstab" || rel == "system/etc/fstab":
		return filepath.Join(env.EtcDir, "fstab"), true
	case rel == "etc/network/interfaces" || rel == "system/etc/network/interfaces":
		return filepath.Join(env.EtcDir, "network", "interfaces"), true
	}
	return "", false
}

func isSafePVEHostFile(sub string) bool {
	return sub == "storage.cfg" ||
		sub == "user.cfg" ||
		sub == "domains.cfg" ||
		sub == "datacenter.cfg" ||
		sub == "corosync.conf" ||
		strings.HasPrefix(sub, "firewall/")
}

func createHostRollbackTarZst(env Env, dstPath string) error {
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(zw)

	addPath := func(tarName, src string) {
		data, err := os.ReadFile(src)
		if err != nil {
			return
		}
		_ = tw.WriteHeader(&tar.Header{Name: tarName, Mode: 0o640, Size: int64(len(data))})
		_, _ = tw.Write(data)
	}
	addPath("etc/pve/storage.cfg", filepath.Join(env.PVEDir, "storage.cfg"))
	addPath("etc/pve/user.cfg", filepath.Join(env.PVEDir, "user.cfg"))
	addPath("etc/network/interfaces", filepath.Join(env.EtcDir, "network", "interfaces"))
	addPath("etc/fstab", filepath.Join(env.EtcDir, "fstab"))

	if err := tw.Close(); err != nil {
		_ = zw.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return writeFileAtomic(dstPath, buf.Bytes(), 0o640)
}

func restoreDatasetsStage(ctx context.Context, env Env, baseDir string, m *Manifest, opts RestoreOptions) (RestoreStageResult, error) {
	res := RestoreStageResult{Stage: "datasets", Status: "ok"}
	if len(m.Datasets) == 0 {
		res.Status = "skipped"
		return res, nil
	}

	sorted := sortDatasetsForRestore(m.Datasets)
	for _, ds := range sorted {
		targetDS := remapDatasetPool(ds.Dataset, opts.PoolMap)
		artPath := filepath.Join(baseDir, filepath.FromSlash(ds.Artifact))
		if err := ReceiveZFSDataset(ctx, env, artPath, targetDS, opts.Force || ds.Incremental); err != nil {
			res.Status = "failed"
			return res, err
		}
		if mp, ok := ds.Properties["mountpoint"]; ok && mp != "" && mp != "none" && mp != "-" {
			if _, err := runCmdString(ctx, env.Runner, "zfs", "set", "mountpoint="+mp, targetDS); err != nil {
				res.Status = "failed"
				return res, fmt.Errorf("restore mountpoint on %s: %w", targetDS, err)
			}
			_, _ = runCmdString(ctx, env.Runner, "zfs", "mount", targetDS)
		}
		res.Applied = append(res.Applied, targetDS)
	}
	return res, nil
}

func sortDatasetsForRestore(in []DatasetBackupEntry) []DatasetBackupEntry {
	out := append([]DatasetBackupEntry(nil), in...)
	sort.Slice(out, func(i, j int) bool {
		di := strings.Count(out[i].Dataset, "/")
		dj := strings.Count(out[j].Dataset, "/")
		if di != dj {
			return di < dj
		}
		if out[i].Dataset != out[j].Dataset {
			return out[i].Dataset < out[j].Dataset
		}
		return !out[i].Incremental && out[j].Incremental
	})
	return out
}

func remapDatasetPool(ds string, poolMap map[string]string) string {
	if len(poolMap) == 0 {
		return ds
	}
	pool, rest, hasSlash := strings.Cut(ds, "/")
	if mapped, ok := poolMap[pool]; ok && mapped != "" {
		if hasSlash {
			return mapped + "/" + rest
		}
		return mapped
	}
	return ds
}

func restoreGuestsStage(ctx context.Context, env Env, baseDir string, m *Manifest, opts RestoreOptions) (RestoreStageResult, error) {
	res := RestoreStageResult{Stage: "guests", Status: "ok"}
	if len(m.Volumes) == 0 {
		res.Status = "skipped"
		return res, nil
	}

	for _, v := range m.Volumes {
		switch v.Kind {
		case "vzdump_qemu", "vzdump_lxc":
			artPath := filepath.Join(baseDir, filepath.FromSlash(v.Artifact))
			if v.Kind == "vzdump_qemu" {
				confPath := filepath.Join(env.PVEDir, "qemu-server", fmt.Sprintf("%d.conf", v.VMID))
				if !opts.Force {
					if _, err := os.Stat(confPath); err == nil {
						res.Status = "failed"
						return res, fmt.Errorf("VM %d already exists (pass --force to overwrite)", v.VMID)
					}
				}
				args := []string{artPath, strconv.Itoa(v.VMID)}
				if st := resolveTargetStorage(v.Storage, opts); st != "" {
					args = append(args, "--storage", st)
				}
				if opts.Force {
					args = append(args, "--force")
				}
				if _, err := runCmdString(ctx, env.Runner, "qmrestore", args...); err != nil {
					res.Status = "failed"
					return res, fmt.Errorf("qmrestore %d: %w", v.VMID, err)
				}
			} else {
				confPath := filepath.Join(env.PVEDir, "lxc", fmt.Sprintf("%d.conf", v.VMID))
				if !opts.Force {
					if _, err := os.Stat(confPath); err == nil {
						res.Status = "failed"
						return res, fmt.Errorf("LXC %d already exists (pass --force to overwrite)", v.VMID)
					}
				}
				args := []string{"restore", strconv.Itoa(v.VMID), artPath}
				if st := resolveTargetStorage(v.Storage, opts); st != "" {
					args = append(args, "--storage", st)
				}
				if opts.Force {
					args = append(args, "--force")
				}
				if _, err := runCmdString(ctx, env.Runner, "pct", args...); err != nil {
					res.Status = "failed"
					return res, fmt.Errorf("pct restore %d: %w", v.VMID, err)
				}
			}
			res.Applied = append(res.Applied, fmt.Sprintf("%s:%d", v.GuestType, v.VMID))

		case "zfs_guest":
			if v.ConfigFile != "" {
				srcConf := filepath.Join(baseDir, filepath.FromSlash(v.ConfigFile))
				sub := "qemu-server"
				if v.GuestType == "lxc" {
					sub = "lxc"
				}
				dstConf := filepath.Join(env.PVEDir, sub, fmt.Sprintf("%d.conf", v.VMID))
				if !opts.Force {
					if _, err := os.Stat(dstConf); err == nil {
						res.Status = "failed"
						return res, fmt.Errorf("guest %d config already exists (pass --force to overwrite)", v.VMID)
					}
				}
				data, err := os.ReadFile(srcConf)
				if err != nil {
					res.Status = "failed"
					return res, err
				}
				if err := os.MkdirAll(filepath.Dir(dstConf), 0o750); err != nil {
					res.Status = "failed"
					return res, err
				}
				if err := writeFileAtomic(dstConf, data, 0o640); err != nil {
					res.Status = "failed"
					return res, err
				}
			}
			res.Applied = append(res.Applied, fmt.Sprintf("%s:%d", v.GuestType, v.VMID))
		}
	}
	return res, nil
}

func resolveTargetStorage(orig string, opts RestoreOptions) string {
	if orig != "" && opts.StorageMap != nil {
		if m, ok := opts.StorageMap[orig]; ok && m != "" {
			return m
		}
	}
	return opts.TargetStorage
}

func verifyRestoreStage(ctx context.Context, env Env, m *Manifest, opts RestoreOptions) (RestoreStageResult, *InventoryDiff, error) {
	res := RestoreStageResult{Stage: "verify", Status: "ok"}
	inv, err := Scan(ctx, env)
	if err != nil {
		res.Status = "failed"
		return res, nil, fmt.Errorf("post-restore scan: %w", err)
	}

	diff := &InventoryDiff{}
	dsMap := map[string]ZFSDatasetInfo{}
	for _, d := range inv.ZFSDatasets {
		dsMap[d.Name] = d
	}
	for _, expected := range m.Datasets {
		targetDS := remapDatasetPool(expected.Dataset, opts.PoolMap)
		got, ok := dsMap[targetDS]
		if !ok {
			diff.MissingDatasets = append(diff.MissingDatasets, targetDS)
			continue
		}
		expMP := expected.Properties["mountpoint"]
		if expMP != "" && expMP != "none" && expMP != "-" && got.Mountpoint != expMP {
			diff.MountpointMismatch = append(diff.MountpointMismatch, fmt.Sprintf("%s (expected %s, got %s)", targetDS, expMP, got.Mountpoint))
			continue
		}
		diff.MatchedDatasets++
	}

	guestMap := map[int]bool{}
	for _, g := range inv.Guests {
		guestMap[g.VMID] = true
	}
	for _, v := range m.Volumes {
		if v.VMID <= 0 {
			continue
		}
		if !guestMap[v.VMID] {
			diff.MissingGuests = append(diff.MissingGuests, v.VMID)
		} else {
			diff.MatchedGuests++
		}
	}

	if len(diff.MissingDatasets) > 0 || len(diff.MountpointMismatch) > 0 || len(diff.MissingGuests) > 0 {
		res.Status = "warnings"
		res.Warnings = append(res.Warnings, "post-restore inventory mismatch detected")
	}
	return res, diff, nil
}
