package proxmox

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/juansoler/bdr/internal/storage"
)

// BackupOptions configures a unified Proxmox VE node backup job.
type BackupOptions struct {
	Dest            string
	JobID           string
	IncludeHost     bool
	HostOnly        bool
	ProxSave        ProxSaveOptions
	Datasets        []string
	Guests          []int
	DirStorages     []string
	Incremental     bool
	ForceFull       bool
	KeepSnapshots   int
	ZFSNativeGuests bool
	FallbackStop    bool
}

// RunBackup executes a locked, manifest-sealed backup across host config, ZFS
// datasets, VMs/LXCs, and directory storages. Supports local paths as well as
// s3:// and smb:// destinations via internal/storage.ParseTargetURI.
func RunBackup(ctx context.Context, env Env, opts BackupOptions) (*Manifest, string, error) {
	env = env.withDefaults()
	if strings.TrimSpace(opts.Dest) == "" {
		return nil, "", fmt.Errorf("--dest is required")
	}

	lock, err := AcquireLock(env.LockPath)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = lock.Release() }()

	start := env.Now().UTC()
	jobID := strings.TrimSpace(opts.JobID)
	if jobID == "" {
		jobID = start.Format("20060102-150405")
	}

	isRemote := isRemoteDestURI(opts.Dest)
	var (
		workDir    string
		transferer storage.Transferer
	)
	if isRemote {
		t, terr := storage.ParseTargetURI(opts.Dest, os.Getenv, 0)
		if terr != nil {
			return nil, "", fmt.Errorf("parse remote dest %s: %w", opts.Dest, terr)
		}
		transferer = t
		defer func() { _ = transferer.Close() }()

		tmpWork, merr := os.MkdirTemp(env.TempDir, "bdr-pve-job-"+sanitizePathSegment(jobID)+"-")
		if merr != nil {
			return nil, "", merr
		}
		workDir = tmpWork
		defer func() { _ = os.RemoveAll(tmpWork) }()
	} else {
		workDir = filepath.Join(opts.Dest, sanitizePathSegment(jobID))
		if merr := os.MkdirAll(workDir, 0o750); merr != nil {
			return nil, "", fmt.Errorf("create destination %s: %w", workDir, merr)
		}
	}

	inv, err := Scan(ctx, env)
	if err != nil {
		return nil, "", fmt.Errorf("pre-backup scan: %w", err)
	}

	manifest := &Manifest{
		SchemaVersion: 1,
		JobID:         jobID,
		Hostname:      inv.Hostname,
		PVEVersion:    inv.PVEVersion,
		CreatedAt:     start,
		Inventory:     inv,
	}

	// 1. Host config (ProxSave).
	if opts.HostOnly || opts.IncludeHost {
		hc, herr := RunProxSave(ctx, env, jobID, workDir, opts.ProxSave)
		if herr != nil {
			return nil, "", herr
		}
		manifest.HostConfig = hc
	}

	if !opts.HostOnly {
		storageByName := map[string]StorageInfo{}
		for _, st := range inv.Storages {
			storageByName[st.Name] = st
		}
		guestByID := map[int]GuestInfo{}
		for _, g := range inv.Guests {
			guestByID[g.VMID] = g
		}
		dsTypeByName := map[string]string{}
		for _, d := range inv.ZFSDatasets {
			dsTypeByName[d.Name] = d.Type
		}

		// 2. ZFS datasets.
		for _, ds := range opts.Datasets {
			ds = strings.TrimSpace(ds)
			if ds == "" {
				continue
			}
			entry, zerr := BackupZFSDataset(ctx, env, ZFSBackupOptions{
				Dataset:       ds,
				DatasetType:   dsTypeByName[ds],
				Incremental:   opts.Incremental,
				ForceFull:     opts.ForceFull,
				KeepSnapshots: opts.KeepSnapshots,
				DestDir:       workDir,
				JobID:         jobID,
			})
			if zerr != nil {
				return nil, "", zerr
			}
			manifest.Datasets = append(manifest.Datasets, *entry)
		}

		// 3. Guests (ZFS native or vzdump).
		for _, vmid := range opts.Guests {
			g, ok := guestByID[vmid]
			if !ok {
				return nil, "", fmt.Errorf("guest %d not found in node inventory", vmid)
			}
			if opts.ZFSNativeGuests && guestAllVolumesOnZFS(g, storageByName) {
				entry, dsEntries, gerr := backupGuestZFSNative(ctx, env, g, storageByName, dsTypeByName, workDir, jobID, opts)
				if gerr != nil {
					return nil, "", gerr
				}
				manifest.Datasets = append(manifest.Datasets, dsEntries...)
				manifest.Volumes = append(manifest.Volumes, *entry)
			} else {
				entry, verr := BackupGuestVzdump(ctx, env, g, workDir, jobID, opts.FallbackStop)
				if verr != nil {
					return nil, "", verr
				}
				manifest.Volumes = append(manifest.Volumes, *entry)
			}
		}

		// 4. Directory storages.
		for _, stName := range opts.DirStorages {
			stName = strings.TrimSpace(stName)
			if stName == "" {
				continue
			}
			st, ok := storageByName[stName]
			if !ok {
				return nil, "", fmt.Errorf("dir storage %q not found in node inventory", stName)
			}
			if st.Status != "active" {
				env.Logger.Warn("skipping inactive dir storage", "storage", stName)
				continue
			}
			dEntry, derr := BackupDirStorage(ctx, env, st, workDir, jobID, nil)
			if derr != nil {
				return nil, "", derr
			}
			manifest.Dirs = append(manifest.Dirs, *dEntry)
		}
	}

	manifest.CompletedAt = env.Now().UTC()
	manifestPath := filepath.Join(workDir, "manifest.json")
	if err := WriteManifest(manifestPath, manifest); err != nil {
		return nil, "", fmt.Errorf("write manifest: %w", err)
	}

	if isRemote {
		if err := uploadWorkDirToRemote(ctx, transferer, workDir, jobID); err != nil {
			return nil, "", err
		}
		return manifest, strings.TrimSuffix(opts.Dest, "/") + "/" + jobID + "/manifest.json", nil
	}
	return manifest, manifestPath, nil
}

func guestAllVolumesOnZFS(g GuestInfo, storages map[string]StorageInfo) bool {
	if len(g.Volumes) == 0 {
		return false
	}
	for _, v := range g.Volumes {
		st, ok := storages[v.Storage]
		if !ok || st.Type != "zfspool" || st.Pool == "" {
			return false
		}
	}
	return true
}

func backupGuestZFSNative(
	ctx context.Context,
	env Env,
	g GuestInfo,
	storages map[string]StorageInfo,
	dsTypes map[string]string,
	workDir, jobID string,
	opts BackupOptions,
) (*VolumeBackupEntry, []DatasetBackupEntry, error) {
	var datasets []string
	var dsEntries []DatasetBackupEntry
	var totalBytes int64
	for _, v := range g.Volumes {
		st := storages[v.Storage]
		_, volName, _ := strings.Cut(v.VolID, ":")
		ds := st.Pool + "/" + volName
		entry, err := BackupZFSDataset(ctx, env, ZFSBackupOptions{
			Dataset:       ds,
			DatasetType:   dsTypes[ds],
			Incremental:   opts.Incremental,
			ForceFull:     opts.ForceFull,
			KeepSnapshots: opts.KeepSnapshots,
			DestDir:       workDir,
			JobID:         jobID,
		})
		if err != nil {
			return nil, nil, err
		}
		datasets = append(datasets, ds)
		dsEntries = append(dsEntries, *entry)
		totalBytes += entry.SizeBytes
	}

	var relConf string
	if g.ConfigPath != "" {
		if cfgBytes, err := os.ReadFile(g.ConfigPath); err == nil {
			volDir := filepath.Join(workDir, "volumes")
			_ = os.MkdirAll(volDir, 0o750)
			confDest := filepath.Join(volDir, fmt.Sprintf("%s-%d.conf", g.Type, g.VMID))
			if werr := writeFileAtomic(confDest, cfgBytes, 0o640); werr == nil {
				if r, rerr := filepath.Rel(workDir, confDest); rerr == nil {
					relConf = filepath.ToSlash(r)
				}
			}
		}
	}

	return &VolumeBackupEntry{
		Kind:       "zfs_guest",
		VMID:       g.VMID,
		GuestName:  g.Name,
		GuestType:  g.Type,
		Mode:       "zfs_send",
		ConfigFile: relConf,
		SizeBytes:  totalBytes,
		Datasets:   datasets,
	}, dsEntries, nil
}

func isRemoteDestURI(dest string) bool {
	d := strings.TrimSpace(dest)
	return strings.HasPrefix(d, "s3://") || strings.HasPrefix(d, "smb://") || strings.HasPrefix(d, "//")
}

func uploadWorkDirToRemote(ctx context.Context, t storage.Transferer, workDir, jobID string) error {
	return filepath.WalkDir(workDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(workDir, path)
		if err != nil {
			return err
		}
		relKey := sanitizePathSegment(jobID) + "/" + filepath.ToSlash(rel)
		if _, err := t.TransferTo(ctx, path, relKey); err != nil {
			return fmt.Errorf("upload %s: %w", relKey, err)
		}
		return nil
	})
}
