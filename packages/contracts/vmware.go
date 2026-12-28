// Contratos del proveedor VMware (ESXi standalone y vCenter) vía govmomi.
//
// Reglas de seguridad:
//   - Las contraseñas NO viajan en los payloads de job (Job.Payload se
//     persiste en el estado del plano de control). El agente las obtiene en
//     tiempo de ejecución por GET /api/v1/agent/jobs/{job_id}/vmware-credentials
//     vinculado al job activo del agente autenticado (ver VMwareCredentials).
//   - No se almacenan credenciales en manifiestos ni en logs.
package contracts

import "time"

// Tipos de job del proveedor VMware. Tipos NUEVOS (no campos opcionales en
// BACKUP_VM/RESTORE_VM): un agente antiguo sin el proveedor responde
// E_JOB_TYPE de forma limpia, igual que con SQL/PG.
const (
	// JobTypeVMwareTest valida conexión, TLS y tipo de instancia (esxi|vcenter).
	JobTypeVMwareTest = "VMWARE_TEST"
	// JobTypeVMwareInventory refresca el inventario de la instancia.
	JobTypeVMwareInventory = "VMWARE_INVENTORY"
	// JobTypeVMwareBackup captura una VM (full o incremental CBT).
	JobTypeVMwareBackup = "BACKUP_VMWARE"
	// JobTypeVMwareRestore restaura un punto (new o in_place).
	JobTypeVMwareRestore = "RESTORE_VMWARE"
	// JobTypeMigratePVEToVMware migra una VM de Proxmox directamente a
	// ESXi/vCenter en streaming sin pasar por el storage de backup.
	JobTypeMigratePVEToVMware = "MIGRATE_PVE_VMWARE"
	// JobTypeMigrateVMwareToPVESend lee una VM de VMware por NFC y la envía
	// al relay de bdr-control hacia un job MIGRATE_PVE_RECV en Proxmox.
	JobTypeMigrateVMwareToPVESend = "MIGRATE_VMWARE_PVE_SEND"
)

// Tipos de instancia VMware.
const (
	VMwareTypeESXi    = "esxi"
	VMwareTypeVCenter = "vcenter"
)

// Roles de instancia en un job VMware: la solicitud de credenciales está
// vinculada al job y a un rol concreto (origen o destino), nunca a un
// instance_id arbitrario.
const (
	VMwareRoleSource = "source"
	VMwareRoleTarget = "target"
)

// Capacidades anunciadas por el agente en el heartbeat
// (negociación servidor↔agente: el servidor no asigna trabajos a agentes
// sin la capacidad correspondiente).
const (
	CapabilityVMware = "vmware:v1" // proveedor VMware (test/inventario/backup/restore)
	// CapabilityVMwareCBT se anuncia cuando el agente soporta incremental
	// CBT (se activa al cerrar la fase 8).
	CapabilityVMwareCBT = "vmware:cbt"
	// CapabilityMigratePVEVMware indica que el agente soporta migrar VMs
	// Proxmox directamente hacia VMware (ESXi/vCenter).
	CapabilityMigratePVEVMware = "migrate:pve-vmware:v1"
	// CapabilityMigrateVMwarePVE indica que el agente soporta migrar VMs
	// VMware directamente hacia Proxmox vía relay en streaming.
	CapabilityMigrateVMwarePVE = "migrate:vmware-pve:v1"
)

// VMwareJobs es el conjunto de tipos de job del proveedor VMware.
func VMwareJobs() []string {
	return []string{
		JobTypeVMwareTest, JobTypeVMwareInventory,
		JobTypeVMwareBackup, JobTypeVMwareRestore,
	}
}

// IsVMwareJob indica si el tipo de job pertenece al proveedor VMware.
func IsVMwareJob(jobType string) bool {
	for _, t := range VMwareJobs() {
		if t == jobType {
			return true
		}
	}
	return false
}

// HasCapability indica si la lista de capacidades contiene la pedida.
func HasCapability(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

// VMwareCredentials son las credenciales efímeras que el plano de control
// entrega al agente mientras tiene un job VMware activo que las necesita.
// Se generan a partir de la instancia sellada (secrets.Box) y expiran.
// Nunca se persisten en el estado ni en el manifiesto.
type VMwareCredentials struct {
	InstanceID string `json:"instance_id"`
	Name       string `json:"name,omitempty"`
	// Type es el tipo de instancia: esxi | vcenter.
	Type string `json:"type,omitempty"`
	// URL del endpoint SDK (https://host/sdk).
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password"`
	// VerifyTLS activa la validación del certificado del servidor (true por
	// defecto; la CA privada va en CAPEM).
	VerifyTLS bool   `json:"verify_tls"`
	CAPEM     string `json:"ca_pem,omitempty"`
	// Thumbprint: huella SHA-1 del certificado del servidor para verificación
	// por pinning cuando el certificado es autofirmado sin IP SANs (los ESXi
	// standalone la emiten al FQDN). El plano de control la custodia en la
	// instancia junto al resto de la conexión.
	Thumbprint string `json:"thumbprint,omitempty"`
	// IssuedAt/ExpiresAt acotan la validez de la entrega.
	IssuedAt  time.Time `json:"issued_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// VMwareTestJobPayload es el payload de un job VMWARE_TEST: validación de
// conexión contra la instancia indicada. Sin credenciales: llegan por el
// canal mTLS en tiempo de ejecución.
type VMwareTestJobPayload struct {
	// InstanceID referencia la instancia a validar (rol source implícito).
	InstanceID string `json:"instance_id"`
	Name       string `json:"name,omitempty"`
}

// VMwareTestJobResult es el resultado de un job VMWARE_TEST.
type VMwareTestJobResult struct {
	// Type detectado: esxi | vcenter.
	Type string `json:"type"`
	// Name es el nombre del producto según la API (p. ej. "VMware ESXi").
	Name string `json:"name,omitempty"`
	// Version y APIVersion del producto (sobre.Name / about.apiVersion).
	Version    string `json:"version,omitempty"`
	APIVersion string `json:"api_version,omitempty"`
	// OpaqueInfo de la sesión (identificador opaco del endpoint).
	InstanceUUID string  `json:"instance_uuid,omitempty"`
	DurationSec  float64 `json:"duration_sec"`
}

// VMwareInstanceRequest es el cuerpo de creación de una instancia VMware
// (POST /api/v1/admin/vmware/instances). La contraseña viaja una sola vez y
// se sella con secrets.Box; nunca se devuelve en la respuesta.
type VMwareInstanceRequest struct {
	Name string `json:"name"`
	// Type: esxi | vcenter. Vacío se detecta al probar conexión.
	Type string `json:"type,omitempty"`
	// URL del endpoint SDK: https://host/sdk (https obligatorio salvo
	// loopback para desarrollo y tests con vcsim).
	URL string `json:"url"`
	// Username: usuario@dominio (vCenter: p. ej. bdr-backup@vsphere.local).
	Username string `json:"username"`
	Password string `json:"password"`
	// VerifyTLS valida el certificado del servidor (recomendado: true).
	VerifyTLS bool `json:"verify_tls"`
	// CAPEM: certificado(s) de la CA privada que firma el certificado de
	// ESXi/vCenter (opcional si VerifyTLS es false).
	CAPEM string `json:"ca_pem,omitempty"`
	// AgentID del agente/worker que ejecutará los jobs de esta instancia
	// (agente con conectividad de red hacia ESXi/vCenter). Vacío = sin agente.
	AgentID string `json:"agent_id,omitempty"`
	// MaxConcurrentNFC: semáforo de transferencias NFC simultáneas por host
	// (hostd tiene un límite duro bajo de sesiones NFC). 0 = 2.
	MaxConcurrentNFC int `json:"max_concurrent_nfc,omitempty"`
}

// VMwareInstanceUpdate es el cuerpo de actualización (PATCH): campos vacíos
// conservan el valor actual. Password vacío conserva la sellada.
type VMwareInstanceUpdate struct {
	Name             *string `json:"name,omitempty"`
	Type             *string `json:"type,omitempty"`
	URL              *string `json:"url,omitempty"`
	Username         *string `json:"username,omitempty"`
	Password         *string `json:"password,omitempty"`
	VerifyTLS        *bool   `json:"verify_tls,omitempty"`
	CAPEM            *string `json:"ca_pem,omitempty"`
	AgentID          *string `json:"agent_id,omitempty"`
	MaxConcurrentNFC *int    `json:"max_concurrent_nfc,omitempty"`
}

// VMwareInstanceView describe una instancia VMware en el panel. Nunca
// incluye credenciales.
type VMwareInstanceView struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	Type             string     `json:"type,omitempty"`
	URL              string     `json:"url"`
	Username         string     `json:"username"`
	VerifyTLS        bool       `json:"verify_tls"`
	HasCA            bool       `json:"has_ca"`
	AgentID          string     `json:"agent_id,omitempty"`
	AgentHostname    string     `json:"agent_hostname,omitempty"`
	MaxConcurrentNFC int        `json:"max_concurrent_nfc,omitempty"`
	LastCheck        string     `json:"last_check,omitempty"`
	LastVerifiedAt   *time.Time `json:"last_verified_at,omitempty"`
	LastType         string     `json:"last_type,omitempty"`
	LastVersion      string     `json:"last_version,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
}

// VMwareInstanceList es la respuesta de GET /api/v1/admin/vmware/instances.
type VMwareInstanceList struct {
	Items []VMwareInstanceView `json:"items"`
}

// --- Backup (BACKUP_VMWARE, fase 4) ---

// BackupVMwareJobPayload es el payload de un job BACKUP_VMWARE: captura de
// los discos de una VM VMware vía NFC al destino de almacenamiento. Sin
// credenciales en el payload (llegan por el canal mTLS en ejecución).
type BackupVMwareJobPayload struct {
	// InstanceID: instancia VMware origen (rol source).
	InstanceID string `json:"instance_id"`
	Name       string `json:"name,omitempty"`
	// VMMoRef: identificador estable de la VM en el inventario (vm-105).
	VMMoRef string `json:"vm_moref"`
	// VMInstanceUUID opcional: validación de identidad anti-VMID-reutilizado.
	VMInstanceUUID string `json:"vm_instance_uuid,omitempty"`
	// StorageTargetID: destino de los segmentos y del manifiesto.
	StorageTargetID string `json:"storage_target_id"`
	RetentionDays   int    `json:"retention_days,omitempty"`
	// ResumePrefix fuerza la carpeta exacta del destino al reintentar.
	ResumePrefix string `json:"resume_prefix,omitempty"`
	// ConsistencyMode: "" | "cold" (VM apagada, fase 4) | "snapshot"
	// (encendida, crash-consistent) | "quiesce" (encendida, quiescing de
	// VMware Tools) | "shutdown" (apagado limpio, backup y arranque).
	ConsistencyMode string `json:"consistency_mode,omitempty"`
	// OnQuiesceFail: "abort" (por defecto) | "fallback_crash_consistent".
	// Solo aplica a ConsistencyMode "quiesce": nunca se degrada la
	// consistencia en silencio.
	OnQuiesceFail string `json:"on_quiesce_fail,omitempty"`
	// OnShutdownFail: "abort" (por defecto) | "poweroff". Solo aplica a
	// ConsistencyMode "shutdown": sin VMware Tools el apagado limpio es
	// imposible; con poweroff la VM se detiene bruscamente y la consistencia
	// REAL declarada es crash_consistent (nunca cold_shutdown).
	OnShutdownFail string `json:"on_shutdown_fail,omitempty"`
	// ShutdownTimeoutSec acota el apagado limpio (por defecto 180 s).
	ShutdownTimeoutSec int `json:"shutdown_timeout_sec,omitempty"`
	// StartAfterRestore (shutdown): nil o true = arrancar la VM tras el
	// backup; false = dejarla apagada.
	StartAfterRestore *bool `json:"start_after_restore,omitempty"`

	// --- Fase 8: cadena incremental CBT. ---
	// BackupType: "" | "full" | "incremental". Un incremental exige
	// ParentManifestKey (el agente relee el padre del destino y valida la
	// cadena; el payload no duplica sus streams ni sus ChangeIds).
	BackupType string `json:"backup_type,omitempty"`
	// EnableCBT: intenta habilitar Change Block Tracking si no lo está (el
	// backup full sigue siendo válido si el host no lo permite; se reporta).
	EnableCBT bool `json:"enable_cbt,omitempty"`
	// ParentManifestKey/ID: punto anterior inmediato de la cadena.
	ParentManifestKey string `json:"parent_manifest_key,omitempty"`
	ParentManifestID  string `json:"parent_manifest_id,omitempty"`
	// BaseManifestKey/ID: primer full de la cadena.
	BaseManifestKey string `json:"base_manifest_key,omitempty"`
	BaseManifestID  string `json:"base_manifest_id,omitempty"`
	// Sequence: 1, 2… en incrementales (0 en el full base).
	Sequence int `json:"sequence,omitempty"`
}

// VMwareBackupJobResult es el resultado de un job BACKUP_VMWARE.
type VMwareBackupJobResult struct {
	ManifestID     string            `json:"manifest_id"`
	ManifestKey    string            `json:"manifest_key"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	VMMoRef        string            `json:"vm_moref"`
	Name           string            `json:"name"`
	Disks          []ImageDiskResult `json:"disks,omitempty"`
	BytesTotal     int64             `json:"bytes_total"`
	BytesUploaded  int64             `json:"bytes_uploaded"`
	DurationMS     int64             `json:"duration_ms"`
	BackupType     string            `json:"backup_type"`
	Consistency    string            `json:"consistency"`
	// Fase 5: snapshot BDR usado (VM encendida) y huérfanos pendientes.
	SnapshotName      string   `json:"snapshot_name,omitempty"`
	OrphanedSnapshots []string `json:"orphaned_snapshots,omitempty"`
	// Modo shutdown: cuándo se apagó la VM.
	ShutdownAt string `json:"shutdown_at,omitempty"`
	// Chain: metadatos de cadena incremental (fase 8; vacío en full).
	Sequence          int    `json:"sequence,omitempty"`
	BaseManifestID    string `json:"base_manifest_id,omitempty"`
	BaseManifestKey   string `json:"base_manifest_key,omitempty"`
	ParentManifestID  string `json:"parent_manifest_id,omitempty"`
	ParentManifestKey string `json:"parent_manifest_key,omitempty"`
	// CBT: la captura usó Change Block Tracking; CBTFallback explica por qué
	// se degradó a full (nunca se degrada en silencio).
	CBT         bool   `json:"cbt,omitempty"`
	CBTFallback string `json:"cbt_fallback,omitempty"`
	// ChangedBytes: bytes de los rangos modificados subidos en un incremental.
	ChangedBytes int64 `json:"changed_bytes,omitempty"`
}

// RestoreVMwareJobPayload es el payload de un job RESTORE_VMWARE: restaura
// un punto VMware (manifiesto v2) en una VM nueva o existente.
// Las credenciales NO viajan aquí: source (donde está el manifiesto, para
// descarg) y target (donde se restaura) se entregan por mTLS por rol.
type RestoreVMwareJobPayload struct {
	// InstanceID: instancia VMware ORIGEN (rol source: descarga del manifiesto).
	InstanceID string `json:"instance_id"`
	// TargetInstanceID: instancia DESTINO (rol target). Vacío = misma
	// instancia (restore local). Para cross-vCenter/ESXi, distinta.
	TargetInstanceID string `json:"target_instance_id,omitempty"`
	// ManifestKey: objeto del manifiesto v2 en el destino de almacenamiento.
	ManifestKey     string `json:"manifest_key"`
	StorageTargetID string `json:"storage_target_id"`
	// Mode: "new" (prioritario, recuperación ante desastres) | "in_place".
	Mode string `json:"mode"`
	// Target de la VM nueva: datacenter/host/pool/datastore (moref "Tipo:Valor"
	// o valor). Vacíos = el import elige por defecto en el destino.
	TargetDatacenter string `json:"target_datacenter,omitempty"`
	TargetHost       string `json:"target_host,omitempty"`
	TargetPool       string `json:"target_pool,omitempty"`
	TargetDatastore  string `json:"target_datastore,omitempty"`
	TargetName       string `json:"target_name,omitempty"`
	// TargetVMID (MoRef de la VM existente) para in_place.
	TargetVMID string `json:"target_vmid,omitempty"`
	// ConfirmDestructive: OBLIGATORIO true para in_place (borra los discos
	// actuales de la VM destino).
	ConfirmDestructive bool `json:"confirm_destructive,omitempty"`
	// NICs: desconectadas al arrancar (por defecto) para evitar conflictos
	// de IP/MAC con la VM original si sigue viva; MAC nuevas por defecto.
	ConnectNICsOnBoot bool `json:"connect_nics_on_boot,omitempty"`
	// VerifyAfterRestore: relectura del disco restaurado desde ESXi contra
	// el manifiesto (duplica el RTO: false por defecto; los segmentos ya se
	// verifican por SHA-256 al generar los VMDK).
	VerifyAfterRestore bool `json:"verify_after_restore,omitempty"`
	// StartAfterRestore: nil o true = encender la VM restaurada (con las
	// NICs según ConnectNICsOnBoot).
	// NICs desconectadas salvo ConnectNICsOnBoot).
	StartAfterRestore *bool `json:"start_after_restore,omitempty"`

	// --- Restore cross-hipervisor (fase C1): solo aplican cuando la
	// topología se SINTETIZA (manifiesto origen no VMware: imagen física o
	// VM Proxmox v1). En un restore normal v2 se ignoran y manda el
	// manifiesto. ---
	// DiskController: "lsilogicsas" (seguro) | "pvscsi" (paravirtual, puede
	// exigir drivers en el invitado) | "sata" (universal, lento).
	DiskController string `json:"disk_controller,omitempty"`
	// Firmware: "efi" | "bios" — override del firmware de la VM sintetizada
	// (los manifiestos v1 de Proxmox no lo declaran). Vacío = derivar del
	// manifiesto, si no BIOS.
	Firmware string `json:"firmware,omitempty"`
	// Network: nombre de la red estándar/portgroup destino ("VM Network" si
	// vacío). MACs siempre nuevas.
	Network string `json:"network,omitempty"`
	// Cores/MemoryMiB: override del tamaño de la VM sintetizada (0 = valor
	// deducido del origen o por defecto 4 vCPU / 4096 MiB).
	Cores     int `json:"cores,omitempty"`
	MemoryMiB int `json:"memory_mib,omitempty"`
	// TPM: añadir dispositivo vTPM 2.0 (exige firmware EFI y TPM 2.0 físico
	// en el host; sin ello el guest puede fallar al crear la VM). El ESTADO
	// del TPM del origen no migra: BitLocker puede pedir la clave de
	// recuperación.
	TPM *bool `json:"tpm,omitempty"`

	// Redimensionado opcional de discos en restore mode=new.
	DiskResizes    []DiskResizeSpec `json:"disk_resizes,omitempty"`
	DiskResizeMode string           `json:"disk_resize_mode,omitempty"`
}

// RestoreCrossRequest es el cuerpo del asistente unificado de restauración
// cross-hipervisor: POST /api/v1/admin/restore/cross. El servidor lee el
// manifiesto del punto, valida la combinación origen→destino y despacha el
// job (RESTORE_VMWARE o RESTORE_VM) con la topología sintetizada.
type RestoreCrossRequest struct {
	RestorePointID  string `json:"restore_point_id"`
	StorageTargetID string `json:"storage_target_id,omitempty"` // vacío = el del punto
	// TargetType: "vmware" | "pve". TargetInstanceID: instancia VMware
	// (worker que ejecuta y destino de la VM) o instancia PVE (nodo con el
	// agente instalado).
	TargetType       string `json:"target_type"`
	TargetInstanceID string `json:"target_instance_id"`
	TargetName       string `json:"target_name,omitempty"`

	// Comunes: NICs desconectadas salvo petición; verificación y arranque.
	ConnectNICsOnBoot bool  `json:"connect_nics_on_boot,omitempty"`
	Verify            *bool `json:"verify,omitempty"`
	StartAfterRestore *bool `json:"start_after_restore,omitempty"`

	// → VMware: datastore OBLIGATORIO (sin valor seguro por defecto);
	// host/pool/datacenter opcionales ("Tipo:Valor" o nombre).
	TargetDatastore  string `json:"target_datastore,omitempty"`
	TargetHost       string `json:"target_host,omitempty"`
	TargetPool       string `json:"target_pool,omitempty"`
	TargetDatacenter string `json:"target_datacenter,omitempty"`
	DiskController   string `json:"disk_controller,omitempty"` // lsilogicsas | pvscsi | sata
	Network          string `json:"network,omitempty"`
	Cores            int    `json:"cores,omitempty"`
	MemoryMiB        int    `json:"memory_mib,omitempty"`
	TPM              *bool  `json:"tpm,omitempty"`

	// → Proxmox: nodo (vacío = el del agente), storage OBLIGATORIO para
	// cross (p. ej. local-lvm), VMID opcional.
	Node          string `json:"node,omitempty"`
	TargetStorage string `json:"target_storage,omitempty"`
	TargetVMID    int    `json:"target_vmid,omitempty"`
	DiskBus       string `json:"disk_bus,omitempty"` // sata | scsi | virtio
	NetBridge     string `json:"net_bridge,omitempty"`
	NetModel      string `json:"net_model,omitempty"` // e1000 | virtio
	Firmware      string `json:"firmware,omitempty"`  // uefi | bios
	SecureBoot    *bool  `json:"secure_boot,omitempty"`

	// Redimensionado opcional de discos destino (mode=new).
	DiskResizes    []DiskResizeSpec `json:"disk_resizes,omitempty"`
	DiskResizeMode string           `json:"disk_resize_mode,omitempty"`
}

// RestoreCrossWarnings son las advertencias de compatibilidad que el
// servidor devuelve al asistente ANTES de despachar (el panel las muestra
// en el paso de confirmación).
type RestoreCrossWarnings struct {
	SourceProvider string   `json:"source_provider"` // vmware | pve | physical
	TargetProvider string   `json:"target_provider"`
	JobType        string   `json:"job_type"`
	Warnings       []string `json:"warnings,omitempty"`
}

// RestoreVMwareJobResult es el resultado de un job RESTORE_VMWARE.
type RestoreVMwareJobResult struct {
	VMMoRef        string            `json:"vm_moref"`
	Name           string            `json:"name"`
	Mode           string            `json:"mode"`
	Disks          []ImageDiskResult `json:"disks,omitempty"`
	BytesTotal     int64             `json:"bytes_total"`
	DurationMS     int64             `json:"duration_ms"`
	ManifestID     string            `json:"manifest_id"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	Verified       bool              `json:"verified"`
}

// --- Inventario (VMWARE_INVENTORY) ---

// VMwareInventoryJobPayload es el payload de un job VMWARE_INVENTORY:
// refresco del inventario de la instancia vía PropertyCollector.
type VMwareInventoryJobPayload struct {
	InstanceID string `json:"instance_id"`
	Name       string `json:"name,omitempty"`
}

// VMwareInventory es el inventario completo de una instancia VMware.
// Los identificadores son estables (MoRef + UUID), nunca solo nombres.
type VMwareInventory struct {
	InstanceID  string             `json:"instance_id"`
	Type        string             `json:"type"` // esxi | vcenter
	ProductName string             `json:"product_name,omitempty"`
	Version     string             `json:"version,omitempty"`
	CollectedAt time.Time          `json:"collected_at"`
	Datacenters []VMwareDatacenter `json:"datacenters"`
	Clusters    []VMwareCluster    `json:"clusters"`
	Hosts       []VMwareHost       `json:"hosts"`
	VMs         []VMwareVM         `json:"vms"`
	Datastores  []VMwareDatastore  `json:"datastores"`
	Networks    []VMwareNetwork    `json:"networks"`
}

// VMwareDatacenter describe un datacenter.
type VMwareDatacenter struct {
	MoRefID string `json:"moref_id"`
	Name    string `json:"name"`
}

// VMwareCluster describe un clúster con su configuración HA/DRS accesible.
type VMwareCluster struct {
	MoRefID      string   `json:"moref_id"`
	Name         string   `json:"name"`
	DatacenterID string   `json:"datacenter_id,omitempty"`
	HostIDs      []string `json:"host_ids,omitempty"`
	// HA y DRS habilitados (informativo; pueden no ser accesibles).
	HAEnabled  bool `json:"ha_enabled,omitempty"`
	DRSEnabled bool `json:"drs_enabled,omitempty"`
}

// VMwareHost describe un host ESXi.
type VMwareHost struct {
	MoRefID      string `json:"moref_id"`
	Name         string `json:"name"`
	DatacenterID string `json:"datacenter_id,omitempty"`
	// ClusterID vacío en hosts standalone.
	ClusterID string `json:"cluster_id,omitempty"`
	Version   string `json:"version,omitempty"`
	Build     string `json:"build,omitempty"`
	// Estado de conexión: connected | disconnected | notResponding…
	ConnectionState string `json:"connection_state,omitempty"`
	PowerState      string `json:"power_state,omitempty"`
	InMaintenance   bool   `json:"in_maintenance,omitempty"`
	NumCPUCores     int    `json:"num_cpu_cores,omitempty"`
	CPUModel        string `json:"cpu_model,omitempty"`
	CPUMhz          int64  `json:"cpu_mhz,omitempty"`
	MemoryMB        int64  `json:"memory_mb,omitempty"`
	Vendor          string `json:"vendor,omitempty"`
	Model           string `json:"model,omitempty"`
	HostUUID        string `json:"host_uuid,omitempty"`
}

// VMwareVM describe una máquina virtual del inventario con los metadatos
// necesarios para backup (fases 4-8) y restore (fases 6-7).
type VMwareVM struct {
	MoRefID      string `json:"moref_id"`
	InstanceUUID string `json:"instance_uuid,omitempty"`
	BiosUUID     string `json:"bios_uuid,omitempty"`
	Name         string `json:"name"`
	PowerState   string `json:"power_state,omitempty"` // poweredOn | poweredOff | suspended
	// Guest: familia y nombre del SO declarado + estado de VMware Tools.
	GuestFamily     string `json:"guest_family,omitempty"` // windowsGuest | linuxGuest | otherGuest
	GuestFullName   string `json:"guest_full_name,omitempty"`
	GuestState      string `json:"guest_state,omitempty"` // running | notRunning | suspended
	ToolsStatus     string `json:"tools_status,omitempty"`
	ToolsRunning    string `json:"tools_running,omitempty"`
	ToolsVersion    string `json:"tools_version,omitempty"`
	HostID          string `json:"host_id,omitempty"`
	HostName        string `json:"host_name,omitempty"`
	DatacenterID    string `json:"datacenter_id,omitempty"`
	ClusterID       string `json:"cluster_id,omitempty"`
	NumCPU          int    `json:"num_cpu,omitempty"`
	MemoryMB        int64  `json:"memory_mb,omitempty"`
	Firmware        string `json:"firmware,omitempty"` // bios | efi
	SecureBoot      bool   `json:"secure_boot,omitempty"`
	HardwareVersion string `json:"hardware_version,omitempty"` // vmx-19…
	Template        bool   `json:"template,omitempty"`
	// CBT habilitado (config.changeTrackingEnabled): nil = desconocido.
	CBTEnabled *bool `json:"cbt_enabled,omitempty"`
	// Encryption indica que la VM tiene configuración criptográfica
	// (encrypted VM / keys asignadas): backup con restricciones.
	Encrypted bool `json:"encrypted,omitempty"`
	// TPM: máquina con dispositivo vTPM virtual (recuperación limitada).
	TPM bool `json:"tpm,omitempty"`
	// Discos, controladoras y NICs con sus claves de dispositivo.
	Disks       []VMwareDiskMeta       `json:"disks,omitempty"`
	Controllers []VMwareControllerMeta `json:"controllers,omitempty"`
	NICs        []VMwareNICMeta        `json:"nics,omitempty"`
	// Snapshots existentes (informativo): BDR nunca altera la cadena ajena.
	Snapshots []VMwareSnapshotInfo `json:"snapshots,omitempty"`
}

// VMwareControllerMeta describe una controladora virtual (dispositivo clave
// para preservar el orden de discos en el restore).
type VMwareControllerMeta struct {
	DeviceKey int32  `json:"device_key"`
	Type      string `json:"type"`              // scsi | sata | nvme | ide
	Variant   string `json:"variant,omitempty"` // lsilogic | lsilogicsas | buslogic | paravirtual
	BusNumber int32  `json:"bus_number,omitempty"`
	SharedBus string `json:"shared_bus,omitempty"` // noSharing | virtualSharing | physicalSharing
}

// VMwareDiskMeta describe un disco virtual con su backing.
type VMwareDiskMeta struct {
	DeviceKey     int32  `json:"device_key"`
	ControllerKey int32  `json:"controller_key"`
	UnitNumber    int32  `json:"unit_number,omitempty"`
	CapacityBytes int64  `json:"capacity_bytes"`
	Label         string `json:"label,omitempty"`
	// FileName del backing ([datastore] carpeta/disco.vmdk).
	FileName string `json:"file_name,omitempty"`
	// Datastore del backing (MoRef y nombre resueltos).
	DatastoreID   string `json:"datastore_id,omitempty"`
	DatastoreName string `json:"datastore_name,omitempty"`
	UUID          string `json:"uuid,omitempty"`
	// Aprovisionamiento y modo.
	Thin         bool   `json:"thin,omitempty"`
	EagerlyScrub bool   `json:"eagerly_scrub,omitempty"`
	DiskMode     string `json:"disk_mode,omitempty"` // persistent | independent_persistent | …
	// Controladora resuelta (tipo y bus) para el orden de discos.
	ControllerType string `json:"controller_type,omitempty"`
	ControllerBus  int32  `json:"controller_bus,omitempty"`
	// RDM: disco mapeado a LUN físico (NO es un VMDK normal).
	IsRDM                bool   `json:"is_rdm,omitempty"`
	RDMCompatibilityMode string `json:"rdm_compatibility_mode,omitempty"` // physical | virtual
	// Independent: excluido de snapshots de VM (semántica especial).
	Independent bool `json:"independent,omitempty"`
	// Supported=false con ExcludeReason: no respaldable con seguridad.
	Supported     bool   `json:"supported"`
	ExcludeReason string `json:"exclude_reason,omitempty"`
}

// VMwareNICMeta describe un adaptador de red virtual.
type VMwareNICMeta struct {
	DeviceKey int32  `json:"device_key"`
	Label     string `json:"label,omitempty"`
	// Network: nombre resuelto del portgroup/dvpg/opaque.
	NetworkName    string `json:"network_name,omitempty"`
	NetworkID      string `json:"network_id,omitempty"`   // MoRef
	NetworkType    string `json:"network_type,omitempty"` // standard | distributed | opaque
	MACAddress     string `json:"mac_address,omitempty"`
	Connected      bool   `json:"connected,omitempty"`
	StartConnected bool   `json:"start_connected,omitempty"`
}

// VMwareSnapshotInfo describe un snapshot EXISTENTE de la VM (no de BDR).
type VMwareSnapshotInfo struct {
	MoRefID    string    `json:"moref_id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at,omitempty"`
	ChildCount int       `json:"child_count,omitempty"`
}

// VMwareDatastore describe un datastore.
type VMwareDatastore struct {
	MoRefID       string `json:"moref_id"`
	Name          string `json:"name"`
	Type          string `json:"type,omitempty"` // VMFS | NFS | vSAN | SMB | …
	CapacityBytes int64  `json:"capacity_bytes,omitempty"`
	FreeBytes     int64  `json:"free_bytes,omitempty"`
	Accessible    bool   `json:"accessible,omitempty"`
	// HostIDs con acceso (para validar destino de restore).
	HostIDs []string `json:"host_ids,omitempty"`
}

// VMwareNetwork describe una red (standard portgroup, distributed port
// group u opaque/NSX).
type VMwareNetwork struct {
	MoRefID string `json:"moref_id"`
	Name    string `json:"name"`
	// Type: standard | distributed | opaque.
	Type string `json:"type"`
	// SwitchID: MoRef del vSwitch estándar o DVSwitch asociado.
	SwitchID   string `json:"switch_id,omitempty"`
	SwitchName string `json:"switch_name,omitempty"`
}

// VMwareInventoryJobResult es el resultado de un job VMWARE_INVENTORY. El
// inventario completo viaja comprimido (gzip+base64) para respetar el límite
// del campo Result del job; el servidor lo decodifica y lo cachea por
// instancia en VMwareInventorySnapshot.
type VMwareInventoryJobResult struct {
	InstanceID  string    `json:"instance_id"`
	Type        string    `json:"type"`
	CollectedAt time.Time `json:"collected_at"`
	Counts      struct {
		Datacenters int `json:"datacenters"`
		Clusters    int `json:"clusters"`
		Hosts       int `json:"hosts"`
		VMs         int `json:"vms"`
		Datastores  int `json:"datastores"`
		Networks    int `json:"networks"`
	} `json:"counts"`
	InventoryGzipB64 string `json:"inventory_gzip_b64"`
}

// MigratePVEToVMwareJobPayload es el payload de un job MIGRATE_PVE_VMWARE:
// el agente del nodo Proxmox origen lee los discos vía qemu-nbd y los sube
// en streaming directo al datastore HTTP del ESXi/vCenter destino sin pasar
// por el storage de backup. Las credenciales VMware no viajan aquí: el agente
// las solicita con role=target.
type MigratePVEToVMwareJobPayload struct {
	InstanceID       string `json:"instance_id"` // PVE origen
	Node             string `json:"node,omitempty"`
	VMID             int    `json:"vmid"`
	Name             string `json:"name,omitempty"`
	ConsistencyMode  string `json:"consistency_mode,omitempty"` // "shutdown" | "snapshot"
	TargetInstanceID string `json:"target_instance_id"`         // VMware destino
	TargetDatastore  string `json:"target_datastore"`
	TargetName       string `json:"target_name,omitempty"`
	DiskController   string `json:"disk_controller,omitempty"` // "lsilogicsas" | "pvscsi" | "sata"
	Network          string `json:"network,omitempty"`
	ConnectNICs      bool   `json:"connect_nics,omitempty"`
	Firmware         string `json:"firmware,omitempty"` // "" (auto) | "bios" | "efi"
	Cores            int    `json:"cores,omitempty"`
	MemoryMiB        int    `json:"memory_mib,omitempty"`
	PowerOn          bool   `json:"power_on,omitempty"`
}

// MigratePVEToVMwareJobResult es el resultado de un job MIGRATE_PVE_VMWARE.
type MigratePVEToVMwareJobResult struct {
	TargetName      string            `json:"target_name"`
	TargetMoRef     string            `json:"target_moref"`
	TargetDatastore string            `json:"target_datastore"`
	Consistency     string            `json:"consistency"`
	Disks           []ImageDiskResult `json:"disks"`
	DurationSec     float64           `json:"duration_sec"`
}

// VMwareMigrateToPVERequest es el cuerpo de POST /api/v1/admin/vmware/instances/{id}/vms/{moref}/migrate.
type VMwareMigrateToPVERequest struct {
	TargetInstanceID string `json:"target_instance_id"` // ID de instancia Proxmox destino
	TargetStorage    string `json:"target_storage"`
	TargetName       string `json:"target_name,omitempty"`
	TargetVMID       int    `json:"target_vmid,omitempty"`
	ConsistencyMode  string `json:"consistency_mode,omitempty"` // "shutdown" (defecto) | "snapshot" | "quiesce" | "cold"
	OnShutdownFail   string `json:"on_shutdown_fail,omitempty"` // "" | "poweroff"
	DiskBus          string `json:"disk_bus,omitempty"`         // "sata" | "scsi" | "virtio"
	NetBridge        string `json:"net_bridge,omitempty"`       // p. ej. "vmbr0"
	NetModel         string `json:"net_model,omitempty"`        // "e1000" | "virtio"
	NetLinkDown      *bool  `json:"net_link_down,omitempty"`
	Firmware         string `json:"firmware,omitempty"` // "" | "uefi" | "bios"
	TPM              *bool  `json:"tpm,omitempty"`
	SecureBoot       *bool  `json:"secure_boot,omitempty"`
	Cores            int    `json:"cores,omitempty"`
	MemoryMiB        int    `json:"memory_mib,omitempty"`
	StartAfter       bool   `json:"start_after,omitempty"`
}

// MigrateVMwareToPVESendJobPayload es el payload del job MIGRATE_VMWARE_PVE_SEND.
type MigrateVMwareToPVESendJobPayload struct {
	InstanceID      string                    `json:"instance_id"` // VMware origen
	VMMoRef         string                    `json:"vm_moref"`
	VMInstanceUUID  string                    `json:"vm_instance_uuid,omitempty"`
	ConsistencyMode string                    `json:"consistency_mode,omitempty"`
	OnShutdownFail  string                    `json:"on_shutdown_fail,omitempty"`
	TargetStorage   string                    `json:"target_storage"`
	TargetName      string                    `json:"target_name,omitempty"`
	DiskBus         string                    `json:"disk_bus,omitempty"`
	NetBridge       string                    `json:"net_bridge,omitempty"`
	NetModel        string                    `json:"net_model,omitempty"`
	NetLinkDown     *bool                     `json:"net_link_down,omitempty"`
	Firmware        string                    `json:"firmware,omitempty"`
	TPM             *bool                     `json:"tpm,omitempty"`
	SecureBoot      *bool                     `json:"secure_boot,omitempty"`
	Cores           int                       `json:"cores,omitempty"`
	MemoryMiB       int                       `json:"memory_mib,omitempty"`
	SessionID       string                    `json:"session_id"`
	LocalRecv       *MigratePVERecvJobPayload `json:"local_recv,omitempty"`
}

// MigrateVMwareToPVESendJobResult es el resultado de MIGRATE_VMWARE_PVE_SEND.
type MigrateVMwareToPVESendJobResult struct {
	SessionID     string            `json:"session_id"`
	Consistency   string            `json:"consistency"`
	Disks         []ImageDiskResult `json:"disks"`
	BytesSentRaw  int64             `json:"bytes_sent_raw"`
	BytesSentWire int64             `json:"bytes_sent_wire,omitempty"`
	DurationSec   float64           `json:"duration_sec"`
}
