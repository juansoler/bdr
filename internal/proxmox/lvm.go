package proxmox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// BackupGuestVzdump backs up a QEMU VM or LXC container using `vzdump --stdout`
// piped through zstd compression and SHA-256 hashing. If snapshot mode fails
// before emitting any bytes and fallbackStop is true, it retries with --mode stop.
func BackupGuestVzdump(ctx context.Context, env Env, guest GuestInfo, destDir, jobID string, fallbackStop bool) (*VolumeBackupEntry, error) {
	env = env.withDefaults()
	if guest.VMID <= 0 {
		return nil, fmt.Errorf("invalid guest VMID %d", guest.VMID)
	}
	if jobID == "" {
		jobID = env.Now().Format("20060102-150405")
	}

	volDir := filepath.Join(destDir, "volumes")
	if err := os.MkdirAll(volDir, 0o750); err != nil {
		return nil, fmt.Errorf("create volumes dir: %w", err)
	}

	ext := ".vma.zst"
	kind := "vzdump_qemu"
	if guest.Type == "lxc" {
		ext = ".tar.zst"
		kind = "vzdump_lxc"
	}

	filename := fmt.Sprintf("%s-%d-%s%s", guest.Type, guest.VMID, sanitizePathSegment(jobID), ext)
	finalPath := filepath.Join(volDir, filename)
	tmpPath := finalPath + ".bdr-tmp"

	modes := []string{"snapshot"}
	if fallbackStop {
		modes = append(modes, "stop")
	}

	var (
		sum      string
		size     int64
		usedMode string
		lastErr  error
	)
	for _, mode := range modes {
		_ = os.Remove(tmpPath)
		sum, size, lastErr = streamCmdToZstFile(
			ctx, env.Runner, tmpPath,
			"vzdump", strconv.Itoa(guest.VMID), "--mode", mode, "--stdout", "--compress", "0",
		)
		if lastErr == nil {
			usedMode = mode
			break
		}
		if ctx.Err() != nil {
			_ = os.Remove(tmpPath)
			return nil, ctx.Err()
		}
		// Only fallback to stop if snapshot failed before writing payload bytes.
		if st, serr := os.Stat(tmpPath); serr == nil && st.Size() > 32 {
			break
		}
	}
	if lastErr != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("vzdump guest %d: %w", guest.VMID, lastErr)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("finalize vzdump artifact %s: %w", finalPath, err)
	}

	var relConf string
	if guest.ConfigPath != "" {
		if cfgBytes, err := os.ReadFile(guest.ConfigPath); err == nil {
			confDest := filepath.Join(volDir, fmt.Sprintf("%s-%d.conf", guest.Type, guest.VMID))
			if werr := writeFileAtomic(confDest, cfgBytes, 0o640); werr == nil {
				if r, rerr := filepath.Rel(destDir, confDest); rerr == nil {
					relConf = filepath.ToSlash(r)
				}
			}
		}
	}

	relArtifact, _ := filepath.Rel(destDir, finalPath)
	return &VolumeBackupEntry{
		Kind:       kind,
		VMID:       guest.VMID,
		GuestName:  guest.Name,
		GuestType:  guest.Type,
		Mode:       usedMode,
		Artifact:   filepath.ToSlash(relArtifact),
		ConfigFile: relConf,
		SHA256:     sum,
		SizeBytes:  size,
	}, nil
}

// BackupLooseLVMVolume creates a read-only LVM snapshot (`bdr-snap-<ts>`),
// streams its raw block content through zstd + SHA-256, and guarantees
// `lvremove -f` cleanup in defer.
func BackupLooseLVMVolume(ctx context.Context, env Env, vg, lv, destDir, jobID string) (*VolumeBackupEntry, error) {
	env = env.withDefaults()
	vg = strings.TrimSpace(vg)
	lv = strings.TrimSpace(lv)
	if vg == "" || lv == "" {
		return nil, fmt.Errorf("vg and lv names are required")
	}
	if jobID == "" {
		jobID = env.Now().Format("20060102-150405")
	}

	snapName := "bdr-snap-" + env.Now().UTC().Format("20060102150405")
	srcSpec := vg + "/" + lv
	snapSpec := vg + "/" + snapName

	if _, err := runCmdString(ctx, env.Runner, "lvcreate", "-s", "-kn", "-pr", "-n", snapName, srcSpec); err != nil {
		return nil, fmt.Errorf("create lvm snapshot %s: %w", snapSpec, err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := runCmdString(cleanupCtx, env.Runner, "lvremove", "-f", snapSpec); err != nil {
			env.Logger.Warn("failed to remove temporary lvm snapshot", "lv", snapSpec, "error", err.Error())
		}
	}()

	volDir := filepath.Join(destDir, "volumes")
	if err := os.MkdirAll(volDir, 0o750); err != nil {
		return nil, fmt.Errorf("create volumes dir: %w", err)
	}
	filename := fmt.Sprintf("lv-%s-%s-%s.raw.zst", sanitizePathSegment(vg), sanitizePathSegment(lv), sanitizePathSegment(jobID))
	finalPath := filepath.Join(volDir, filename)
	tmpPath := finalPath + ".bdr-tmp"

	devPath := fmt.Sprintf("/dev/%s/%s", vg, snapName)
	sum, size, err := streamCmdToZstFile(ctx, env.Runner, tmpPath, "dd", "if="+devPath, "bs=4M", "status=none")
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("stream lvm snapshot %s: %w", snapSpec, err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("finalize lvm artifact %s: %w", finalPath, err)
	}

	relArtifact, _ := filepath.Rel(destDir, finalPath)
	return &VolumeBackupEntry{
		Kind:      "lv_raw",
		VGName:    vg,
		LVName:    lv,
		Mode:      "snapshot",
		Artifact:  filepath.ToSlash(relArtifact),
		SHA256:    sum,
		SizeBytes: size,
	}, nil
}
