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

func TestManifestVSSExcludesSealRoundtrip(t *testing.T) {
	m := &Manifest{
		SchemaVersion: 1,
		ManifestID:    "img-vss-1",
		RunID:         "run-vss-1",
		AgentID:       "ag-win-1",
		Kind:          "image",
		ImageMode:     ModeVSSVolumes,
		Consistency:   "app_consistent",
		CapturedAt:    "2026-12-01T10:00:00Z",
		Excludes:      []string{`C:\DATA`},
		Disks: []Disk{
			{
				Index:      0,
				Table:      "gpt",
				TotalBytes: 2048,
				SHA256:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Partitions: []Partition{
					{Index: 1, Offset: 0, Size: 1024, Role: RoleESP, Filesystem: "fat32"},
					{Index: 2, Offset: 1024, Size: 1024, Role: RoleOS, Filesystem: "ntfs", MountPoint: `C:\`, ExcludedPaths: []string{"/DATA"}},
				},
			},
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
	parsed, err := UnManifest(raw)
	if err != nil {
		t.Fatalf("UnManifest: %v", err)
	}
	if err := parsed.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure: %v", err)
	}
	if len(parsed.Excludes) != 1 || parsed.Excludes[0] != `C:\DATA` {
		t.Fatalf("Excludes = %v", parsed.Excludes)
	}
	if got := parsed.Disks[0].Partitions[1].ExcludedPaths; len(got) != 1 || got[0] != "/DATA" {
		t.Fatalf("Partition.ExcludedPaths = %v", got)
	}
}
