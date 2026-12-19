package proxmox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupZFSDatasetFullIncrementalAndRetention(t *testing.T) {
	destDir := t.TempDir()
	var destroyed []string
	var sentArgs [][]string

	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			switch {
			case strings.HasPrefix(cmd, "zfs get "):
				return []byte("type\tfilesystem\nmountpoint\t/mnt/data-immich\ncompression\tlz4\nrecordsize\t128K\n"), nil, nil
			case strings.HasPrefix(cmd, "zfs list -H -t snapshot"):
				return []byte("DATA1/immich@manual-2026\nDATA1/immich@bdr-20261217-010000\nDATA1/immich@bdr-20261218-010000\n"), nil, nil
			case strings.HasPrefix(cmd, "zfs destroy "):
				destroyed = append(destroyed, args[1])
				return nil, nil, nil
			}
			return nil, nil, nil
		},
		streamFn: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			sentArgs = append(sentArgs, append([]string(nil), args...))
			_, _ = stdout.Write([]byte("ZFS-STREAM-DATA"))
			return nil
		},
	}

	env := Env{
		Runner: runner,
		Now:    func() time.Time { return time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC) },
	}

	// 1. Incremental backup uses latest @bdr-* and rotates oldest @bdr-* (keep=2), never touching @manual-2026.
	entry, err := BackupZFSDataset(context.Background(), env, ZFSBackupOptions{
		Dataset:       "DATA1/immich",
		Incremental:   true,
		KeepSnapshots: 2,
		DestDir:       destDir,
		JobID:         "job-inc",
	})
	if err != nil {
		t.Fatalf("BackupZFSDataset incremental failed: %v", err)
	}
	if !entry.Incremental || entry.BaseSnapshot != "DATA1/immich@bdr-20261218-010000" {
		t.Fatalf("expected incremental from 20261218, got %+v", entry)
	}
	if entry.Properties["mountpoint"] != "/mnt/data-immich" {
		t.Fatalf("expected mountpoint property preserved, got %+v", entry.Properties)
	}
	if len(sentArgs) != 1 || strings.Join(sentArgs[0], " ") != "send -i DATA1/immich@bdr-20261218-010000 DATA1/immich@bdr-20261219-140000" {
		t.Fatalf("unexpected zfs send args: %+v", sentArgs)
	}
	if len(destroyed) != 1 || destroyed[0] != "DATA1/immich@bdr-20261217-010000" {
		t.Fatalf("expected only oldest @bdr-* rotated, got %+v", destroyed)
	}

	// 2. ForceFull skips -i.
	sentArgs = nil
	fullEntry, err := BackupZFSDataset(context.Background(), env, ZFSBackupOptions{
		Dataset:     "DATA1/immich",
		Incremental: true,
		ForceFull:   true,
		DestDir:     destDir,
		JobID:       "job-full",
	})
	if err != nil {
		t.Fatalf("BackupZFSDataset force full failed: %v", err)
	}
	if fullEntry.Incremental || fullEntry.BaseSnapshot != "" {
		t.Fatalf("expected full backup, got %+v", fullEntry)
	}
	if len(sentArgs) != 1 || strings.Join(sentArgs[0], " ") != "send DATA1/immich@bdr-20261219-140000" {
		t.Fatalf("unexpected full zfs send args: %+v", sentArgs)
	}

	// 3. Receive round-trip decompresses zstd stream into zfs receive.
	var received []byte
	runner.streamFn = func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
		b, _ := io.ReadAll(stdin)
		received = b
		return nil
	}
	artPath := filepath.Join(destDir, filepath.FromSlash(fullEntry.Artifact))
	if err := ReceiveZFSDataset(context.Background(), env, artPath, "DATA2/immich", true); err != nil {
		t.Fatalf("ReceiveZFSDataset failed: %v", err)
	}
	if !bytes.Equal(received, []byte("ZFS-STREAM-DATA")) {
		t.Fatalf("unexpected received zfs stream: %q", string(received))
	}
}

func TestBackupZFSDatasetCleansSnapshotOnFailureOrCancel(t *testing.T) {
	destDir := t.TempDir()
	var destroyed []string

	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			switch {
			case strings.HasPrefix(cmd, "zfs get "):
				return []byte("type\tfilesystem\nmountpoint\t/mnt/files\n"), nil, nil
			case strings.HasPrefix(cmd, "zfs list -H -t snapshot"):
				return []byte(""), nil, nil
			case strings.HasPrefix(cmd, "zfs destroy "):
				if ctx.Err() != nil {
					t.Fatalf("cleanup destroy must use fresh non-canceled context")
				}
				destroyed = append(destroyed, args[1])
				return nil, nil, nil
			}
			return nil, nil, nil
		},
		streamFn: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			return errors.New("broken pipe")
		},
	}

	env := Env{
		Runner: runner,
		Now:    func() time.Time { return time.Date(2026, 12, 19, 14, 5, 0, 0, time.UTC) },
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := BackupZFSDataset(ctx, env, ZFSBackupOptions{
		Dataset: "DATA1/files",
		DestDir: destDir,
		JobID:   "job-fail",
	})
	if err == nil {
		t.Fatalf("expected error on failed zfs send")
	}
	if len(destroyed) != 1 || destroyed[0] != "DATA1/files@bdr-20261219-140500" {
		t.Fatalf("expected temporary snapshot cleanup on failure, got %+v", destroyed)
	}
}
