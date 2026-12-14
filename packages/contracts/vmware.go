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
	InstanceUUID string `json:"instance_uuid,omitempty"`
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
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"`
	URL      string `json:"url"`
	Username string `json:"username"`
	VerifyTLS bool  `json:"verify_tls"`
	HasCA    bool   `json:"has_ca"`
	AgentID  string `json:"agent_id,omitempty"`
	AgentHostname string `json:"agent_hostname,omitempty"`
	MaxConcurrentNFC int `json:"max_concurrent_nfc,omitempty"`
	LastCheck      string     `json:"last_check,omitempty"`
	LastVerifiedAt *time.Time `json:"last_verified_at,omitempty"`
	LastType       string     `json:"last_type,omitempty"`
	LastVersion    string     `json:"last_version,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// VMwareInstanceList es la respuesta de GET /api/v1/admin/vmware/instances.
type VMwareInstanceList struct {
	Items []VMwareInstanceView `json:"items"`
}
