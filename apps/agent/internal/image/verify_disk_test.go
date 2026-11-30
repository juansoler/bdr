package image

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

func TestVerifyTargetDiskBitExact(t *testing.T) {
	dir := t.TempDir()
	diskPath := filepath.Join(dir, "disk.img")

	part0 := bytes.Repeat([]byte("A"), 4096)
	part1 := make([]byte, 4096) // todo ceros
	part2 := bytes.Repeat([]byte("Z"), 4096)
	full := append(append([]byte(nil), part0...), part1...)
	full = append(full, part2...)
	if err := os.WriteFile(diskPath, full, 0o644); err != nil {
		t.Fatal(err)
	}

	h0 := sha256.Sum256(part0)
	h2 := sha256.Sum256(part2)
	hFull := sha256.Sum256(full)

	m := pkgimg.Manifest{
		SchemaVersion: 1,
		ManifestID:    "m1",
		RunID:         "r1",
		AgentID:       "a1",
		Kind:          "image",
		Consistency:   "crash_consistent",
		CapturedAt:    "2026-11-30T08:00:00Z",
		Disks: []pkgimg.Disk{
			{Index: 0, TotalBytes: int64(len(full)), SHA256: hex.EncodeToString(hFull[:])},
		},
		Streams: []pkgimg.Stream{
			{Disk: 0, Segment: 0, Name: "seg0", Offset: 0, Bytes: 4096, SHA256: hex.EncodeToString(h0[:]), Blob: "b0"},
			{Disk: 0, Segment: 1, Name: "seg1", Offset: 4096, Bytes: 4096, Zero: true},
			{Disk: 0, Segment: 2, Name: "seg2", Offset: 8192, Bytes: 4096, SHA256: hex.EncodeToString(h2[:]), Blob: "b2"},
		},
	}

	ctx := context.Background()
	if err := VerifyTargetDisk(ctx, diskPath, m, 0, int64(len(full)), nil); err != nil {
		t.Fatalf("VerifyTargetDisk falló en disco íntegro: %v", err)
	}

	// Corromper 1 byte en tramo Zero.
	corruptZero := append([]byte(nil), full...)
	corruptZero[5000] = 0x01
	if err := os.WriteFile(diskPath, corruptZero, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyTargetDisk(ctx, diskPath, m, 0, int64(len(full)), nil); err == nil {
		t.Fatal("esperaba error por byte no-cero en segmento Zero")
	}

	// Restaurar y corromper 1 bit en tramo de datos.
	corruptData := append([]byte(nil), full...)
	corruptData[9000] ^= 0x01
	if err := os.WriteFile(diskPath, corruptData, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifyTargetDisk(ctx, diskPath, m, 0, int64(len(full)), nil); err == nil {
		t.Fatal("esperaba error por bit corrupto en segmento de datos")
	}
}
