package image

import (
	"testing"
)

func TestManifestSealAndVerifyStructure(t *testing.T) {
	m := &Manifest{
		SchemaVersion: 1,
		ManifestID:    "img-1",
		RunID:         "run-1",
		AgentID:       "ag-1",
		Kind:          "image",
		ImageMode:     ModeRawDisk,
		Consistency:   "crash_consistent",
		CapturedAt:    "2026-11-30T08:00:00Z",
		Disks: []Disk{
			{Index: 0, Table: "gpt", TotalBytes: 2048, SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		},
		Streams: []Stream{
			{Disk: 0, Segment: 0, Name: "disk0-seg0000", Offset: 0, Bytes: 1024, SHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Blob: "b0"},
			{Disk: 0, Segment: 1, Name: "disk0-seg0001", Offset: 1024, Bytes: 1024, Zero: true},
		},
	}

	raw, err := m.Seal()
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if m.Tooling.ManifestSHA256 == "" {
		t.Fatal("ManifestSHA256 vacío")
	}
	parsed, err := UnManifest(raw)
	if err != nil {
		t.Fatalf("UnManifest: %v", err)
	}
	if err := parsed.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure: %v", err)
	}

	// Alterar un campo rompe el sello.
	parsed.Disks[0].TotalBytes = 4096
	if err := parsed.VerifyStructure(); err == nil {
		t.Fatal("esperaba error por alterar el manifiesto sellado")
	}

	// Sin sello pero con hueco en streams también falla.
	parsed.Tooling.ManifestSHA256 = ""
	if err := parsed.VerifyStructure(); err == nil {
		t.Fatal("esperaba error por cobertura de streams != total_bytes")
	}
}
