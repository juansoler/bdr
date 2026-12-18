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

// TestUnManifestForRestoreToleratesLegacyAgentID reproduce el manifiesto que
// sellaban los agentes <= 0.18.1 (sin agent_id): la ruta de restauración debe
// admitirlo y la estricta no, para que una captura incompleta nunca vuelva a
// colarse.
func TestUnManifestForRestoreToleratesLegacyAgentID(t *testing.T) {
	legacy := &Manifest{
		SchemaVersion: 1, ManifestID: "img-legacy", RunID: "plan-1", Kind: "image",
		ImageMode: ModeRawDisk, Consistency: "crash_consistent", CapturedAt: "2026-11-30T08:00:00Z",
		Disks:   []Disk{{Index: 0, Table: "gpt", TotalBytes: 1024}},
		Streams: []Stream{{Disk: 0, Segment: 0, Name: "disk0-seg0000", Offset: 0, Bytes: 1024, Zero: true}},
	}
	raw, err := legacy.Seal()
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if _, err := UnManifest(raw); err == nil {
		t.Fatal("UnManifest estricto debe rechazar un manifiesto sin agent_id")
	}
	got, err := UnManifestForRestore(raw)
	if err != nil {
		t.Fatalf("UnManifestForRestore: %v", err)
	}
	if err := got.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure del manifiesto legado: %v", err)
	}

	// Rellenar agent_id y volver a sellar (lo que hace bdr-control al canjear
	// un código) da un manifiesto válido para la ruta estricta y con el sello
	// consistente.
	got.AgentID = "ag-1"
	resealed, err := got.Seal()
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	strict, err := UnManifest(resealed)
	if err != nil {
		t.Fatalf("UnManifest tras rellenar agent_id: %v", err)
	}
	if err := strict.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure tras re-sellar: %v", err)
	}

	// manifest_id y run_id siguen siendo obligatorios también al restaurar.
	broken := *got
	broken.RunID = ""
	if err := broken.ValidateForRestore(); err == nil {
		t.Fatal("ValidateForRestore debe seguir exigiendo run_id")
	}
}

// TestValidateConsistencyValues cubre el conjunto cerrado de consistency:
// los tres valores históricos y los que estampa BackupVM de Proxmox desde
// 0.20.5 (cold_stopped, cold_shutdown, quiesced, live_unquiesced). Un valor
// nuevo del agente que Validate rechace tumba el backup al sellar el
// manifiesto, DESPUÉS de subir todos los discos (regresión 0.20.5).
func TestValidateConsistencyValues(t *testing.T) {
	valid := []string{
		"crash_consistent", "app_consistent", "filesystem_consistent",
		"cold_stopped", "cold_shutdown", "quiesced", "live_unquiesced",
	}
	base := Manifest{
		SchemaVersion: 1, ManifestID: "img-cons", RunID: "run-cons", AgentID: "ag-1",
		Kind: "image", ImageMode: ModeRawDisk, CapturedAt: "2026-12-12T15:16:00Z",
		Disks: []Disk{{Index: 0, Table: "gpt", TotalBytes: 1024}},
	}
	for _, c := range valid {
		m := base
		m.Consistency = c
		if err := m.Validate(); err != nil {
			t.Fatalf("Validate con consistency %q: %v", c, err)
		}
		if err := m.ValidateForRestore(); err != nil {
			t.Fatalf("ValidateForRestore con consistency %q: %v", c, err)
		}
	}
	for _, c := range []string{"", "application", "crash", "shutdown", "snapshot"} {
		m := base
		m.Consistency = c
		if err := m.Validate(); err == nil {
			t.Fatalf("Validate debe rechazar consistency %q", c)
		}
	}
}

func TestManifestPVEHostSealAndVerify(t *testing.T) {
	m := &Manifest{
		SchemaVersion: 1,
		ManifestID:    "pve-host-1",
		RunID:         "inst-1",
		AgentID:       "ag-pve-1",
		Kind:          "pve_host",
		Consistency:   "filesystem_consistent",
		CapturedAt:    "2026-12-18T17:00:00Z",
		PVEHost: &PVEHostMeta{
			Node:          "pve1",
			PVEVersion:    "8.3.0",
			ArchiveSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Bridges:       []string{"vmbr0", "vmbr1"},
			FilesCount:    12,
		},
		Disks: []Disk{{Index: 0, TotalBytes: 4096}},
		Streams: []Stream{
			{Disk: 0, Segment: 0, Name: "pve-host-seg0000", Offset: 0, Bytes: 1234, SHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Blob: "b0"},
		},
	}
	raw, err := m.Seal()
	if err != nil {
		t.Fatalf("Seal pve_host: %v", err)
	}
	parsed, err := UnManifest(raw)
	if err != nil {
		t.Fatalf("UnManifest pve_host: %v", err)
	}
	if err := parsed.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure pve_host: %v", err)
	}
	if parsed.PVEHost == nil || parsed.PVEHost.Node != "pve1" {
		t.Fatalf("PVEHost metadata lost: %+v", parsed.PVEHost)
	}
}
