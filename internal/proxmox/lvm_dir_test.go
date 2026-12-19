package proxmox

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupGuestVzdumpAndFallbackStop(t *testing.T) {
	destDir := t.TempDir()
	confPath := filepath.Join(t.TempDir(), "104.conf")
	if err := os.WriteFile(confPath, []byte("name: lab-vm\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var modes []string
	runner := &fakeRunner{
		streamFn: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			for i, a := range args {
				if a == "--mode" && i+1 < len(args) {
					modes = append(modes, args[i+1])
					if args[i+1] == "snapshot" {
						return errors.New("snapshot not supported")
					}
				}
			}
			_, _ = stdout.Write([]byte("VMA-STREAM-DATA"))
			return nil
		},
	}

	env := Env{Runner: runner, Now: func() time.Time { return time.Date(2026, 12, 19, 14, 10, 0, 0, time.UTC) }}
	entry, err := BackupGuestVzdump(context.Background(), env, GuestInfo{
		VMID: 104, Type: "qemu", Name: "lab-vm", ConfigPath: confPath,
	}, destDir, "job1", true)
	if err != nil {
		t.Fatalf("BackupGuestVzdump failed: %v", err)
	}
	if len(modes) != 2 || modes[0] != "snapshot" || modes[1] != "stop" {
		t.Fatalf("expected snapshot->stop fallback, got %+v", modes)
	}
	if entry.Mode != "stop" || entry.ConfigFile == "" || entry.SHA256 == "" {
		t.Fatalf("unexpected VolumeBackupEntry: %+v", entry)
	}
}

func TestBackupLooseLVMVolumeCleanupDefer(t *testing.T) {
	destDir := t.TempDir()
	var cmds []string
	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmds = append(cmds, name+" "+strings.Join(args, " "))
			return nil, nil, nil
		},
		streamFn: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			_, _ = stdout.Write([]byte("RAW-LV-DATA"))
			return nil
		},
	}

	env := Env{Runner: runner, Now: func() time.Time { return time.Date(2026, 12, 19, 14, 12, 0, 0, time.UTC) }}
	entry, err := BackupLooseLVMVolume(context.Background(), env, "pve", "vm-999-orphan", destDir, "job2")
	if err != nil {
		t.Fatalf("BackupLooseLVMVolume failed: %v", err)
	}
	if entry.Kind != "lv_raw" || entry.SHA256 == "" {
		t.Fatalf("unexpected lv entry: %+v", entry)
	}
	if len(cmds) != 2 || !strings.HasPrefix(cmds[0], "lvcreate -s") || !strings.HasPrefix(cmds[1], "lvremove -f pve/bdr-snap-") {
		t.Fatalf("expected lvcreate + lvremove defer, got %+v", cmds)
	}
}

func TestBackupDirStorageIncrementalIndex(t *testing.T) {
	storageDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(storageDir, "template", "iso"), 0o755); err != nil {
		t.Fatal(err)
	}
	isoPath := filepath.Join(storageDir, "template", "iso", "debian.iso")
	if err := os.WriteFile(isoPath, []byte("ISO-CONTENT-1"), 0o644); err != nil {
		t.Fatal(err)
	}

	destDir := t.TempDir()
	env := Env{Now: func() time.Time { return time.Date(2026, 12, 19, 14, 15, 0, 0, time.UTC) }}
	st := StorageInfo{Name: "local", Type: "dir", Path: storageDir, Status: "active"}

	first, err := BackupDirStorage(context.Background(), env, st, destDir, "job-a", nil)
	if err != nil {
		t.Fatalf("first BackupDirStorage failed: %v", err)
	}
	if first.Artifact == "" || len(first.Files) != 1 || first.Files[0].Unchanged {
		t.Fatalf("unexpected first dir backup: %+v", first)
	}

	prevIdx := map[string]FileHashEntry{}
	for _, f := range first.Files {
		prevIdx[f.RelPath] = f
	}
	second, err := BackupDirStorage(context.Background(), env, st, destDir, "job-b", prevIdx)
	if err != nil {
		t.Fatalf("second BackupDirStorage failed: %v", err)
	}
	if second.Artifact != "" || len(second.Files) != 1 || !second.Files[0].Unchanged {
		t.Fatalf("expected unchanged file skipped in second run, got %+v", second)
	}
}

func TestRunBackupOrchestratorEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	pveDir := filepath.Join(tmp, "etc", "pve")
	isoDir := filepath.Join(tmp, "var", "lib", "vz")
	destRoot := filepath.Join(tmp, "repo")
	lockPath := filepath.Join(tmp, "bdr-pve.lock")

	_ = os.MkdirAll(filepath.Join(pveDir, "qemu-server"), 0o755)
	_ = os.MkdirAll(filepath.Join(pveDir, "lxc"), 0o755)
	_ = os.MkdirAll(filepath.Join(isoDir, "template", "iso"), 0o755)
	_ = os.WriteFile(filepath.Join(isoDir, "template", "iso", "pve.iso"), []byte("ISO"), 0o644)
	_ = os.WriteFile(filepath.Join(pveDir, "storage.cfg"), []byte("dir: local\n\tpath "+isoDir+"\n\tcontent iso\n\nzfspool: DATA1\n\tpool DATA1\n\tcontent images,rootdir\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pveDir, "qemu-server", "104.conf"), []byte(mustReadFixture(t, "qemu-104.conf")), 0o644)

	runner := &fakeRunner{
		lookPath: map[string]string{"proxsave": "/usr/local/bin/proxsave"},
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			switch {
			case name == "/usr/local/bin/proxsave":
				for i, a := range args {
					if a == "--output" && i+1 < len(args) {
						_ = os.WriteFile(filepath.Join(args[i+1], "host.tar.zst"), []byte("HOST"), 0o644)
					}
				}
				return []byte("ok\n"), nil, nil
			case cmd == "pveversion":
				return []byte("pve-manager/8.3.0/abc\n"), nil, nil
			case cmd == "pvesm status":
				return []byte("Name Type Status Total Used Available %\nlocal dir active 100 10 90 10%\nDATA1 zfspool active 1000 100 900 10%\n"), nil, nil
			case strings.HasPrefix(cmd, "zfs list -H -p"):
				return []byte(mustReadFixture(t, "zfs_list.txt")), nil, nil
			case strings.HasPrefix(cmd, "zfs get "):
				return []byte("type\tfilesystem\nmountpoint\t/mnt/data-immich\n"), nil, nil
			case strings.HasPrefix(cmd, "zfs list -H -t snapshot"):
				return nil, nil, nil
			case strings.HasPrefix(cmd, "pvesm list "):
				return nil, nil, nil
			}
			return nil, nil, nil
		},
		streamFn: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			_, _ = stdout.Write([]byte("STREAM-" + name))
			return nil
		},
	}

	env := Env{
		PVEDir:   pveDir,
		LockPath: lockPath,
		TempDir:  tmp,
		Runner:   runner,
		Now:      func() time.Time { return time.Date(2026, 12, 19, 14, 20, 0, 0, time.UTC) },
		Hostname: func() (string, error) { return "pve", nil },
	}

	m, mPath, err := RunBackup(context.Background(), env, BackupOptions{
		Dest:        destRoot,
		JobID:       "20261219-142000",
		IncludeHost: true,
		ProxSave:    ProxSaveOptions{BinaryPath: "proxsave"},
		Datasets:    []string{"DATA1/immich"},
		Guests:      []int{104},
		DirStorages: []string{"local"},
	})
	if err != nil {
		t.Fatalf("RunBackup failed: %v", err)
	}
	if m.HostConfig == nil || len(m.Datasets) != 1 || len(m.Volumes) != 1 || len(m.Dirs) != 1 {
		t.Fatalf("incomplete manifest: %+v", m)
	}
	jobDir := filepath.Dir(mPath)
	if err := VerifyManifestArtifacts(jobDir, m); err != nil {
		t.Fatalf("VerifyManifestArtifacts failed: %v", err)
	}
}
