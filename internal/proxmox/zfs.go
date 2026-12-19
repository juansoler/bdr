package proxmox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// SnapshotPrefix is strictly used for all bdr-managed ZFS snapshots.
const SnapshotPrefix = "bdr-"

// ZFSBackupOptions configures a ZFS dataset or zvol backup.
type ZFSBackupOptions struct {
	Dataset       string
	DatasetType   string // filesystem | volume (optional; auto-detected if empty)
	Incremental   bool
	ForceFull     bool
	BaseSnapshot  string
	KeepSnapshots int
	DestDir       string
	JobID         string
}

// BackupZFSDataset takes an atomic @bdr-<ts> snapshot, streams zfs send through
// zstd compression + SHA-256 directly to an atomic artifact file, cleans up the
// snapshot on failure/cancellation, and rotates old @bdr-* snapshots on success.
func BackupZFSDataset(ctx context.Context, env Env, opts ZFSBackupOptions) (*DatasetBackupEntry, error) {
	env = env.withDefaults()
	ds := strings.TrimSpace(opts.Dataset)
	if ds == "" {
		return nil, fmt.Errorf("zfs dataset name is required")
	}
	if opts.DestDir == "" {
		return nil, fmt.Errorf("destination directory is required")
	}
	if opts.JobID == "" {
		opts.JobID = env.Now().Format("20060102-150405")
	}

	props, err := getZFSProperties(ctx, env.Runner, ds)
	if err != nil {
		return nil, err
	}
	dsType := opts.DatasetType
	if dsType == "" {
		dsType = props["type"]
		if dsType == "" {
			dsType = "filesystem"
		}
	}
	delete(props, "type")

	existingSnaps, err := listBDRSnapshots(ctx, env.Runner, ds)
	if err != nil {
		return nil, err
	}

	var baseSnap string
	if opts.Incremental && !opts.ForceFull {
		if strings.TrimSpace(opts.BaseSnapshot) != "" {
			baseSnap = normalizeSnapshotName(ds, opts.BaseSnapshot)
			if !containsString(existingSnaps, baseSnap) {
				return nil, fmt.Errorf("requested base snapshot %s not found on %s", baseSnap, ds)
			}
		} else if len(existingSnaps) > 0 {
			baseSnap = existingSnaps[len(existingSnaps)-1]
		}
	}

	ts := env.Now().UTC().Format("20060102-150405")
	snapName := ds + "@" + SnapshotPrefix + ts
	if containsString(existingSnaps, snapName) {
		snapName = fmt.Sprintf("%s@%s%s-%d", ds, SnapshotPrefix, ts, env.Now().UTC().UnixNano()%1000)
	}

	if _, err := runCmdString(ctx, env.Runner, "zfs", "snapshot", snapName); err != nil {
		return nil, fmt.Errorf("create zfs snapshot %s: %w", snapName, err)
	}

	succeeded := false
	defer func() {
		if !succeeded {
			destroySnapshotCleanup(env, snapName)
		}
	}()

	datasetsDir := filepath.Join(opts.DestDir, "datasets")
	if err := os.MkdirAll(datasetsDir, 0o750); err != nil {
		return nil, fmt.Errorf("create datasets dir: %w", err)
	}
	safeDS := sanitizePathSegment(strings.ReplaceAll(ds, "/", "__"))
	filename := fmt.Sprintf("%s-%s.zfs.zst", safeDS, sanitizePathSegment(opts.JobID))
	finalPath := filepath.Join(datasetsDir, filename)
	tmpPath := finalPath + ".bdr-tmp"

	sendArgs := []string{"send"}
	if baseSnap != "" {
		sendArgs = append(sendArgs, "-i", baseSnap, snapName)
	} else {
		sendArgs = append(sendArgs, snapName)
	}

	sum, size, err := streamCmdToZstFile(ctx, env.Runner, tmpPath, "zfs", sendArgs...)
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("zfs send %s: %w", snapName, err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("finalize zfs artifact %s: %w", finalPath, err)
	}

	succeeded = true

	// Rotate old @bdr-* snapshots, keeping at least 1 when incremental mode is enabled.
	keep := opts.KeepSnapshots
	if keep <= 0 {
		keep = 2
	}
	if opts.Incremental && keep < 1 {
		keep = 1
	}
	allAfter := append(append([]string(nil), existingSnaps...), snapName)
	if len(allAfter) > keep {
		toDelete := allAfter[:len(allAfter)-keep]
		for _, oldSnap := range toDelete {
			if !isBDRSnapshotName(oldSnap) {
				continue
			}
			if _, derr := runCmdString(ctx, env.Runner, "zfs", "destroy", oldSnap); derr != nil {
				env.Logger.Warn("failed to rotate old bdr snapshot", "snapshot", oldSnap, "error", derr.Error())
			}
		}
	}

	relArtifact, _ := filepath.Rel(opts.DestDir, finalPath)
	return &DatasetBackupEntry{
		Dataset:      ds,
		Type:         dsType,
		Snapshot:     snapName,
		BaseSnapshot: baseSnap,
		Incremental:  baseSnap != "",
		Artifact:     filepath.ToSlash(relArtifact),
		SHA256:       sum,
		SizeBytes:    size,
		Properties:   props,
	}, nil
}

// ReceiveZFSDataset decompresses a .zfs.zst artifact and streams it into `zfs receive`.
func ReceiveZFSDataset(ctx context.Context, env Env, artifactPath, targetDataset string, force bool) error {
	env = env.withDefaults()
	f, err := os.Open(artifactPath)
	if err != nil {
		return fmt.Errorf("open zfs artifact %s: %w", artifactPath, err)
	}
	defer func() { _ = f.Close() }()

	zr, err := zstd.NewReader(f)
	if err != nil {
		return fmt.Errorf("open zstd stream %s: %w", artifactPath, err)
	}
	defer zr.Close()

	args := []string{"receive"}
	if force {
		args = append(args, "-F")
	}
	args = append(args, targetDataset)

	var errBuf bytes.Buffer
	if err := env.Runner.Stream(ctx, zr, io.Discard, &errBuf, "zfs", args...); err != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg != "" {
			return fmt.Errorf("zfs receive %s: %w (%s)", targetDataset, err, msg)
		}
		return fmt.Errorf("zfs receive %s: %w", targetDataset, err)
	}
	return nil
}

func getZFSProperties(ctx context.Context, runner CmdRunner, ds string) (map[string]string, error) {
	out, err := runCmdString(ctx, runner, "zfs", "get", "-H", "-p", "-o", "property,value", "type,mountpoint,compression,recordsize,volblocksize", ds)
	if err != nil {
		return nil, err
	}
	props := make(map[string]string)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cols := strings.SplitN(line, "\t", 2)
		if len(cols) < 2 {
			cols = strings.Fields(line)
		}
		if len(cols) < 2 {
			continue
		}
		k := strings.TrimSpace(cols[0])
		v := strings.TrimSpace(cols[1])
		if v == "-" || v == "" {
			continue
		}
		props[k] = v
	}
	return props, nil
}

func listBDRSnapshots(ctx context.Context, runner CmdRunner, ds string) ([]string, error) {
	out, err := runCmdString(ctx, runner, "zfs", "list", "-H", "-t", "snapshot", "-o", "name", "-s", "creation", ds)
	if err != nil {
		return nil, err
	}
	var snaps []string
	for _, line := range strings.Split(out, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || !isBDRSnapshotName(s) {
			continue
		}
		snaps = append(snaps, s)
	}
	return snaps, nil
}

func isBDRSnapshotName(fullSnap string) bool {
	_, snapPart, ok := strings.Cut(fullSnap, "@")
	return ok && strings.HasPrefix(snapPart, SnapshotPrefix)
}

func normalizeSnapshotName(ds, snap string) string {
	if strings.Contains(snap, "@") {
		return snap
	}
	return ds + "@" + strings.TrimPrefix(snap, "@")
}

func destroySnapshotCleanup(env Env, snapName string) {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := runCmdString(cleanupCtx, env.Runner, "zfs", "destroy", snapName); err != nil {
		env.Logger.Warn("cleanup failed for zfs snapshot", "snapshot", snapName, "error", err.Error())
	} else {
		env.Logger.Info("cleaned up temporary zfs snapshot", "snapshot", snapName)
	}
}

func streamCmdToZstFile(ctx context.Context, runner CmdRunner, dstPath, cmdName string, cmdArgs ...string) (string, int64, error) {
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(f, h)}
	zw, err := zstd.NewWriter(cw)
	if err != nil {
		return "", 0, err
	}

	var errBuf bytes.Buffer
	streamErr := runner.Stream(ctx, nil, zw, &errBuf, cmdName, cmdArgs...)
	closeErr := zw.Close()
	if streamErr != nil {
		msg := strings.TrimSpace(errBuf.String())
		if msg != "" {
			return "", 0, fmt.Errorf("%w (%s)", streamErr, msg)
		}
		return "", 0, streamErr
	}
	if closeErr != nil {
		return "", 0, closeErr
	}
	if err := f.Sync(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), cw.n, nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func containsString(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}
