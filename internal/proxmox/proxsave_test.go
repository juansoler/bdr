package proxmox

import (
	"archive/tar"
	"bytes"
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
	"github.com/klauspost/compress/zstd"
)

func TestExternalProxSaveAndManifestVerification(t *testing.T) {
	destDir := t.TempDir()
	runner := &fakeRunner{
		lookPath: map[string]string{"proxsave": "/usr/local/bin/proxsave"},
		runFn: func(ctx context.Context, name string, args ...string) ([]byte, []byte, error) {
			if name != "/usr/local/bin/proxsave" {
				return nil, nil, nil
			}
			for i, a := range args {
				if a == "--version" {
					return []byte("proxsave v2.1.0\n"), nil, nil
				}
				if a == "--output" && i+1 < len(args) {
					outDir := args[i+1]
					art := filepath.Join(outDir, "proxsave-pve-20261219.tar.zst")
					if err := os.WriteFile(art, []byte("proxsave-archive-payload"), 0o644); err != nil {
						return nil, nil, err
					}
					return []byte("backup complete\n"), nil, nil
				}
			}
			return nil, nil, nil
		},
	}

	env := Env{
		Runner: runner,
		Now:    func() time.Time { return time.Date(2026, 12, 19, 13, 20, 0, 0, time.UTC) },
	}
	hc, err := RunProxSave(context.Background(), env, "20261219-132000", destDir, ProxSaveOptions{
		BinaryPath: "proxsave",
		ConfigPath: "/etc/proxsave/config.yml",
	})
	if err != nil {
		t.Fatalf("RunProxSave external failed: %v", err)
	}
	if hc.Engine != "proxsave-external" || hc.Version != "proxsave v2.1.0" {
		t.Fatalf("unexpected HostConfigBackup: %+v", hc)
	}

	sum := sha256.Sum256([]byte("proxsave-archive-payload"))
	if hc.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha256 mismatch: got %s", hc.SHA256)
	}

	m := &Manifest{
		SchemaVersion: 1,
		JobID:         "20261219-132000",
		Hostname:      "pve",
		CreatedAt:     env.Now(),
		CompletedAt:   env.Now(),
		HostConfig:    hc,
	}
	mPath := filepath.Join(destDir, "manifest.json")
	if err := WriteManifest(mPath, m); err != nil {
		t.Fatalf("WriteManifest failed: %v", err)
	}
	loaded, err := ReadManifest(mPath)
	if err != nil {
		t.Fatalf("ReadManifest failed: %v", err)
	}
	if err := VerifyManifestArtifacts(destDir, loaded); err != nil {
		t.Fatalf("VerifyManifestArtifacts failed: %v", err)
	}

	// Tamper artifact and verify rejection.
	artFull := filepath.Join(destDir, filepath.FromSlash(hc.Artifact))
	if err := os.WriteFile(artFull, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyManifestArtifacts(destDir, loaded); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected sha256 mismatch error, got %v", err)
	}
}

func TestPackDirToTarZstAndAgeRoundTrip(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "etc", "pve"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "etc", "pve", "storage.cfg"), []byte("dir: local\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	packed, count, err := packDirToTarZst(src)
	if err != nil || count != 1 {
		t.Fatalf("packDirToTarZst failed (count=%d): %v", count, err)
	}

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	enc, err := encryptBytesWithAge(packed, id.Recipient().String())
	if err != nil {
		t.Fatalf("encryptBytesWithAge failed: %v", err)
	}
	dec, err := decryptBytesWithAge(enc, id.String())
	if err != nil {
		t.Fatalf("decryptBytesWithAge failed: %v", err)
	}
	if !bytes.Equal(packed, dec) {
		t.Fatalf("age round-trip mismatch")
	}

	zr, err := zstd.NewReader(bytes.NewReader(dec))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	hdr, err := tr.Next()
	if err != nil || hdr.Name != "etc/pve/storage.cfg" {
		t.Fatalf("unexpected tar entry: %v (%v)", hdr, err)
	}
	content, err := io.ReadAll(tr)
	if err != nil || string(content) != "dir: local\n" {
		t.Fatalf("unexpected tar content: %q (%v)", string(content), err)
	}
}
