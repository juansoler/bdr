package diskresize

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"testing"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestStreamReaderAt_ZeroAndCacheAndSHA(t *testing.T) {
	seg0 := bytes.Repeat([]byte{0xAA}, 4096)
	seg2 := bytes.Repeat([]byte{0xBB}, 4096)
	streams := []pkgimg.Stream{
		{Disk: 0, Segment: 0, Name: "s0", Offset: 0, Bytes: 4096, SHA256: sha256Hex(seg0)},
		{Disk: 0, Segment: 1, Name: "s1", Offset: 4096, Bytes: 4096, Zero: true},
		{Disk: 0, Segment: 2, Name: "s2", Offset: 8192, Bytes: 4096, SHA256: sha256Hex(seg2)},
	}
	fetches := 0
	r, err := NewStreamReaderAt(context.Background(), streams, 12288, func(_ context.Context, s pkgimg.Stream) ([]byte, error) {
		fetches++
		switch s.Name {
		case "s0":
			return seg0, nil
		case "s2":
			return seg2, nil
		default:
			return nil, fmt.Errorf("unexpected fetch %s", s.Name)
		}
	}, 2)
	if err != nil {
		t.Fatalf("NewStreamReaderAt: %v", err)
	}

	buf := make([]byte, 12288)
	n, err := r.ReadAt(buf, 0)
	if err != nil || n != 12288 {
		t.Fatalf("ReadAt n=%d err=%v", n, err)
	}
	if !bytes.Equal(buf[0:4096], seg0) {
		t.Fatal("seg0 mismatch")
	}
	if !bytes.Equal(buf[4096:8192], make([]byte, 4096)) {
		t.Fatal("zero segment not zeroed")
	}
	if !bytes.Equal(buf[8192:12288], seg2) {
		t.Fatal("seg2 mismatch")
	}
	if fetches != 2 {
		t.Fatalf("expected 2 fetches (zero skipped), got %d", fetches)
	}

	// Re-leer seg0 debe salir de caché LRU.
	small := make([]byte, 16)
	if _, err := r.ReadAt(small, 100); err != nil {
		t.Fatalf("cached ReadAt: %v", err)
	}
	if fetches != 2 {
		t.Fatalf("expected cache hit (fetches=2), got %d", fetches)
	}
}

func TestStreamReaderAt_BadSHA(t *testing.T) {
	seg0 := bytes.Repeat([]byte{0x11}, 1024)
	streams := []pkgimg.Stream{
		{Disk: 0, Segment: 0, Name: "s0", Offset: 0, Bytes: 1024, SHA256: "deadbeef"},
	}
	r, err := NewStreamReaderAt(context.Background(), streams, 1024, func(_ context.Context, _ pkgimg.Stream) ([]byte, error) {
		return seg0, nil
	}, 2)
	if err != nil {
		t.Fatalf("NewStreamReaderAt: %v", err)
	}
	buf := make([]byte, 1024)
	if _, err := r.ReadAt(buf, 0); err == nil {
		t.Fatal("expected SHA-256 mismatch error")
	}
}

func TestCoWBlockDevice_ReadWriteOverlay(t *testing.T) {
	baseData := bytes.Repeat([]byte{0x42}, 3*4096)
	cow, err := NewCoWBlockDevice(bytes.NewReader(baseData), int64(len(baseData)), t.TempDir(), 4096)
	if err != nil {
		t.Fatalf("NewCoWBlockDevice: %v", err)
	}
	defer cow.Close()

	// Escritura parcial cruzando frontera de bloque.
	patch := []byte("HELLO-COW-WORLD")
	off := int64(4090)
	if _, err := cow.WriteAt(patch, off); err != nil {
		t.Fatalf("WriteAt: %v", err)
	}

	got := make([]byte, len(baseData))
	n, err := cow.ReadAt(got, 0)
	if err != nil && err != io.EOF {
		t.Fatalf("ReadAt: %v", err)
	}
	if n != len(baseData) {
		t.Fatalf("expected %d bytes, got %d", len(baseData), n)
	}
	if !bytes.Equal(got[off:off+int64(len(patch))], patch) {
		t.Fatalf("patched region mismatch: got %q", got[off:off+int64(len(patch))])
	}
	// El buffer base no debe haber cambiado.
	if baseData[off] != 0x42 {
		t.Fatal("base data was mutated!")
	}
	// Bytes no tocados conservan el valor original.
	if got[0] != 0x42 || got[len(got)-1] != 0x42 {
		t.Fatal("untouched bytes changed")
	}
}
