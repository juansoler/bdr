package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

func TestDiscoverAndRestoreBareMetalMultiDisk(t *testing.T) {
	ctx := context.Background()
	repoRoot := t.TempDir()
	outDir := t.TempDir()

	disk0Data := bytes.Repeat([]byte("SISTEMA-UEFI-GPT-BLOQUE-"), 256) // 6144 bytes
	zeroHole := make([]byte, 4096)
	disk0Tail := bytes.Repeat([]byte("DATOS-FINALES-DISCO0----"), 128) // 3072 bytes
	wantDisk0 := append(append([]byte{}, disk0Data...), zeroHole...)
	wantDisk0 = append(wantDisk0, disk0Tail...)

	disk1Data := bytes.Repeat([]byte("DISCO-SECUNDARIO-SQL----"), 256) // 6144 bytes

	sum0Head := sha256.Sum256(disk0Data)
	sum0Tail := sha256.Sum256(disk0Tail)
	sumDisk0 := sha256.Sum256(wantDisk0)
	sumDisk1 := sha256.Sum256(disk1Data)

	blobDir := "backup/srv-prod/2026-12-01/image"
	if err := os.MkdirAll(filepath.Join(repoRoot, filepath.FromSlash(blobDir)), 0o755); err != nil {
		t.Fatal(err)
	}
	blob0HeadKey := blobDir + "/" + hex.EncodeToString(sum0Head[:])
	blob0TailKey := blobDir + "/" + hex.EncodeToString(sum0Tail[:])
	blob1Key := blobDir + "/" + hex.EncodeToString(sumDisk1[:])

	for key, content := range map[string][]byte{
		blob0HeadKey: disk0Data,
		blob0TailKey: disk0Tail,
		blob1Key:     disk1Data,
	} {
		if err := os.WriteFile(filepath.Join(repoRoot, filepath.FromSlash(key)), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	manifest := pkgimg.Manifest{
		SchemaVersion: pkgimg.SchemaVersion,
		ManifestID:    "mf-multi",
		RunID:         "run-multi",
		AgentID:       "ag-prod",
		Host:          pkgimg.Host{Hostname: "srv-prod", OSFamily: "windows", OSVersion: "2022", Arch: "amd64"},
		Kind:          "image",
		ImageMode:     pkgimg.ModeVSSVolumes,
		Consistency:   "crash_consistent",
		CapturedAt:    time.Now().UTC().Format(time.RFC3339),
		Security:      pkgimg.Security{BootMode: "uefi"},
		Disks: []pkgimg.Disk{
			{Index: 0, Table: "gpt", SectorSize: 512, TotalBytes: int64(len(wantDisk0)), SHA256: hex.EncodeToString(sumDisk0[:])},
			{Index: 1, Table: "gpt", SectorSize: 512, TotalBytes: int64(len(disk1Data)), SHA256: hex.EncodeToString(sumDisk1[:])},
		},
		Streams: []pkgimg.Stream{
			{
				Disk: 0, Segment: 0, Name: "disk0-seg0000",
				Offset: 0, Bytes: int64(len(disk0Data)),
				SHA256: hex.EncodeToString(sum0Head[:]), Blob: blob0HeadKey, State: pkgimg.SegmentCompleted,
			},
			{
				Disk: 0, Segment: 1, Name: "disk0-seg0001",
				Offset: int64(len(disk0Data)), Bytes: int64(len(zeroHole)),
				Zero: true, State: pkgimg.SegmentCompleted,
			},
			{
				Disk: 0, Segment: 2, Name: "disk0-seg0002",
				Offset: int64(len(disk0Data) + len(zeroHole)), Bytes: int64(len(disk0Tail)),
				SHA256: hex.EncodeToString(sum0Tail[:]), Blob: blob0TailKey, State: pkgimg.SegmentCompleted,
			},
			{
				Disk: 1, Segment: 0, Name: "disk1-seg0000",
				Offset: 0, Bytes: int64(len(disk1Data)),
				SHA256: hex.EncodeToString(sumDisk1[:]), Blob: blob1Key, State: pkgimg.SegmentCompleted,
			},
		},
	}
	sealed, err := manifest.Seal()
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	manifestKey := blobDir + "/manifest-mf-multi.json"
	if err := os.WriteFile(filepath.Join(repoRoot, filepath.FromSlash(manifestKey)), sealed, 0o644); err != nil {
		t.Fatal(err)
	}

	creds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem,
		Path: repoRoot,
	}

	// 1. Break-Glass: descubrir manifiestos sin plano de control.
	found, err := DiscoverStorageManifests(ctx, creds)
	if err != nil {
		t.Fatalf("DiscoverStorageManifests: %v", err)
	}
	if len(found) != 1 || found[0].ManifestKey != manifestKey || found[0].Manifest.Host.Hostname != "srv-prod" {
		t.Fatalf("descubrimiento inesperado: %+v", found)
	}

	// 2. Rechazar si el disco físico destino es más pequeño que el original.
	smallErr := RestoreBareMetal(ctx, BareMetalRestoreOptions{
		Credentials: creds,
		Manifest:    found[0].Manifest,
		Targets: []BareMetalDiskTarget{
			{DiskIndex: 0, TargetPath: filepath.Join(outDir, "small.raw"), DeviceSize: 1024},
		},
		Verify: true,
	})
	if smallErr == nil || !strings.Contains(smallErr.Error(), "smaller than original disk") {
		t.Fatalf("esperaba error por disco destino pequeño, got: %v", smallErr)
	}

	// 3. Restaurar en streaming ambos discos con verificación física SHA-256.
	dst0 := filepath.Join(outDir, "disk0.raw")
	dst1 := filepath.Join(outDir, "disk1.raw")
	phasesSeen := map[string]bool{}
	err = RestoreBareMetal(ctx, BareMetalRestoreOptions{
		Credentials: creds,
		Manifest:    found[0].Manifest,
		Targets: []BareMetalDiskTarget{
			{DiskIndex: 0, TargetPath: dst0},
			{DiskIndex: 1, TargetPath: dst1},
		},
		Verify: true,
		Progress: func(p BareMetalProgress) {
			phasesSeen[p.Phase] = true
		},
	})
	if err != nil {
		t.Fatalf("RestoreBareMetal: %v", err)
	}
	if !phasesSeen["writing"] || !phasesSeen["verifying"] {
		t.Fatalf("fases de progreso incompletas: %+v", phasesSeen)
	}

	got0, err := os.ReadFile(dst0)
	if err != nil || !bytes.Equal(got0, wantDisk0) {
		t.Fatalf("contenido de disco 0 no coincide (len=%d want=%d err=%v)", len(got0), len(wantDisk0), err)
	}
	got1, err := os.ReadFile(dst1)
	if err != nil || !bytes.Equal(got1, disk1Data) {
		t.Fatalf("contenido de disco 1 no coincide (len=%d want=%d err=%v)", len(got1), len(disk1Data), err)
	}

	// 4. El operador omite la verificación (ESC): no es un error, el disco
	// queda escrito y se registra qué discos no se verificaron.
	dst0b := filepath.Join(outDir, "disk0-skip.raw")
	dst1b := filepath.Join(outDir, "disk1-skip.raw")
	skipped := map[int]bool{}
	var avisos []string
	err = RestoreBareMetal(ctx, BareMetalRestoreOptions{
		Credentials: creds,
		Manifest:    found[0].Manifest,
		Targets: []BareMetalDiskTarget{
			{DiskIndex: 0, TargetPath: dst0b},
			{DiskIndex: 1, TargetPath: dst1b},
		},
		Verify:        true,
		SkipVerify:    func() bool { return true },
		VerifySkipped: func(idx int) { skipped[idx] = true },
		Warn:          func(msg string) { avisos = append(avisos, msg) },
	})
	if err != nil {
		t.Fatalf("RestoreBareMetal con verificación omitida: %v", err)
	}
	if !skipped[0] || !skipped[1] {
		t.Fatalf("debían omitirse ambos discos, got %+v", skipped)
	}
	if len(avisos) != 2 || !strings.Contains(avisos[0], "skipped") {
		t.Fatalf("avisos de omisión inesperados: %+v", avisos)
	}
	got0b, err := os.ReadFile(dst0b)
	if err != nil || !bytes.Equal(got0b, wantDisk0) {
		t.Fatalf("disco 0 omitiendo verificación no coincide: len=%d err=%v", len(got0b), err)
	}
}
