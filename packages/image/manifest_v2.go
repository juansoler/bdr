// Manifiesto v2: metadatos VMware (ESXi/vCenter) para capturas kind "vm".
//
// La v1 es INMUTABLE: estos tipos amplían el manifiesto con campos
// opcionales (provider, backup_type, chain, changed_ranges, vmware) que los
// lectores v1 antiguos ignoran al deserializar… salvo por schema_version,
// que RECHAZAN (2 ≠ 1): un agente antiguo nunca restaurará un manifiesto
// v2 — el enrutamiento por proveedor es responsabilidad del plano de
// control y de los lectores v2 (este paquete).
//
// Reglas de la cadena incremental (CBT):
//   - Un manifiesto "full" cubre cada disco completo y guarda el ChangeId
//     de su snapshot base para los incrementales siguientes.
//   - Un manifiesto "incremental" declara changed_ranges (solo rangos
//     modificados con sus blobs nuevos) y referencia la cadena (base y
//     padre). La restauración de cualquier punto reconstruye el disco
//     combinando datos heredados y rangos nuevos.
//   - El esquema JSON de referencia es docs/esquemas/manifest-v2.schema.json.
package image

import "fmt"

// SchemaVersionV2 es la versión del esquema para manifiestos VMware.
const SchemaVersionV2 = 2

// Proveedores y tipos de backup.
const (
	ProviderVMware = "vmware"

	BackupTypeFull        = "full"
	BackupTypeIncremental = "incremental"
)

// VMwareSource identifica de dónde se capturó la VM (sin credenciales).
type VMwareSource struct {
	// Type: esxi | vcenter.
	Type string `json:"type"`
	// Host: endpoint SDK (https://host/sdk), sin userinfo.
	Host string `json:"host,omitempty"`
	// InstanceID: instancia BDR asociada (referencia del panel).
	InstanceID string `json:"instance_id,omitempty"`
	Datacenter string `json:"datacenter,omitempty"`
	Cluster    string `json:"cluster,omitempty"`
	ESXiHost   string `json:"esxi_host,omitempty"`
}

// VMwareHardware resume la configuración de hardware capturada.
type VMwareHardware struct {
	NumCPU          int    `json:"num_cpu"`
	MemoryMB        int64  `json:"memory_mb"`
	HardwareVersion string `json:"hardware_version,omitempty"` // vmx-19…
}

// VMwareController preserva una controladora virtual para reconstruir el
// orden de discos en el restore.
type VMwareController struct {
	DeviceKey int32  `json:"device_key"`
	Type      string `json:"type"`              // scsi | sata | nvme | ide
	Variant   string `json:"variant,omitempty"` // paravirtual | lsilogic | …
	BusNumber int32  `json:"bus_number,omitempty"`
	SharedBus string `json:"shared_bus,omitempty"`
}

// VMwareDisk preserva un disco virtual con su backing (tamaño virtual,
// aprovisionamiento, modo y datastore original).
type VMwareDisk struct {
	DeviceKey            int32  `json:"device_key"`
	ControllerKey        int32  `json:"controller_key"`
	UnitNumber           int32  `json:"unit_number,omitempty"`
	CapacityBytes        int64  `json:"capacity_bytes"`
	Label                string `json:"label,omitempty"`
	FileName             string `json:"file_name,omitempty"`
	DatastoreName        string `json:"datastore_name,omitempty"`
	UUID                 string `json:"uuid,omitempty"`
	Thin                 bool   `json:"thin,omitempty"`
	EagerlyScrub         bool   `json:"eagerly_scrub,omitempty"`
	DiskMode             string `json:"disk_mode,omitempty"`
	ControllerType       string `json:"controller_type,omitempty"`
	ControllerBus        int32  `json:"controller_bus,omitempty"`
	IsRDM                bool   `json:"is_rdm,omitempty"`
	RDMCompatibilityMode string `json:"rdm_compatibility_mode,omitempty"`
	Independent          bool   `json:"independent,omitempty"`
	Supported            bool   `json:"supported"`
	ExcludeReason        string `json:"exclude_reason,omitempty"`
}

// VMwareNIC preserva un adaptador de red original (para el remapeo del
// restore:MACs y red destino).
type VMwareNIC struct {
	DeviceKey      int32  `json:"device_key"`
	Label          string `json:"label,omitempty"`
	NetworkName    string `json:"network_name,omitempty"`
	NetworkType    string `json:"network_type,omitempty"` // standard | distributed | opaque
	MACAddress     string `json:"mac_address,omitempty"`
	Connected      bool   `json:"connected,omitempty"`
	StartConnected bool   `json:"start_connected,omitempty"`
}

// VMwareChangeID guarda el ChangeId de CBT por disco tras un backup: punto
// de referencia del siguiente incremental. BaseSnapshot es el MoRef del
// snapshot del que parte el tracking.
type VMwareChangeID struct {
	DiskIndex    int    `json:"disk_index"`
	DeviceKey    int32  `json:"device_key"`
	ChangeID     string `json:"change_id"`
	BaseSnapshot string `json:"base_snapshot,omitempty"`
}

// BackupChain referencia la cadena incremental a la que pertenece un punto.
type BackupChain struct {
	// BaseManifestID/Key: backup completo de referencia (el primero de la
	// cadena). En un full, vacío (él mismo es la base).
	BaseManifestID  string `json:"base_manifest_id,omitempty"`
	BaseManifestKey string `json:"base_manifest_key,omitempty"`
	// ParentManifestID/Key: punto anterior inmediato (full o incremental).
	ParentManifestID  string `json:"parent_manifest_id,omitempty"`
	ParentManifestKey string `json:"parent_manifest_key,omitempty"`
	// Sequence: 0 en el full base; 1, 2… en los incrementales.
	Sequence int `json:"sequence,omitempty"`
}

// ChangedRange declara un rango modificado de un backup incremental con su
// blob en el destino. Los rangos se alinean a frontera de segmento del
// motor BDR para evitar explosión de objetos pequeños.
type ChangedRange struct {
	DiskIndex int    `json:"disk_index"`
	Offset    int64  `json:"offset"`
	Length    int64  `json:"length"`
	Blob      string `json:"blob,omitempty"` // vacío = rango a cero (stream Zero)
}

// VMwareVMInfo es el bloque vmware del manifiesto v2 (Kind "vm").
// Nunca contiene credenciales.
type VMwareVMInfo struct {
	InstanceUUID string `json:"instance_uuid,omitempty"`
	BiosUUID     string `json:"bios_uuid,omitempty"`
	Name         string `json:"name"`

	GuestFamily   string `json:"guest_family,omitempty"`
	GuestFullName string `json:"guest_full_name,omitempty"`

	Firmware        string `json:"firmware,omitempty"` // bios | efi
	SecureBoot      bool   `json:"secure_boot,omitempty"`
	HardwareVersion string `json:"hardware_version,omitempty"`
	Template        bool   `json:"template,omitempty"`
	// TPM: la VM tiene dispositivo vTPM. Conservar el indicador NO recupera
	// el estado criptográfico (claves KMS/NVRAM): la recuperación requiere
	// el KMS original o re-provisionado; BitLocker puede pedir su clave de
	// recuperación. Documentado en docs/vmware.md.
	TPM bool `json:"tpm,omitempty"`
	// Encrypted: VM cifrada — backup/restore con restricciones.
	Encrypted bool `json:"encrypted,omitempty"`

	Source      VMwareSource       `json:"source"`
	Hardware    VMwareHardware     `json:"hardware"`
	Controllers []VMwareController `json:"controllers,omitempty"`
	Networks    []VMwareNIC        `json:"networks,omitempty"`
	Disks       []VMwareDisk       `json:"disks"`
	// ChangeIDs: ChangeId por disco tras la captura (base de los
	// incrementales siguientes). Vacío si CBT no está habilitado.
	ChangeIDs []VMwareChangeID `json:"change_ids,omitempty"`
}

// validateV2 comprueba los invariantes específicos de la versión 2.
func (m *Manifest) validateV2() error {
	if m.Provider != ProviderVMware {
		return fmt.Errorf("provider debe ser %q en el manifiesto v2, got %q", ProviderVMware, m.Provider)
	}
	if m.Kind != "vm" {
		return fmt.Errorf("kind debe ser \"vm\" en el manifiesto v2, got %q", m.Kind)
	}
	if m.VM != nil || m.LXC != nil {
		return fmt.Errorf("el manifiesto v2 no admite los bloques vm/lxc de Proxmox")
	}
	if m.VMware == nil {
		return fmt.Errorf("vmware es obligatorio en el manifiesto v2")
	}
	if m.VMware.Name == "" {
		return fmt.Errorf("vmware.name es obligatorio")
	}
	if m.VMware.InstanceUUID == "" && m.VMware.BiosUUID == "" {
		return fmt.Errorf("vmware.instance_uuid o vmware.bios_uuid son obligatorios")
	}
	switch m.VMware.Firmware {
	case "", "bios", "efi":
	default:
		return fmt.Errorf("vmware.firmware inválido: %q", m.VMware.Firmware)
	}
	if len(m.VMware.Disks) == 0 {
		return fmt.Errorf("vmware.disks es obligatorio")
	}
	// Disco índice ↔ vmware.disks: los discos de imagen corresponden 1:1 con
	// los discos RESPALDABLES de vmware.disks en orden (los no respaldables
	// se preservan en vmware.disks con su motivo, fuera de la captura).
	supported := 0
	for _, d := range m.VMware.Disks {
		if d.Supported {
			supported++
		}
	}
	if len(m.Disks) != supported {
		return fmt.Errorf("disks (%d) y vmware.disks respaldables (%d) deben corresponderse 1:1", len(m.Disks), supported)
	}
	for _, d := range m.VMware.Disks {
		if !d.Supported && d.ExcludeReason == "" {
			return fmt.Errorf("vmware.disks: disco %d sin soporte sin motivo (exclude_reason)", d.DeviceKey)
		}
	}
	backupType := m.BackupType
	if backupType == "" {
		backupType = BackupTypeFull
	}
	switch backupType {
	case BackupTypeFull:
		// Un full no puede declarar cadena incremental.
		if m.Chain != nil && m.Chain.Sequence > 0 {
			return fmt.Errorf("un backup full no debe declarar sequence > 0")
		}
	case BackupTypeIncremental:
		if m.Chain == nil {
			return fmt.Errorf("backup_type incremental requiere chain")
		}
		if m.Chain.BaseManifestID == "" || m.Chain.BaseManifestKey == "" {
			return fmt.Errorf("chain.base_manifest_id/base_manifest_key son obligatorios")
		}
		if m.Chain.ParentManifestID == "" || m.Chain.ParentManifestKey == "" {
			return fmt.Errorf("chain.parent_manifest_id/parent_manifest_key son obligatorios")
		}
		if m.Chain.Sequence <= 0 {
			return fmt.Errorf("chain.sequence debe ser > 0 en un incremental")
		}
		// Cada disco respaldable necesita su ChangeId de referencia.
		for i, d := range m.VMware.Disks {
			if !d.Supported {
				continue
			}
			found := false
			for _, c := range m.VMware.ChangeIDs {
				if c.DiskIndex == i {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("backup_type incremental: el disco %d no tiene change_id", i)
			}
		}
		// Los rangos modificados deben caer dentro de sus discos.
		for _, r := range m.ChangedRanges {
			if r.DiskIndex < 0 || r.DiskIndex >= len(m.Disks) {
				return fmt.Errorf("changed_ranges: disk_index %d fuera de rango", r.DiskIndex)
			}
			total := m.Disks[r.DiskIndex].TotalBytes
			if r.Offset < 0 || r.Length < 0 || r.Offset+r.Length > total {
				return fmt.Errorf("changed_ranges: rango [%d,%d) fuera del disco %d (%d bytes)",
					r.Offset, r.Offset+r.Length, r.DiskIndex, total)
			}
			if r.Blob == "" {
				// Solo los rangos a cero pueden ir sin blob, y deben estar
				// representados también como stream Zero (verificado en
				// VerifyStructure por cobertura completa).
				zeroStream := false
				for _, s := range m.Streams {
					if s.Disk == r.DiskIndex && s.Offset == r.Offset && s.Zero {
						zeroStream = true
						break
					}
				}
				if !zeroStream {
					return fmt.Errorf("changed_ranges: rango sin blob en el disco %d offset %d debe tener un stream Zero correspondiente", r.DiskIndex, r.Offset)
				}
			}
		}
	default:
		return fmt.Errorf("backup_type inválido: %q", m.BackupType)
	}
	return nil
}
