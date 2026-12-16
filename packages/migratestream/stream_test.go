package migratestream

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"
)

type memDiskTarget struct {
	buf       []byte
	zeroSeeks int
}

func (m *memDiskTarget) WriteAt(p []byte, off int64) (int, error) {
	copy(m.buf[off:], p)
	return len(p), nil
}

func (m *memDiskTarget) SeekZero(off, length int64) error {
	m.zeroSeeks++
	// El buffer ya arranca a ceros (simulando volumen thin limpio).
	return nil
}

func TestStreamRoundTripMixedDataAndZeros(t *testing.T) {
	// Disco 0: 2.5 MiB (1 MiB datos + 1 MiB ceros + 0.5 MiB datos)
	d0Size := int64(2*1024*1024 + 512*1024)
	d0 := make([]byte, d0Size)
	for i := 0; i < 1024*1024; i++ {
		d0[i] = byte((i*7 + 3) % 251)
	}
	for i := 2 * 1024 * 1024; i < len(d0); i++ {
		d0[i] = 0xAB
	}

	// Disco 1: 1 MiB todo ceros
	d1 := make([]byte, 1024*1024)

	hdr := Header{
		VMName: "test-vm",
		Config: map[string]string{"name": "test-vm", "cores": "4", "memory": "4096"},
		Disks: []DiskHeader{
			{Index: 0, Key: "scsi0", VirtualBytes: int64(len(d0))},
			{Index: 1, Key: "scsi1", VirtualBytes: int64(len(d1))},
		},
	}

	var wire bytes.Buffer
	w, err := NewWriter(&wire, hdr)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	ctx := context.Background()
	sha0, _, err := w.WriteDisk(ctx, 0, bytes.NewReader(d0), int64(len(d0)), nil)
	if err != nil {
		t.Fatalf("WriteDisk 0: %v", err)
	}
	sha1, _, err := w.WriteDisk(ctx, 1, bytes.NewReader(d1), int64(len(d1)), nil)
	if err != nil {
		t.Fatalf("WriteDisk 1: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Writer.Close: %v", err)
	}

	// El wire debe ser mucho menor que el tamaño raw gracias a zero-skip + zstd.
	if wire.Len() >= len(d0)+len(d1) {
		t.Fatalf("expected compressed wire (%d) < raw (%d)", wire.Len(), len(d0)+len(d1))
	}

	rd, err := NewReader(&wire)
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	defer rd.Close()

	if rd.Hdr.VMName != "test-vm" || len(rd.Hdr.Disks) != 2 {
		t.Fatalf("unexpected header: %+v", rd.Hdr)
	}

	targets := map[int]*memDiskTarget{
		0: {buf: make([]byte, len(d0))},
		1: {buf: make([]byte, len(d1))},
	}
	results, err := rd.ReceiveAll(ctx, func(d DiskHeader) (DiskTarget, func() error, error) {
		return targets[d.Index], func() error { return nil }, nil
	}, nil)
	if err != nil {
		t.Fatalf("ReceiveAll: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	if results[0].SHA256 != sha0 || results[1].SHA256 != sha1 {
		t.Fatalf("SHA mismatch: got (%s, %s), want (%s, %s)", results[0].SHA256, results[1].SHA256, sha0, sha1)
	}
	if !bytes.Equal(targets[0].buf, d0) || !bytes.Equal(targets[1].buf, d1) {
		t.Fatalf("received disk bytes differ from source")
	}
	if targets[0].zeroSeeks != 1 || targets[1].zeroSeeks != 1 {
		t.Fatalf("expected 1 zero seek per disk, got (%d, %d)", targets[0].zeroSeeks, targets[1].zeroSeeks)
	}
}

func TestStreamDetectsCorruptSHA(t *testing.T) {
	data := bytes.Repeat([]byte("hello-bdr-"), 4096)
	hdr := Header{
		VMName: "corrupt-vm",
		Disks:  []DiskHeader{{Index: 0, Key: "scsi0", VirtualBytes: int64(len(data))}},
	}
	var wire bytes.Buffer
	w, err := NewWriter(&wire, hdr)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	sum := sha256.Sum256(data)
	gotSHA, _, err := w.WriteDisk(context.Background(), 0, bytes.NewReader(data), int64(len(data)), nil)
	if err != nil {
		t.Fatalf("WriteDisk: %v", err)
	}
	if gotSHA != hex.EncodeToString(sum[:]) {
		t.Fatalf("sha mismatch")
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Corrompe el último byte del SHA256 en FrameDiskDone (justo antes de FrameEOF).
	raw := wire.Bytes()
	raw[len(raw)-2] ^= 0xff

	rd, err := NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	defer rd.Close()

	dst := &memDiskTarget{buf: make([]byte, len(data))}
	_, err = rd.ReceiveAll(context.Background(), func(d DiskHeader) (DiskTarget, func() error, error) {
		return dst, func() error { return nil }, nil
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "E_INTEGRITY") {
		t.Fatalf("expected E_INTEGRITY error, got %v", err)
	}
}

func TestStreamCanceledContext(t *testing.T) {
	data := make([]byte, DefaultChunkSize)
	hdr := Header{VMName: "cancel-vm", Disks: []DiskHeader{{Index: 0, Key: "scsi0", VirtualBytes: int64(len(data))}}}
	w, err := NewWriter(io.Discard, hdr)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	defer w.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = w.WriteDisk(ctx, 0, bytes.NewReader(data), int64(len(data)), nil)
	if err == nil {
		t.Fatal("expected context canceled error")
	}
}
