package integrity

import (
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
)

func TestBuildAndVerifyManifestBitExact(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel string, data []byte) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("a.txt", []byte("hola mundo\n"))
	mustWrite("sub/empty.bin", nil)
	big := bytes.Repeat([]byte{0x5A, 0xA5, 0x00, 0xFF}, 300*1024)
	mustWrite("sub/big.bin", big)
	if err := os.MkdirAll(filepath.Join(dir, "empty-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(dir, "link-a")); err != nil {
		t.Fatal(err)
	}
	mustWrite("ignored.tmp", []byte("skip"))

	ignore := func(rel string, isDir bool) bool {
		return strings.HasSuffix(rel, ".tmp")
	}

	ctx := context.Background()
	pre, err := PreScanTree(dir, ignore)
	if err != nil {
		t.Fatal(err)
	}
	m, sums, err := BuildManifest(ctx, dir, pre, ignore, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.FilesCount != 3 || m.DirsCount != 2 || m.SymlinksCount != 1 {
		t.Fatalf("contadores inesperados: %+v", m)
	}
	if m.RootSHA256 == "" {
		t.Fatal("RootSHA256 vacío")
	}

	parsed, err := ParseSHA256Sums(sums)
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 3 {
		t.Fatalf("SHA256SUMS debe tener 3 entradas, got %d", len(parsed))
	}
	expectedBig := sha256.Sum256(big)
	if parsed["sub/big.bin"] != hex.EncodeToString(expectedBig[:]) {
		t.Fatalf("hash incorrecto para sub/big.bin")
	}

	// Verificación intacta.
	rep, err := VerifyDirectory(ctx, dir, m, nil, nil)
	if err != nil {
		t.Fatalf("VerifyDirectory falló: %v", err)
	}
	if rep.FilesChecked != 3 || rep.DirsChecked != 2 || rep.SymlinksChecked != 1 {
		t.Fatalf("reporte inesperado: %+v", rep)
	}

	// Corromper 1 solo bit en sub/big.bin.
	pBig := filepath.Join(dir, "sub", "big.bin")
	raw, _ := os.ReadFile(pBig)
	raw[len(raw)/2] ^= 0x01
	if err := os.WriteFile(pBig, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyDirectory(ctx, dir, m, nil, nil); err == nil {
		t.Fatal("esperaba error por corrupción de 1 bit en sub/big.bin")
	}
}

func TestHotFileFallbackReader(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "live.log")
	if err := os.WriteFile(p, []byte("estado-1"), 0o644); err != nil {
		t.Fatal(err)
	}
	pre, err := PreScanTree(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Simular mutación en disco mientras corre el backup.
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(p, []byte("estado-2-mutado"), 0o644); err != nil {
		t.Fatal(err)
	}

	snapshotBytes := []byte("estado-capturado-en-snapshot")
	m, _, err := BuildManifest(context.Background(), dir, pre, nil, func(rel string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(snapshotBytes)), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if m.HotFilesCount != 1 || !m.Entries[0].MutatedDuringBackup {
		t.Fatalf("esperaba hot file marcado: %+v", m)
	}
	want := sha256.Sum256(snapshotBytes)
	if m.Entries[0].SHA256 != hex.EncodeToString(want[:]) {
		t.Fatalf("debe usar hash del snapshot, got %s", m.Entries[0].SHA256)
	}
}

func TestVerifyDirectoryRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	m := &FileManifest{
		SchemaVersion: 1,
		Entries: []Entry{
			{Path: "../outside.txt", Type: TypeFile, Size: 1},
		},
	}
	if _, err := VerifyDirectory(context.Background(), dir, m, nil, nil); err == nil {
		t.Fatal("expected VerifyDirectory to reject ../outside.txt traversal")
	}
}
