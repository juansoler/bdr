// Package image define el manifiesto v1 y los tipos de captura de imagen
// completa de máquina. El manifiesto es inmutable: una vez escrito, un
// restaurador debe rechazar versiones desconocidas.
//
// El esquema JSON de referencia es docs/esquemas/manifest-v1.schema.json.
// Los tipos siguen exactamente el esquema para que la serialización JSON
// sea compatible con el restaurador y con cualquier herramienta externa.
// La v2 (docs/esquemas/manifest-v2.schema.json, manifest_v2.go) amplía el
// manifiesto con el proveedor VMware sin alterar la v1.
package image

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// SchemaVersion es la versión del esquema del manifiesto.
const SchemaVersion = 1

// ImageMode es el mecanismo de captura usado.
type ImageMode string

const (
	ModeVSSVolumes   ImageMode = "vss_volumes"   // Windows con VSS
	ModeRawDisk      ImageMode = "raw_disk"      // disco completo sin snapshots (apagado)
	ModeLVMVolumes   ImageMode = "lvm_volumes"   // Linux con LVM
	ModeBtrfsVolumes ImageMode = "btrfs_volumes" // Linux con Btrfs/ZFS
)

// VolumeRole clasifica las particiones según su función en el arranque.
type VolumeRole string

const (
	RoleESP      VolumeRole = "esp"      // EFI System Partition
	RoleMSR      VolumeRole = "msr"      // Microsoft Reserved
	RoleOS       VolumeRole = "os"       // Sistema operativo
	RoleData     VolumeRole = "data"     // Datos
	RoleRecovery VolumeRole = "recovery" // WinRE / recovery
	RoleSwap     VolumeRole = "swap"
	RoleBoot     VolumeRole = "boot"
	RoleOther    VolumeRole = "other"
)

// SegmentState es el estado de un segmento en el journal.
type SegmentState string

const (
	SegmentPending   SegmentState = "pending"
	SegmentUploading SegmentState = "uploading"
	SegmentCompleted SegmentState = "completed"
	SegmentFailed    SegmentState = "failed"
)

// Host identifica la máquina de origen.
type Host struct {
	Hostname  string `json:"hostname"`
	OSFamily  string `json:"os_family"` // windows | linux
	OSVersion string `json:"os_version"`
	Arch      string `json:"arch"`
}

// Partition describe una partición del disco.
type Partition struct {
	Index         int        `json:"index"`
	Offset        int64      `json:"offset"`
	Size          int64      `json:"size"`
	Role          VolumeRole `json:"role"`
	FSLabel       string     `json:"fs_label,omitempty"`
	FSUUID        string     `json:"fs_uuid,omitempty"`
	Filesystem    string     `json:"filesystem,omitempty"`
	MountPoint    string     `json:"mount_point,omitempty"`
	Unallocated   bool       `json:"unallocated,omitempty"`    // espacio libre entre particiones
	ExcludedPaths []string   `json:"excluded_paths,omitempty"` // rutas relativas a la partición ("/DATA") cuyos datos fueron excluidos
}

// Disk describe un disco completo con su tabla de particiones.
type Disk struct {
	Index      int         `json:"index"`
	Table      string      `json:"table"` // gpt | mbr | none
	SectorSize int         `json:"sector_size"`
	TotalBytes int64       `json:"total_bytes"`
	Partitions []Partition `json:"partitions"`
	DevicePath string      `json:"device_path,omitempty"`
	// SHA256 es la huella criptográfica lineal de los TotalBytes completos
	// del disco (incluyendo segmentos Zero), equivalente a sha256sum del
	// dispositivo de bloque completo.
	SHA256 string `json:"sha256,omitempty"`
}

// Stream es un segmento de captura (bloque de datos del disco).
type Stream struct {
	Disk            int          `json:"disk"`
	Segment         int          `json:"segment"`
	Name            string       `json:"name"` // p. ej. disk0-seg0012
	Offset          int64        `json:"offset"`
	Bytes           int64        `json:"bytes"`
	SHA256          string       `json:"sha256"`
	KopiaSnapshotID string       `json:"kopia_snapshot_id,omitempty"`
	State           SegmentState `json:"state"`
	// Blob es la clave del objeto en el bucket del destino (upload directo
	// por segmento); vacío en capturas antiguas (staging+kopia).
	Blob string `json:"blob,omitempty"`
	// Zero marca segmentos enteramente a cero: no se suben y la
	// restauración escribe ceros en su offset.
	Zero bool `json:"zero,omitempty"`
}

// Repository identifica el repositorio Kopia de destino.
type Repository struct {
	ID            string `json:"id"`
	ServerURL     string `json:"server_url,omitempty"`
	KopiaUsername string `json:"kopia_username,omitempty"`
}

// Security captura el estado de seguridad del sistema.
type Security struct {
	BootMode   string `json:"boot_mode"` // uefi | bios
	SecureBoot bool   `json:"secure_boot"`
	TPM        bool   `json:"tpm"`
	BitLocker  bool   `json:"bitlocker"`
}

// RestoreHints guía al restaurador.
type RestoreHints struct {
	SystemDisk          int    `json:"system_disk"`
	BootPartitionIndex  int    `json:"boot_partition_index"`
	ExpectedFirmware    string `json:"expected_firmware"` // uefi | bios
	NeedsVirtio         bool   `json:"needs_virtio"`
	BitLockerSuspension bool   `json:"bitlocker_suspension,omitempty"`
}

// Tooling registra las versiones del tooling de captura.
type Tooling struct {
	AgentVersion   string `json:"agent_version"`
	KopiaVersion   string `json:"kopia_version,omitempty"`
	ManifestSHA256 string `json:"manifest_sha256,omitempty"`
}

// VM captura la configuración de una VM de Proxmox respaldada (qm config),
// para restaurarla en una instancia nueva con las mismas características.
type VM struct {
	VMID   int               `json:"vmid"`
	Name   string            `json:"name,omitempty"`
	Node   string            `json:"node,omitempty"`
	Config map[string]string `json:"config"` // líneas crudas de qm config
}

// LXC captura la configuración de un contenedor Proxmox respaldado
// (pct config), para restaurarlo con pct restore con las mismas
// características (hostname, memoria, red, rootfs y mount points).
type LXC struct {
	VMID          int               `json:"vmid"`
	Name          string            `json:"name,omitempty"` // hostname
	Node          string            `json:"node,omitempty"`
	Unprivileged  bool              `json:"unprivileged,omitempty"`
	Config        map[string]string `json:"config"` // líneas crudas de pct config
	ArchiveSHA256 string            `json:"archive_sha256,omitempty"`
}

// PVEHostMeta captura la metadata del nodo Proxmox VE respaldado
// (Kind "pve_host"): versión, clúster, bridges y SHA-256 del archivo tar.zst.
type PVEHostMeta struct {
	Node          string   `json:"node"`
	PVEVersion    string   `json:"pve_version,omitempty"`
	ClusterName   string   `json:"cluster_name,omitempty"`
	ArchiveSHA256 string   `json:"archive_sha256,omitempty"`
	Bridges       []string `json:"bridges,omitempty"`
	FilesCount    int      `json:"files_count,omitempty"`
	Engine        string   `json:"engine,omitempty"`
	ProxmoxType   string   `json:"proxmox_type,omitempty"`
	Encrypted     bool     `json:"encrypted,omitempty"`
}

// Manifest es el documento completo de imagen.
type Manifest struct {
	SchemaVersion int       `json:"schema_version"`
	ManifestID    string    `json:"manifest_id"`
	RunID         string    `json:"run_id"`
	AgentID       string    `json:"agent_id"`
	Host          Host      `json:"host"`
	Kind          string    `json:"kind"` // "image" | "vm" | "lxc"
	ImageMode     ImageMode `json:"image_mode"`
	// Consistency es un conjunto cerrado: crash_consistent | app_consistent |
	// filesystem_consistent | cold_stopped | cold_shutdown | quiesced |
	// live_unquiesced. Los tres primeros son históricos; los cuatro últimos
	// los estampa BackupVM (Proxmox) desde 0.20.5.
	Consistency              string       `json:"consistency"`
	CapturedAt               string       `json:"captured_at"`
	Repository               Repository   `json:"repository"`
	Security                 Security     `json:"security"`
	Disks                    []Disk       `json:"disks"`
	Streams                  []Stream     `json:"streams"`
	Excludes                 []string     `json:"excludes,omitempty"`
	UnallocatedBytesCaptured bool         `json:"unallocated_bytes_captured"`
	RestoreHints             RestoreHints `json:"restore_hints"`
	Tooling                  Tooling      `json:"tooling"`
	// VM se rellena cuando la captura es de una VM de Proxmox (Kind "vm").
	VM *VM `json:"vm,omitempty"`
	// LXC se rellena cuando la captura es de un contenedor (Kind "lxc"):
	// un único stream con el archivo vzdump (tar.zst) por segmentos.
	LXC *LXC `json:"lxc,omitempty"`
	// PVEHost se rellena cuando la captura es de configuración de nodo PVE (Kind "pve_host").
	PVEHost *PVEHostMeta `json:"pve_host,omitempty"`

	// --- v2 (schema_version 2, proveedor VMware): campos opcionales que
	// los lectores v1 antiguos rechazan por schema_version y que los JSON
	// decodificadores de esta versión ignoran si están ausentes. ---
	// Provider identifica el proveedor de virtualización (v2: "vmware").
	Provider string `json:"provider,omitempty"`
	// BackupType: full | incremental (v2).
	BackupType string `json:"backup_type,omitempty"`
	// Chain referencia la cadena incremental (solo incremental).
	Chain *BackupChain `json:"chain,omitempty"`
	// ChangedRanges: rangos modificados con sus blobs (solo incremental).
	ChangedRanges []ChangedRange `json:"changed_ranges,omitempty"`
	// VMware contiene los metadatos de la VM capturada (solo v2).
	VMware *VMwareVMInfo `json:"vmware,omitempty"`
}

// Validate comprueba los invariantes básicos del manifiesto.
func (m *Manifest) Validate() error { return m.validate(true) }

// ValidateForRestore comprueba los mismos invariantes que Validate pero
// tolera agent_id vacío: los agentes <= 0.18.1 sellaban los manifiestos sin
// ese campo (y sin host), y un manifiesto ya almacenado debe poder
// restaurarse. Nunca debe usarse en la ruta de captura.
func (m *Manifest) ValidateForRestore() error { return m.validate(false) }

func (m *Manifest) validate(requireAgentID bool) error {
	switch m.SchemaVersion {
	case SchemaVersion:
		return m.validateV1(requireAgentID)
	case SchemaVersionV2:
		// v2 comparte los invariantes comunes y añade los suyos.
		if err := m.validateCommon(requireAgentID); err != nil {
			return err
		}
		return m.validateV2()
	default:
		return fmt.Errorf("schema_version %d ≠ %d (o %d)", m.SchemaVersion, SchemaVersion, SchemaVersionV2)
	}
}

// validateV1 son los invariantes históricos del manifiesto v1 (sin cambios).
func (m *Manifest) validateV1(requireAgentID bool) error {
	if err := m.validateCommon(requireAgentID); err != nil {
		return err
	}
	switch m.Kind {
	case "image", "vm", "lxc", "pve_host":
	default:
		return fmt.Errorf("kind debe ser \"image\", \"vm\", \"lxc\" o \"pve_host\", got %q", m.Kind)
	}
	return nil
}

// validateCommon son los invariantes compartidos por v1 y v2 (el bloque de
// validación original de la v1, sin el switch de kind).
func (m *Manifest) validateCommon(requireAgentID bool) error {
	var missing []string
	if m.ManifestID == "" {
		missing = append(missing, "manifest_id")
	}
	if m.RunID == "" {
		missing = append(missing, "run_id")
	}
	if requireAgentID && m.AgentID == "" {
		missing = append(missing, "agent_id")
	}
	if len(missing) == 1 {
		return fmt.Errorf("%s es obligatorio", missing[0])
	}
	if len(missing) > 1 {
		return fmt.Errorf("%s son obligatorios", strings.Join(missing, ", "))
	}
	if len(m.Disks) == 0 {
		return fmt.Errorf("el manifiesto debe incluir al menos un disco")
	}
	if m.CapturedAt == "" {
		return fmt.Errorf("captured_at es obligatorio")
	}
	if _, err := time.Parse(time.RFC3339, m.CapturedAt); err != nil {
		return fmt.Errorf("captured_at no es RFC3339: %w", err)
	}
	switch m.Consistency {
	case "crash_consistent", "app_consistent", "filesystem_consistent",
		"cold_stopped", "cold_shutdown", "quiesced", "live_unquiesced":
	default:
		return fmt.Errorf("consistency inválido: %q", m.Consistency)
	}
	return nil
}

// Marshal serializa el manifiesto con indentación legible.
func (m *Manifest) Marshal() ([]byte, error) {
	return json.MarshalIndent(m, "", "  ")
}

// UnManifest parsea un manifiesto JSON y valida.
func UnManifest(data []byte) (*Manifest, error) { return unManifest(data, true) }

// UnManifestForRestore parsea un manifiesto JSON almacenado para restaurarlo
// (ver ValidateForRestore): admite los manifiestos sellados sin agent_id por
// agentes <= 0.18.1.
func UnManifestForRestore(data []byte) (*Manifest, error) { return unManifest(data, false) }

func unManifest(data []byte, strict bool) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	var err error
	if strict {
		err = m.Validate()
	} else {
		err = m.ValidateForRestore()
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// Seal calcula el SHA-256 canónico del manifiesto (con Tooling.ManifestSHA256
// vacío), lo asigna a m.Tooling.ManifestSHA256 y devuelve el JSON indentado final.
func (m *Manifest) Seal() ([]byte, error) {
	m.Tooling.ManifestSHA256 = ""
	canonical, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(canonical)
	m.Tooling.ManifestSHA256 = hex.EncodeToString(sum[:])
	return json.MarshalIndent(m, "", "  ")
}

// VerifyStructure comprueba el sello del manifiesto (si está presente) y
// verifica que los streams cubren cada disco sin huecos ni solapamientos,
// y que todo stream no nulo tiene blob y SHA-256 hexadecimal válido.
func (m *Manifest) VerifyStructure() error {
	if m == nil {
		return fmt.Errorf("manifiesto nil")
	}
	if len(m.Streams) == 0 {
		return fmt.Errorf("el manifiesto no tiene segmentos")
	}
	if want := strings.TrimSpace(m.Tooling.ManifestSHA256); want != "" {
		cp := *m
		cp.Tooling.ManifestSHA256 = ""
		canonical, err := json.Marshal(&cp)
		if err != nil {
			return fmt.Errorf("serializar manifiesto para verificar sello: %w", err)
		}
		sum := sha256.Sum256(canonical)
		got := hex.EncodeToString(sum[:])
		if !strings.EqualFold(got, want) {
			return fmt.Errorf("el manifiesto ha sido alterado (manifest_sha256 %s ≠ %s)", got, want)
		}
	}
	byDisk := map[int][]Stream{}
	for _, s := range m.Streams {
		if s.Bytes <= 0 || s.Offset < 0 {
			return fmt.Errorf("stream %s con rango inválido (offset=%d bytes=%d)", s.Name, s.Offset, s.Bytes)
		}
		if !s.Zero {
			if !isHexSHA256(s.SHA256) {
				return fmt.Errorf("stream %s sin SHA-256 válido", s.Name)
			}
		}
		byDisk[s.Disk] = append(byDisk[s.Disk], s)
	}
	for _, d := range m.Disks {
		streams := byDisk[d.Index]
		sort.Slice(streams, func(i, j int) bool {
			return streams[i].Offset < streams[j].Offset
		})
		var cursor int64
		for _, s := range streams {
			if s.Offset != cursor {
				return fmt.Errorf("disco %d: hueco o solapamiento en offset %d (esperaba %d)", d.Index, s.Offset, cursor)
			}
			cursor += s.Bytes
		}
		if d.TotalBytes > 0 && m.Kind != "lxc" && m.Kind != "pve_host" && cursor != d.TotalBytes {
			return fmt.Errorf("disco %d: cobertura de streams %d ≠ total_bytes %d", d.Index, cursor, d.TotalBytes)
		}
	}
	return nil
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
