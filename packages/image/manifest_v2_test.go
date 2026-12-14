// Tests del manifiesto v2: validación, compatibilidad v1, sellado y
// cobertura de esquema JSON (docs/esquemas/manifest-v2.schema.json).
package image

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func validV2Manifest() *Manifest {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m := &Manifest{
		SchemaVersion: SchemaVersionV2,
		ManifestID:    "vmw-inst1-vm-101-1765706400000",
		RunID:         "run-1",
		AgentID:       "agent-1",
		Kind:          "vm",
		ImageMode:     ModeRawDisk,
		Consistency:   "cold_stopped",
		CapturedAt:    now.UTC().Format(time.RFC3339),
		Provider:      ProviderVMware,
		BackupType:    BackupTypeFull,
		Host:          Host{Hostname: "srv-dc01", OSFamily: "windows", OSVersion: "Windows Server 2022", Arch: "amd64"},
		RestoreHints:  RestoreHints{SystemDisk: 0, ExpectedFirmware: "efi"},
		VMware: &VMwareVMInfo{
			InstanceUUID:    "500a",
			BiosUUID:        "4239",
			Name:            "srv-dc01",
			GuestFamily:     "windowsGuest",
			Firmware:        "efi",
			SecureBoot:      true,
			HardwareVersion: "vmx-19",
			Source:          VMwareSource{Type: "vcenter", Host: "https://vcenter.example.local/sdk", Datacenter: "DC01", Cluster: "CL01"},
			Hardware:        VMwareHardware{NumCPU: 4, MemoryMB: 8192},
			Disks: []VMwareDisk{
				{DeviceKey: 2000, ControllerKey: 1000, CapacityBytes: 64 << 30, Supported: true, Thin: true, DiskMode: "persistent"},
			},
		},
		Disks: []Disk{{Index: 0, Table: "none", SectorSize: 512, TotalBytes: 64 << 30}},
		Streams: []Stream{{
			Disk: 0, Segment: 0, Name: "disk0-seg0000",
			Offset: 0, Bytes: 64 << 30,
			SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			State:  SegmentCompleted,
		}},
	}
	return m
}

func TestV2ValidateOK(t *testing.T) {
	m := validV2Manifest()
	if err := m.Validate(); err != nil {
		t.Fatalf("manifiesto v2 válido rechazado: %v", err)
	}
}

func TestV2RejectsWrongProviderAndKind(t *testing.T) {
	m := validV2Manifest()
	m.Provider = ""
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "provider") {
		t.Fatalf("provider vacío debía fallar: %v", err)
	}
	m = validV2Manifest()
	m.Kind = "image"
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "kind") {
		t.Fatalf("kind image debía fallar en v2: %v", err)
	}
	m = validV2Manifest()
	m.VM = &VM{VMID: 105, Config: map[string]string{"cores": "4"}}
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "vm/lxc") {
		t.Fatalf("bloque vm de Proxmox en v2 debía fallar: %v", err)
	}
}

func TestV2IncrementalRequiresChainAndChangeIDs(t *testing.T) {
	m := validV2Manifest()
	m.BackupType = BackupTypeIncremental
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "chain") {
		t.Fatalf("incremental sin chain debía fallar: %v", err)
	}
	m.Chain = &BackupChain{Sequence: 1, BaseManifestID: "base"}
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "base_manifest_key") {
		t.Fatalf("chain incompleta debía fallar: %v", err)
	}
	m.Chain = &BackupChain{
		Sequence:       1,
		BaseManifestID: "vmw-inst1-vm-101-1", BaseManifestKey: "backup/srv-dc01/2026-12-14/vm/manifest-a.json",
		ParentManifestID: "vmw-inst1-vm-101-1", ParentManifestKey: "backup/srv-dc01/2026-12-14/vm/manifest-a.json",
	}
	m.VMware.ChangeIDs = []VMwareChangeID{{DiskIndex: 0, DeviceKey: 2000, ChangeID: "abc"}}
	if err := m.Validate(); err != nil {
		t.Fatalf("incremental válido rechazado: %v", err)
	}
	// Sin change_id para el disco → error.
	m.VMware.ChangeIDs = nil
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "change_id") {
		t.Fatalf("incremental sin change_id debía fallar: %v", err)
	}
	// Rango fuera del disco.
	m.VMware.ChangeIDs = []VMwareChangeID{{DiskIndex: 0, DeviceKey: 2000, ChangeID: "abc"}}
	m.ChangedRanges = []ChangedRange{{DiskIndex: 0, Offset: (64 << 30) - 100, Length: 1000, Blob: "segments/x"}}
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "fuera del disco") {
		t.Fatalf("rango fuera del disco debía fallar: %v", err)
	}
}

func TestV1ManifestStillValid(t *testing.T) {
	// Manifiesto v1 clásico de Proxmox: debe seguir validando.
	m := &Manifest{
		SchemaVersion: 1,
		ManifestID:    "vm-105-1765706400000",
		RunID:         "run-1",
		AgentID:       "agent-1",
		Kind:          "vm",
		ImageMode:     ModeRawDisk,
		Consistency:   "cold_stopped",
		CapturedAt:    time.Now().UTC().Format(time.RFC3339),
		Host:          Host{Hostname: "vm105", OSFamily: "linux", OSVersion: "l26", Arch: "amd64"},
		VM:            &VM{VMID: 105, Name: "vm105", Node: "pve", Config: map[string]string{"cores": "2"}},
		Disks:         []Disk{{Index: 0, Table: "none", SectorSize: 512, TotalBytes: 8 << 30}},
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifiesto v1 válido rechazado: %v", err)
	}
	// Y sigue rechazando versiones desconocidas.
	m.SchemaVersion = 99
	if err := m.Validate(); err == nil || !strings.Contains(err.Error(), "schema_version") {
		t.Fatalf("versión desconocida debía fallar: %v", err)
	}
}

func TestV2RoundTripAndSeal(t *testing.T) {
	m := validV2Manifest()
	raw, err := m.Seal()
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	parsed, err := UnManifest(raw)
	if err != nil {
		t.Fatalf("UnManifest v2: %v", err)
	}
	if err := parsed.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure v2: %v", err)
	}
	if parsed.VMware == nil || parsed.VMware.Name != "srv-dc01" || parsed.Provider != ProviderVMware {
		t.Fatalf("bloque vmware perdido en round-trip: %+v", parsed)
	}
	// Alterar el sello → VerifyStructure falla.
	parsed.Tooling.ManifestSHA256 = strings.Repeat("0", 64)
	if err := parsed.VerifyStructure(); err == nil {
		t.Fatal("sello alterado debía fallar")
	}
}

func TestV2SchemaCoverage(t *testing.T) {
	// El JSON del manifiesto v2 debe cubrir los campos "required" del
	// esquema y no incluir propiedades fuera de él (comprobación ligera
	// sin dependencia externa de validador JSON-Schema).
	raw, err := validV2Manifest().Seal()
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("json del manifiesto inválido: %v", err)
	}

	schemaRaw, err := os.ReadFile("../../docs/esquemas/manifest-v2.schema.json")
	if err != nil {
		t.Fatalf("leer esquema v2: %v", err)
	}
	var schema struct {
		Required   []string                   `json:"required"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(schemaRaw, &schema); err != nil {
		t.Fatalf("esquema v2 inválido: %v", err)
	}
	for _, req := range schema.Required {
		if _, ok := doc[req]; !ok {
			t.Errorf("campo required del esquema ausente en el manifiesto: %q", req)
		}
	}
	for k := range doc {
		if _, ok := schema.Properties[k]; !ok {
			t.Errorf("campo del manifiesto fuera del esquema v2: %q", k)
		}
	}
	// Constantes del esquema.
	if got := strings.TrimSpace(string(doc["schema_version"])); got != "2" {
		t.Errorf("schema_version %q ≠ const 2", got)
	}
	if got := strings.TrimSpace(string(doc["provider"])); got != `"vmware"` {
		t.Errorf("provider %q ≠ const \"vmware\"", got)
	}
	if got := strings.TrimSpace(string(doc["kind"])); got != `"vm"` {
		t.Errorf("kind %q ≠ const \"vm\"", got)
	}
	if got := strings.TrimSpace(string(doc["image_mode"])); got != `"raw_disk"` {
		t.Errorf("image_mode %q ≠ const \"raw_disk\"", got)
	}
}
