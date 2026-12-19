package proxmox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func TestRunRestoreRejectsTamperedManifestAndSupportsDryRun(t *testing.T) {
	backupDir := t.TempDir()
	artDir := filepath.Join(backupDir, "datasets")
	_ = os.MkdirAll(artDir, 0o755)
	artFile := filepath.Join(artDir, "DATA1__immich-job1.zfs.zst")
	_ = os.WriteFile(artFile, []byte("real-content"), 0o644)

	m := &Manifest{
		SchemaVersion: 1,
		JobID:         "job-restore-1",
		Hostname:      "pve",
		CreatedAt:     time.Now().UTC(),
		CompletedAt:   time.Now().UTC(),
		Datasets: []DatasetBackupEntry{
			{
				Dataset:  "DATA1/immich",
				Artifact: "datasets/DATA1__immich-job1.zfs.zst",
				SHA256:   "0000000000000000000000000000000000000000000000000000000000000000",
			},
		},
	}
	mPath := filepath.Join(backupDir, "manifest.json")
	if err := WriteManifest(mPath, m); err != nil {
		t.Fatal(err)
	}

	// 1. Tampered/bad SHA-256 must fail before any mutation.
	_, err := RunRestore(context.Background(), Env{Runner: &fakeRunner{}}, RestoreOptions{
		ManifestPath: mPath,
		DryRun:       true,
	})
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch pre-flight error, got %v", err)
	}

	// 2. Fix SHA-256 and run DryRun -> zero runner calls, status=planned.
	sum := sha256.Sum256([]byte("real-content"))
	m.Datasets[0].SHA256 = hex.EncodeToString(sum[:])
	_ = WriteManifest(mPath, m)

	runner := &fakeRunner{}
	rep, err := RunRestore(context.Background(), Env{Runner: runner}, RestoreOptions{
		ManifestPath: mPath,
		DryRun:       true,
		SkipNetwork:  true,
		PoolMap:      map[string]string{"DATA1": "DATA2"},
	})
	if err != nil {
		t.Fatalf("DryRun restore failed: %v", err)
	}
	if rep.Status != "planned" || len(runner.Calls()) != 0 {
		t.Fatalf("unexpected dry-run report or runner calls: %+v (calls=%d)", rep, len(runner.Calls()))
	}
	if rep.Stages[1].Applied[0] != "DATA2/immich" {
		t.Fatalf("expected PoolMap remap to DATA2/immich, got %+v", rep.Stages[1])
	}
}

func TestRunRestoreFourStagesSkipNetworkAndVerifyDiff(t *testing.T) {
	tmp := t.TempDir()
	backupDir := filepath.Join(tmp, "backup")
	pveDir := filepath.Join(tmp, "target", "etc", "pve")
	etcDir := filepath.Join(tmp, "target", "etc")
	rbDir := filepath.Join(tmp, "target", "var", "backups")
	lockPath := filepath.Join(tmp, "bdr-pve.lock")

	_ = os.MkdirAll(filepath.Join(pveDir, "qemu-server"), 0o755)
	_ = os.MkdirAll(filepath.Join(pveDir, "lxc"), 0o755)
	_ = os.MkdirAll(filepath.Join(etcDir, "network"), 0o755)
	_ = os.WriteFile(filepath.Join(etcDir, "network", "interfaces"), []byte("EXISTING-NIC-CONFIG"), 0o644)

	// Build a host config archive containing storage.cfg and etc/network/interfaces.
	hostSrc := filepath.Join(tmp, "host-src")
	_ = os.MkdirAll(filepath.Join(hostSrc, "etc", "pve"), 0o755)
	_ = os.MkdirAll(filepath.Join(hostSrc, "etc", "network"), 0o755)
	_ = os.WriteFile(filepath.Join(hostSrc, "etc", "pve", "storage.cfg"), []byte("dir: local\n\tpath /var/lib/vz\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hostSrc, "etc", "network", "interfaces"), []byte("OLD-NIC-CONFIG"), 0o644)
	hostArchiveBytes, _, err := packDirToTarZst(hostSrc)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(backupDir, "host"), 0o755)
	hostArtPath := filepath.Join(backupDir, "host", "proxsave.tar.zst")
	_ = os.WriteFile(hostArtPath, hostArchiveBytes, 0o644)
	hostSum := sha256.Sum256(hostArchiveBytes)

	// Build a dummy ZFS dataset artifact and vzdump artifact.
	_ = os.MkdirAll(filepath.Join(backupDir, "datasets"), 0o755)
	_ = os.MkdirAll(filepath.Join(backupDir, "volumes"), 0o755)
	dsFile := filepath.Join(backupDir, "datasets", "DATA1__immich.zfs.zst")
	_ = os.WriteFile(dsFile, hostArchiveBytes, 0o644) // valid zstd payload
	volFile := filepath.Join(backupDir, "volumes", "qemu-104.vma.zst")
	_ = os.WriteFile(volFile, []byte("VMA"), 0o644)
	volSum := sha256.Sum256([]byte("VMA"))

	m := &Manifest{
		SchemaVersion: 1,
		JobID:         "job-dr",
		Hostname:      "pve",
		CreatedAt:     time.Now().UTC(),
		CompletedAt:   time.Now().UTC(),
		HostConfig: &HostConfigBackup{
			Engine:   "proxsave-embedded",
			Artifact: "host/proxsave.tar.zst",
			SHA256:   hex.EncodeToString(hostSum[:]),
		},
		Datasets: []DatasetBackupEntry{
			{
				Dataset:    "DATA1/immich",
				Artifact:   "datasets/DATA1__immich.zfs.zst",
				SHA256:     hex.EncodeToString(hostSum[:]),
				Properties: map[string]string{"mountpoint": "/mnt/data-immich"},
			},
		},
		Volumes: []VolumeBackupEntry{
			{
				Kind:      "vzdump_qemu",
				VMID:      104,
				GuestType: "qemu",
				Storage:   "local-lvm",
				Artifact:  "volumes/qemu-104.vma.zst",
				SHA256:    hex.EncodeToString(volSum[:]),
			},
		},
	}
	mPath := filepath.Join(backupDir, "manifest.json")
	_ = WriteManifest(mPath, m)

	var order []string
	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			order = append(order, cmd)
			if name == "qmrestore" {
				_ = os.WriteFile(filepath.Join(pveDir, "qemu-server", "104.conf"), []byte("name: restored-vm\n"), 0o644)
			}
			if strings.HasPrefix(cmd, "zfs list -H -p") {
				return []byte("DATA1\tfilesystem\t100\t1000\t100\t/DATA1\nDATA1/immich\tfilesystem\t100\t1000\t100\t/mnt/data-immich\n"), nil, nil
			}
			return nil, nil, nil
		},
		streamFn: func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			order = append(order, name+" "+strings.Join(args, " "))
			_, _ = io.ReadAll(stdin)
			return nil
		},
	}

	env := Env{
		PVEDir:      pveDir,
		EtcDir:      etcDir,
		RollbackDir: rbDir,
		LockPath:    lockPath,
		Runner:      runner,
		Now:         time.Now,
	}

	rep, err := RunRestore(context.Background(), env, RestoreOptions{
		ManifestPath: mPath,
		SkipNetwork:  true,
		StorageMap:   map[string]string{"local-lvm": "DATA1"},
	})
	if err != nil {
		t.Fatalf("RunRestore failed: %v", err)
	}
	if rep.Status != "ok" || rep.Validation == nil || rep.Validation.MatchedDatasets != 1 || rep.Validation.MatchedGuests != 1 {
		t.Fatalf("unexpected restore report: %+v", rep)
	}

	// Verify --skip-network preserved existing interfaces file.
	nicBytes, _ := os.ReadFile(filepath.Join(etcDir, "network", "interfaces"))
	if string(nicBytes) != "EXISTING-NIC-CONFIG" {
		t.Fatalf("--skip-network failed to preserve interfaces, got %q", string(nicBytes))
	}
	// Verify storage.cfg was restored and rollback tarball created.
	if _, err := os.Stat(filepath.Join(pveDir, "storage.cfg")); err != nil {
		t.Fatalf("storage.cfg was not restored: %v", err)
	}
	if rep.Stages[0].RollbackPath == "" {
		t.Fatalf("expected rollback tarball path in stage 1")
	}
}

func TestRunRestoreAgeEncryptedHostAndVerifyMismatch(t *testing.T) {
	tmp := t.TempDir()
	backupDir := filepath.Join(tmp, "backup")
	pveDir := filepath.Join(tmp, "target", "etc", "pve")
	etcDir := filepath.Join(tmp, "target", "etc")
	rbDir := filepath.Join(tmp, "target", "var", "backups")
	lockPath := filepath.Join(tmp, "bdr-pve.lock")

	_ = os.MkdirAll(filepath.Join(pveDir, "qemu-server"), 0o755)
	_ = os.MkdirAll(filepath.Join(pveDir, "lxc"), 0o755)
	_ = os.MkdirAll(etcDir, 0o755)

	hostSrc := filepath.Join(tmp, "host-src")
	_ = os.MkdirAll(filepath.Join(hostSrc, "etc", "pve"), 0o755)
	_ = os.WriteFile(filepath.Join(hostSrc, "etc", "pve", "user.cfg"), []byte("user:root@pam:1\n"), 0o644)
	packed, _, err := packDirToTarZst(hostSrc)
	if err != nil {
		t.Fatal(err)
	}

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := encryptBytesWithAge(packed, id.Recipient().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(backupDir, "host"), 0o755)
	_ = os.WriteFile(filepath.Join(backupDir, "host", "proxsave.tar.zst.age"), enc, 0o644)
	encSum := sha256.Sum256(enc)

	m := &Manifest{
		SchemaVersion: 1,
		JobID:         "job-age-mismatch",
		Hostname:      "pve",
		CreatedAt:     time.Now().UTC(),
		CompletedAt:   time.Now().UTC(),
		HostConfig: &HostConfigBackup{
			Engine:    "proxsave-embedded",
			Artifact:  "host/proxsave.tar.zst.age",
			SHA256:    hex.EncodeToString(encSum[:]),
			Encrypted: true,
		},
		Datasets: []DatasetBackupEntry{
			{
				Dataset:    "DATA1/immich",
				Properties: map[string]string{"mountpoint": "/mnt/data-immich"},
			},
		},
	}
	mPath := filepath.Join(backupDir, "manifest.json")
	_ = WriteManifest(mPath, m)

	runner := &fakeRunner{
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			cmd := name + " " + strings.Join(args, " ")
			if strings.HasPrefix(cmd, "zfs list -H -p") {
				// Return wrong mountpoint to trigger Stage 4 mismatch.
				return []byte("DATA1\tfilesystem\t100\t1000\t100\t/DATA1\nDATA1/immich\tfilesystem\t100\t1000\t100\t/wrong/mount\n"), nil, nil
			}
			return nil, nil, nil
		},
	}

	env := Env{
		PVEDir:      pveDir,
		EtcDir:      etcDir,
		RollbackDir: rbDir,
		LockPath:    lockPath,
		Runner:      runner,
		Now:         time.Now,
	}

	rep, err := RunRestore(context.Background(), env, RestoreOptions{
		ManifestPath: mPath,
		Stages:       []string{"host", "verify"},
		AgeSecretKey: id.String(),
	})
	if err != nil {
		t.Fatalf("RunRestore failed: %v", err)
	}
	if rep.Status != "mismatch" || rep.Validation == nil || len(rep.Validation.MountpointMismatch) != 1 {
		t.Fatalf("expected mismatch report, got %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(pveDir, "user.cfg")); err != nil {
		t.Fatalf("expected decrypted user.cfg restored: %v", err)
	}
}
