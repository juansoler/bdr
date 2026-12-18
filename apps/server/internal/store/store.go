// Package store define el almacenamiento del plano de control.
//
// Diseño (0.4): un documento de estado tipado (State) con transacciones
// View/Update serializadas. Memory lo mantiene en RAM; File lo persiste en
// state.json con escritura atómica tras cada Update. La auditoría va aparte,
// en un registro append-only encadenado por hash (AuditLog).
//
// Este modelo es adecuado para un solo nodo y decenas/cientos de equipos. La
// migración a PostgreSQL (docs/05-modelo-datos.md) sustituirá esta capa: cada
// colección de State corresponde a una tabla.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
)

// Errores de dominio del almacenamiento.
var (
	ErrNotFound      = errors.New("not found")
	ErrTokenUsed     = errors.New("enrollment token already used")
	ErrTokenExpired  = errors.New("enrollment token expired")
	ErrTokenHostname = errors.New("enrollment token hostname mismatch")
	ErrTokenRevoked  = errors.New("enrollment token revoked")
	ErrConflict      = errors.New("conflict")
)

// SchemaVersion es la versión actual de state.json.
const SchemaVersion = 2

// EnrollmentToken es un token de un solo uso. Solo se persiste su hash.
type EnrollmentToken struct {
	ID               string `json:"ID"`
	TokenHash        string `json:"TokenHash"`
	ExpectedHostname string `json:"ExpectedHostname"`
	// AgentID, si no está vacío, convierte el token en token de RECONEXIÓN:
	// el enrolamiento no crea un agente nuevo sino que reenlaza este
	// (misma identidad: grupos, planes e historial se conservan).
	AgentID       string     `json:"AgentID,omitempty"`
	CreatedAt     time.Time  `json:"CreatedAt"`
	ExpiresAt     time.Time  `json:"ExpiresAt"`
	UsedAt        *time.Time `json:"UsedAt"`
	UsedByAgentID string     `json:"UsedByAgentID"`
	RevokedAt     *time.Time `json:"RevokedAt,omitempty"`
	GroupID       string     `json:"GroupID,omitempty"`
	PlanID        string     `json:"PlanID,omitempty"`
	Note          string     `json:"Note,omitempty"`
	CreatedBy     string     `json:"CreatedBy,omitempty"`
}

// Agent es un equipo registrado. Solo se persiste el hash de su API key.
type Agent struct {
	ID            string     `json:"ID"`
	Hostname      string     `json:"Hostname"`
	OSFamily      string     `json:"OSFamily"`
	OSVersion     string     `json:"OSVersion"`
	Arch          string     `json:"Arch"`
	AgentVersion  string     `json:"AgentVersion"`
	Status        string     `json:"Status"`
	ReportedState string     `json:"ReportedState,omitempty"`
	CurrentJobID  string     `json:"CurrentJobID,omitempty"`
	EnrolledAt    time.Time  `json:"EnrolledAt"`
	LastSeenAt    *time.Time `json:"LastSeenAt"`
	RevokedAt     *time.Time `json:"RevokedAt"`
	RevokedReason string     `json:"RevokedReason,omitempty"`
	APIKeyHash    string     `json:"APIKeyHash"`
	Inventory     []byte     `json:"Inventory"`
	InventoryHash string     `json:"InventoryHash"`
	CertSerial    string     `json:"CertSerial,omitempty"`
	CertNotAfter  *time.Time `json:"CertNotAfter,omitempty"`
	// UpgradeRequestedAt marca la solicitud del operador de forzar la
	// actualización del agente (POST /admin/agents/{id}/upgrade); se limpia
	// al entregar la oferta por heartbeat.
	UpgradeRequestedAt *time.Time `json:"UpgradeRequestedAt,omitempty"`
	MaintenanceUntil   *time.Time `json:"MaintenanceUntil,omitempty"`
	MaintenanceReason  string     `json:"MaintenanceReason,omitempty"`
	// Capabilities: motores anunciados por el agente en su heartbeat
	// (p. ej. "vmware:v1"). Vacío en agentes anteriores a la negociación.
	Capabilities []string `json:"Capabilities,omitempty"`
}

// Plan es un plan de protección.
type Plan struct {
	ID          string   `json:"ID"`
	Name        string   `json:"Name"`
	Description string   `json:"Description,omitempty"`
	Kind        string   `json:"Kind"`
	Paths       []string `json:"Paths"`
	Excludes    []string `json:"Excludes"`
	// Disks (planes de imagen): índices de disco a capturar; vacío = todos
	// los discos fijos.
	Disks     []int               `json:"Disks"`
	Enabled   bool                `json:"Enabled"`
	Schedule  string              `json:"Schedule,omitempty"`
	Timezone  string              `json:"Timezone,omitempty"`
	Window    *contracts.Window   `json:"Window,omitempty"`
	Retention contracts.Retention `json:"Retention"`
	RPOHours  int                 `json:"RPOHours,omitempty"`
	// StorageTargetID: destino S3 donde el agente escribe este plan
	// (repositorio Kopia dedicado); vacío = repositorio central.
	StorageTargetID string    `json:"StorageTargetID,omitempty"`
	CreatedAt       time.Time `json:"CreatedAt"`
	UpdatedAt       time.Time `json:"UpdatedAt"`
}

// Assignment relaciona un plan con un agente o un grupo.
type Assignment struct {
	ID         string    `json:"ID"`
	PlanID     string    `json:"PlanID"`
	TargetType string    `json:"TargetType"`
	TargetID   string    `json:"TargetID"`
	AgentID    string    `json:"AgentID,omitempty"` // solo para leer estados 0.2/0.3
	Enabled    bool      `json:"Enabled"`
	CreatedAt  time.Time `json:"CreatedAt"`
}

// Group es un grupo de equipos con jerarquía opcional.
type Group struct {
	ID                string     `json:"ID"`
	Name              string     `json:"Name"`
	Description       string     `json:"Description,omitempty"`
	ParentID          string     `json:"ParentID,omitempty"`
	MemberIDs         []string   `json:"MemberIDs"`
	MaintenanceUntil  *time.Time `json:"MaintenanceUntil,omitempty"`
	MaintenanceReason string     `json:"MaintenanceReason,omitempty"`
	CreatedAt         time.Time  `json:"CreatedAt"`
	UpdatedAt         time.Time  `json:"UpdatedAt"`
}

// Estados de un job (alias de contracts).
const (
	JobPending   = contracts.JobPending
	JobLeased    = contracts.JobLeased
	JobRunning   = contracts.JobRunning
	JobSucceeded = contracts.JobSucceeded
	JobFailed    = contracts.JobFailed
	JobCanceled  = contracts.JobCanceled
	JobExpired   = contracts.JobExpired
)

// Job es una unidad de trabajo asignada a un agente.
type Job struct {
	ID                string     `json:"ID"`
	Type              string     `json:"Type"`
	State             string     `json:"State"`
	AgentID           string     `json:"AgentID"`
	PlanID            string     `json:"PlanID"`
	RestorePointID    string     `json:"RestorePointID,omitempty"`
	Trigger           string     `json:"Trigger,omitempty"`
	Payload           []byte     `json:"Payload"`
	Result            []byte     `json:"Result"`
	Progress          int        `json:"Progress"`
	Message           string     `json:"Message,omitempty"`
	BytesDone         int64      `json:"BytesDone,omitempty"`
	BytesTotal        int64      `json:"BytesTotal,omitempty"`
	ErrorCode         string     `json:"ErrorCode"`
	ErrorMessage      string     `json:"ErrorMessage"`
	Attempts          int        `json:"Attempts,omitempty"`
	MaxAttempts       int        `json:"MaxAttempts,omitempty"`
	RetryOf           string     `json:"RetryOf,omitempty"`
	CreatedBy         string     `json:"CreatedBy,omitempty"`
	IdempotencyKey    string     `json:"IdempotencyKey,omitempty"`
	CreatedAt         time.Time  `json:"CreatedAt"`
	UpdatedAt         time.Time  `json:"UpdatedAt"`
	StartedAt         *time.Time `json:"StartedAt,omitempty"`
	FinishedAt        *time.Time `json:"FinishedAt,omitempty"`
	LeaseUntil        *time.Time `json:"LeaseUntil"`
	CancelRequestedAt *time.Time `json:"CancelRequestedAt,omitempty"`
}

// RestorePoint es un snapshot recuperable de una ruta.
type RestorePoint struct {
	ID           string     `json:"ID"`
	AgentID      string     `json:"AgentID"`
	PlanID       string     `json:"PlanID,omitempty"`
	JobID        string     `json:"JobID"`
	Kind         string     `json:"Kind"`
	SnapshotID   string     `json:"SnapshotID"`
	RootObjectID string     `json:"RootObjectID,omitempty"`
	SourcePath   string     `json:"SourcePath"`
	SourceHost   string     `json:"SourceHost,omitempty"`
	SourceUser   string     `json:"SourceUser,omitempty"`
	CreatedAt    time.Time  `json:"CreatedAt"`
	StartTime    time.Time  `json:"StartTime"`
	EndTime      time.Time  `json:"EndTime"`
	SizeBytes    int64      `json:"SizeBytes"`
	Files        int64      `json:"Files"`
	Dirs         int64      `json:"Dirs"`
	ErrorCount   int        `json:"ErrorCount"`
	VerifyState  string     `json:"VerifyState"`
	VerifiedAt   *time.Time `json:"VerifiedAt,omitempty"`
	VerifyDetail string     `json:"VerifyDetail,omitempty"`
	ExpiredAt    *time.Time `json:"ExpiredAt,omitempty"`
	PinProtected bool       `json:"PinProtected,omitempty"`
	// TargetID: destino de almacenamiento donde vive este punto (objetos de
	// imagen/VM o repo Kopia del destino en backups de archivo); vacío en
	// puntos del repo central.
	TargetID         string `json:"TargetID,omitempty"`
	RootSHA256       string `json:"RootSHA256,omitempty"`
	ManifestObjectID string `json:"ManifestObjectID,omitempty"`

	// SQL: metadatos del motor SQL Server (Kind "sql"); nil en el resto.
	SQL *SQLBackupMeta `json:"SQL,omitempty"`
	// PG: metadatos del motor PostgreSQL (Kind "pg"); nil en el resto.
	PG *PGBackupMeta `json:"PG,omitempty"`
	// VMware: metadatos del proveedor VMware (Kind "vmware"); nil en el resto.
	VMware *VMwareBackupMeta `json:"VMware,omitempty"`
}

// SQLInventorySnapshot es la caché del inventario de bases de una
// instancia SQL (agente+servidor+instancia), actualizada cuando un job
// SQL_INVENTORY termina bien. La usa el panel para poblar el selector de
// bases al elegir el nodo.
type SQLInventorySnapshot struct {
	AgentID   string                      `json:"AgentID"`
	Server    string                      `json:"Server"`
	Instance  string                      `json:"Instance,omitempty"`
	Items     []contracts.SQLDatabaseView `json:"Items"`
	UpdatedAt time.Time                   `json:"UpdatedAt"`
}

// PGBackupMeta guarda lo propio de un punto de restauración PostgreSQL
// (Kind "pg"): conexión de origen y flags de integridad del dump.
type PGBackupMeta struct {
	Host      string `json:"Host"`
	Port      string `json:"Port,omitempty"`
	Database  string `json:"Database"`
	RepoURI   string `json:"RepoURI,omitempty"`
	Verified  bool   `json:"Verified"`
	SizeBytes int64  `json:"SizeBytes,omitempty"`
}

// SQLCertificate es la custodia de un certificado de SQL Server usado para// cifrar backups (RF-45): sin el .cer/.pvk custodiados y su contraseña,
// los medios cifrados son irrecuperables. La contraseña del .pvk queda
// sellada (PasswordSealed, via secrets.Box).
type SQLCertificate struct {
	Name           string    `json:"Name"`   // nombre del certificado en master
	Server         string    `json:"Server"` // host o host\instancia de origen
	Instance       string    `json:"Instance,omitempty"`
	TargetID       string    `json:"TargetID,omitempty"` // destino de la custodia
	PasswordSealed string    `json:"PasswordSealed,omitempty"`
	CertURI        string    `json:"CertURI,omitempty"` // .cer custodiado
	PvkURI         string    `json:"PvkURI,omitempty"`  // .pvk custodiado
	LastBackupAt   time.Time `json:"LastBackupAt,omitempty"`
	CreatedAt      time.Time `json:"CreatedAt"`
}

// SQLPlan es un plan programado de backup para una base de SQL Server.// Se ejecuta en el agente del host SQL (SSPI de la cuenta de servicio) y
// transfiere el resultado al destino de almacenamiento indicado.
type SQLPlan struct {
	ID              string    `json:"ID"`
	AgentID         string    `json:"AgentID"`            // agente del host SQL
	Server          string    `json:"Server"`             // host o host\instancia
	Instance        string    `json:"Instance,omitempty"` // instancia con nombre
	Database        string    `json:"Database"`
	Type            string    `json:"Type"` // FULL | DIFFERENTIAL | LOG | COPY_ONLY
	Schedule        string    `json:"Schedule"`
	Timezone        string    `json:"Timezone,omitempty"`
	StorageTargetID string    `json:"StorageTargetID"`
	RetentionDays   int       `json:"RetentionDays,omitempty"` // 0 = el del destino
	Verify          *bool     `json:"Verify,omitempty"`        // nil = verificar
	Enabled         bool      `json:"Enabled"`
	VerifyCron      string    `json:"VerifyCron,omitempty"`
	EncryptCert     string    `json:"EncryptCert,omitempty"` // RF-45: cifrar backups del plan
	LastJobID       string    `json:"LastJobID,omitempty"`
	NextRunAt       time.Time `json:"NextRunAt,omitempty"`
	NextVerifyAt    time.Time `json:"NextVerifyAt,omitempty"`
	CreatedAt       time.Time `json:"CreatedAt"`
	UpdatedAt       time.Time `json:"UpdatedAt"`
}

// VMwarePlan es un plan programado de backup de una VM VMware (modelo plano
// como SQLPlan): cron, modo de consistencia, tipo (full|incremental CBT) y
// destino. El servidor crea el job BACKUP_VMWARE cuando el plan vence.
type VMwarePlan struct {
	ID              string    `json:"ID"`
	InstanceID      string    `json:"InstanceID"` // instancia VMware (worker)
	VMMoRef         string    `json:"VMMoRef"`
	VMInstanceUUID  string    `json:"VMInstanceUUID,omitempty"` // identity drift guard
	VMName          string    `json:"VMName,omitempty"`
	BackupType      string    `json:"BackupType,omitempty"` // full | incremental
	ConsistencyMode string    `json:"ConsistencyMode,omitempty"`
	EnableCBT       bool      `json:"EnableCBT,omitempty"`
	Schedule        string    `json:"Schedule"` // cron
	Timezone        string    `json:"Timezone,omitempty"`
	Window          string    `json:"Window,omitempty"` // "HH:MM-HH:MM" opcional
	StorageTargetID string    `json:"StorageTargetID"`
	RetentionDays   int       `json:"RetentionDays,omitempty"` // 0 = el del destino
	Enabled         bool      `json:"Enabled"`
	RPOHours        int       `json:"RPOHours,omitempty"`
	LastJobID       string    `json:"LastJobID,omitempty"`
	LastJobState    string    `json:"LastJobState,omitempty"`
	NextRunAt       time.Time `json:"NextRunAt,omitempty"`
	CreatedAt       time.Time `json:"CreatedAt"`
	UpdatedAt       time.Time `json:"UpdatedAt"`
}

// PVEHostPlan programa un backup periódico de configuración del host Proxmox (ProxSave).
type PVEHostPlan struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	InstanceID      string     `json:"instance_id"`
	StorageTargetID string     `json:"storage_target_id"`
	ScheduleCron    string     `json:"schedule_cron"`
	RetentionDays   int        `json:"retention_days,omitempty"`
	IncludeSecrets  bool       `json:"include_secrets,omitempty"`
	CustomPaths     []string   `json:"custom_paths,omitempty"`
	ExcludePatterns []string   `json:"exclude_patterns,omitempty"`
	AgePublicKey    string     `json:"age_public_key,omitempty"`
	LocalCopyPath   string     `json:"local_copy_path,omitempty"`
	Enabled         bool       `json:"enabled"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	NextRunAt       time.Time  `json:"next_run_at,omitempty"`
	LastJobID       string     `json:"last_job_id,omitempty"`
	LastJobState    string     `json:"last_job_state,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// SQLBackupMeta guarda lo propio de un punto de restauración SQL Server:// instancia/base, tipo de backup, LSNs (numeric(25,0) como texto) y flags
// de integridad. Los LSN permiten seleccionar la cadena para PITR.
type SQLBackupMeta struct {
	Instance    string `json:"Instance"` // host o host\instancia consultada
	Database    string `json:"Database"`
	BackupType  string `json:"BackupType"` // FULL | DIFFERENTIAL | LOG | COPY_ONLY
	RepoURI     string `json:"RepoURI,omitempty"`
	DatabaseLSN string `json:"DatabaseLSN,omitempty"`
	FirstLSN    string `json:"FirstLSN,omitempty"`
	LastLSN     string `json:"LastLSN,omitempty"`
	Checksum    bool   `json:"Checksum"`
	Compression bool   `json:"Compression"`
	Verified    bool   `json:"Verified"`
}

// Alert es una alerta deduplicada por Key.
type Alert struct {
	ID         string     `json:"ID"`
	Key        string     `json:"Key"`
	Kind       string     `json:"Kind"`
	Severity   string     `json:"Severity"`
	State      string     `json:"State"`
	Title      string     `json:"Title"`
	Detail     string     `json:"Detail,omitempty"`
	AgentID    string     `json:"AgentID,omitempty"`
	PlanID     string     `json:"PlanID,omitempty"`
	JobID      string     `json:"JobID,omitempty"`
	Count      int        `json:"Count"`
	FirstAt    time.Time  `json:"FirstAt"`
	LastAt     time.Time  `json:"LastAt"`
	AckBy      string     `json:"AckBy,omitempty"`
	AckAt      *time.Time `json:"AckAt,omitempty"`
	ResolvedBy string     `json:"ResolvedBy,omitempty"`
	ResolvedAt *time.Time `json:"ResolvedAt,omitempty"`
	NotifiedAt *time.Time `json:"NotifiedAt,omitempty"`
}

// User es un usuario de administración.
type User struct {
	ID                string     `json:"ID"`
	Email             string     `json:"Email"`
	Name              string     `json:"Name"`
	Role              string     `json:"Role"`
	PasswordHash      string     `json:"PasswordHash"`
	TOTPSecret        string     `json:"TOTPSecret,omitempty"` // cifrado con secrets.Box
	TOTPPending       string     `json:"TOTPPending,omitempty"`
	TOTPEnabled       bool       `json:"TOTPEnabled"`
	TOTPLastStep      int64      `json:"TOTPLastStep,omitempty"`
	RecoveryHashes    []string   `json:"RecoveryHashes,omitempty"`
	Disabled          bool       `json:"Disabled"`
	CreatedAt         time.Time  `json:"CreatedAt"`
	UpdatedAt         time.Time  `json:"UpdatedAt"`
	LastLoginAt       *time.Time `json:"LastLoginAt,omitempty"`
	PasswordChangedAt time.Time  `json:"PasswordChangedAt"`
}

// Session es una sesión de panel. Solo se guarda el hash del identificador.
type Session struct {
	IDHash      string     `json:"IDHash"`
	UserID      string     `json:"UserID"`
	CSRF        string     `json:"CSRF"`
	CreatedAt   time.Time  `json:"CreatedAt"`
	ExpiresAt   time.Time  `json:"ExpiresAt"`
	LastSeenAt  time.Time  `json:"LastSeenAt"`
	MFAPassed   bool       `json:"MFAPassed"`
	MFAFailures int        `json:"MFAFailures,omitempty"`
	StepUpUntil *time.Time `json:"StepUpUntil,omitempty"`
	IP          string     `json:"IP,omitempty"`
	UserAgent   string     `json:"UserAgent,omitempty"`
}

// APIToken es un token de integración. Solo se guarda su hash.
type APIToken struct {
	ID          string     `json:"ID"`
	Name        string     `json:"Name"`
	Role        string     `json:"Role"`
	Prefix      string     `json:"Prefix"`
	TokenHash   string     `json:"TokenHash"`
	OwnerUserID string     `json:"OwnerUserID,omitempty"`
	CreatedAt   time.Time  `json:"CreatedAt"`
	CreatedBy   string     `json:"CreatedBy,omitempty"`
	ExpiresAt   *time.Time `json:"ExpiresAt,omitempty"`
	LastUsedAt  *time.Time `json:"LastUsedAt,omitempty"`
	RevokedAt   *time.Time `json:"RevokedAt,omitempty"`
}

// IdempotencyRecord guarda la respuesta de un POST con Idempotency-Key (24 h).
type IdempotencyRecord struct {
	Key       string    `json:"Key"` // actor|método|ruta|clave
	BodyHash  string    `json:"BodyHash"`
	Status    int       `json:"Status"`
	Response  []byte    `json:"Response"`
	CreatedAt time.Time `json:"CreatedAt"`
}

// InventoryRecord es una versión distinta del inventario de un agente.
type InventoryRecord struct {
	Hash        string    `json:"Hash"`
	CollectedAt time.Time `json:"CollectedAt"`
	Data        []byte    `json:"Data"`
}

// RepoCredential es la credencial Kopia de un agente (contraseña cifrada).
type RepoCredential struct {
	AgentID     string    `json:"AgentID"`
	Username    string    `json:"Username"`
	Hostname    string    `json:"Hostname"`
	PasswordEnc string    `json:"PasswordEnc"`
	Version     int       `json:"Version"`
	CreatedAt   time.Time `json:"CreatedAt"`
	RotatedAt   time.Time `json:"RotatedAt"`
}

// TerminalSession es la metadata de una sesión de terminal remota.
type TerminalSession struct {
	ID           string     `json:"ID"`
	AgentID      string     `json:"AgentID"`
	OperatorID   string     `json:"OperatorID"`
	OperatorName string     `json:"OperatorName,omitempty"`
	Shell        string     `json:"Shell"`
	Privilege    string     `json:"Privilege"`
	Cols         uint16     `json:"Cols"`
	Rows         uint16     `json:"Rows"`
	State        string     `json:"State"`
	CreatedAt    time.Time  `json:"CreatedAt"`
	OpenedAt     *time.Time `json:"OpenedAt,omitempty"`
	ClosedAt     *time.Time `json:"ClosedAt,omitempty"`
	ExpiresAt    time.Time  `json:"ExpiresAt"`
	Reason       string     `json:"Reason,omitempty"`
	AgentName    string     `json:"AgentName,omitempty"` // optional display name
}

// ScreenSession es la metadata de una sesión de acceso por pantalla (VNC).
type ScreenSession struct {
	ID             string     `json:"ID"`
	AgentID        string     `json:"AgentID"`
	OperatorID     string     `json:"OperatorID"`
	OperatorName   string     `json:"OperatorName,omitempty"`
	Quality        string     `json:"Quality"`
	AllowClipboard bool       `json:"AllowClipboard"`
	State          string     `json:"State"`
	CreatedAt      time.Time  `json:"CreatedAt"`
	OpenedAt       *time.Time `json:"OpenedAt,omitempty"`
	ClosedAt       *time.Time `json:"ClosedAt,omitempty"`
	ExpiresAt      time.Time  `json:"ExpiresAt"`
	Reason         string     `json:"Reason,omitempty"`
}

// ScheduleEntry es el estado del programador por (plan, agente).
type ScheduleEntry struct {
	PlanID     string     `json:"PlanID"`
	AgentID    string     `json:"AgentID"`
	Schedule   string     `json:"Schedule"`
	NextRunAt  time.Time  `json:"NextRunAt"`
	LastRunAt  *time.Time `json:"LastRunAt,omitempty"`
	LastJobID  string     `json:"LastJobID,omitempty"`
	LastSkipAt *time.Time `json:"LastSkipAt,omitempty"`
	SkipReason string     `json:"SkipReason,omitempty"`
}

// Settings son los ajustes del sistema (secretos cifrados).
type Settings struct {
	EnvironmentName     string   `json:"EnvironmentName"`
	AgentOfflineMinutes int      `json:"AgentOfflineMinutes"`
	AlertMinSeverity    string   `json:"AlertMinSeverity"`
	AlertRenotifyHours  int      `json:"AlertRenotifyHours"`
	WebhookURL          string   `json:"WebhookURL"`
	WebhookFormat       string   `json:"WebhookFormat,omitempty"`
	WebhookSecretEnc    string   `json:"WebhookSecretEnc,omitempty"`
	SMTPHost            string   `json:"SMTPHost"`
	SMTPPort            int      `json:"SMTPPort"`
	SMTPUsername        string   `json:"SMTPUsername"`
	SMTPPasswordEnc     string   `json:"SMTPPasswordEnc,omitempty"`
	SMTPFrom            string   `json:"SMTPFrom"`
	SMTPTo              []string `json:"SMTPTo"`
	SMTPStartTLS        bool     `json:"SMTPStartTLS"`
	SessionHours        int      `json:"SessionHours"`
}

// PVEInstance es una instancia de Proxmox registrada para inventario y
// operación desde el panel. El secreto del token viaja cifrado.
type PVEInstance struct {
	ID             string     `json:"ID"`
	Name           string     `json:"Name"`
	URL            string     `json:"URL"`
	TokenUser      string     `json:"TokenUser"`
	TokenID        string     `json:"TokenID"`
	TokenSecretEnc string     `json:"TokenSecretEnc"`
	VerifyTLS      bool       `json:"VerifyTLS"`
	CreatedAt      time.Time  `json:"CreatedAt"`
	LastVerifiedAt *time.Time `json:"LastVerifiedAt,omitempty"`
	LastCheck      string     `json:"LastCheck,omitempty"`
	// AgentID del agente instalado en el nodo PVE: ejecuta los jobs de
	// backup/restore de VMs de esta instancia. Vacío = sin agente.
	AgentID string `json:"AgentID,omitempty"`
}

// PVEBundleGuest representa una VM o LXC capturada dentro de un PVEBundle.
type PVEBundleGuest struct {
	VMID           int      `json:"VMID"`
	Name           string   `json:"Name"`
	Type           string   `json:"Type"` // qemu | lxc
	Node           string   `json:"Node,omitempty"`
	RestorePointID string   `json:"RestorePointID,omitempty"`
	SizeBytes      int64    `json:"SizeBytes,omitempty"`
	Status         string   `json:"Status"` // pending | succeeded | failed
	Error          string   `json:"Error,omitempty"`
	SourceStorages []string `json:"SourceStorages,omitempty"`
	SourceBridges  []string `json:"SourceBridges,omitempty"`
}

// PVEBundle agrupa el backup de configuración del nodo PVE y sus VMs/LXCs.
type PVEBundle struct {
	ID                 string                        `json:"ID"`
	InstanceID         string                        `json:"InstanceID"`
	InstanceName       string                        `json:"InstanceName,omitempty"`
	Node               string                        `json:"Node,omitempty"`
	StorageTargetID    string                        `json:"StorageTargetID"`
	OperationID        string                        `json:"OperationID,omitempty"`
	Status             string                        `json:"Status"` // running | complete | partial | failed
	HostRestorePointID string                        `json:"HostRestorePointID,omitempty"`
	PVEVersion         string                        `json:"PVEVersion,omitempty"`
	SourceBridges      []string                      `json:"SourceBridges,omitempty"`
	SourceStorages     []contracts.PVEStorageSummary `json:"SourceStorages,omitempty"`
	Guests             []PVEBundleGuest              `json:"Guests"`
	TotalBytes         int64                         `json:"TotalBytes"`
	CreatedAt          time.Time                     `json:"CreatedAt"`
	CreatedBy          string                        `json:"CreatedBy,omitempty"`
}

// PVEOperationStep describe un paso secuencial de una PVEOperation.
type PVEOperationStep struct {
	ID             string     `json:"ID"`
	Kind           string     `json:"Kind"` // host_config | qemu | lxc
	VMID           int        `json:"VMID,omitempty"`
	Name           string     `json:"Name,omitempty"`
	State          string     `json:"State"` // pending | running | succeeded | failed | canceled | skipped
	JobID          string     `json:"JobID,omitempty"`
	RecvJobID      string     `json:"RecvJobID,omitempty"`
	SessionID      string     `json:"SessionID,omitempty"`
	RestorePointID string     `json:"RestorePointID,omitempty"`
	TargetVMID     int        `json:"TargetVMID,omitempty"`
	Error          string     `json:"Error,omitempty"`
	StartedAt      *time.Time `json:"StartedAt,omitempty"`
	FinishedAt     *time.Time `json:"FinishedAt,omitempty"`
}

// PVEOperation orquesta backup_bundle, restore_bundle o migrate_pve paso a paso.
type PVEOperation struct {
	ID               string             `json:"ID"`
	Kind             string             `json:"Kind"` // backup_bundle | restore_bundle | migrate_pve
	SourceInstanceID string             `json:"SourceInstanceID,omitempty"`
	TargetInstanceID string             `json:"TargetInstanceID,omitempty"`
	StorageTargetID  string             `json:"StorageTargetID,omitempty"`
	BundleID         string             `json:"BundleID,omitempty"`
	State            string             `json:"State"` // pending | running | succeeded | partial | failed | canceled
	ContinueOnError  bool               `json:"ContinueOnError"`
	Options          json.RawMessage    `json:"Options,omitempty"`
	Steps            []PVEOperationStep `json:"Steps"`
	CreatedAt        time.Time          `json:"CreatedAt"`
	UpdatedAt        time.Time          `json:"UpdatedAt"`
	FinishedAt       *time.Time         `json:"FinishedAt,omitempty"`
	CreatedBy        string             `json:"CreatedBy,omitempty"`
}

// VMwareBackupMeta guarda lo propio de un punto de restauración VMware
// (Kind "vmware"): identidad de la VM, tipo de backup y cadena incremental.
type VMwareBackupMeta struct {
	InstanceID     string `json:"InstanceID"`
	VMMoRef        string `json:"VMMoRef"`
	VMInstanceUUID string `json:"VMInstanceUUID,omitempty"`
	VMBiosUUID     string `json:"VMBiosUUID,omitempty"`
	Name           string `json:"Name,omitempty"`
	BackupType     string `json:"BackupType,omitempty"` // full | incremental
	Consistency    string `json:"Consistency,omitempty"`
	// ManifestID: manifest_id del punto (no solo la clave). La protección de
	// cadena compara este id con los parent/base de los descendientes.
	ManifestID string `json:"ManifestID,omitempty"`
	// Cadena incremental (fase 8): secuencia y referencias base/padre.
	Sequence          int    `json:"Sequence,omitempty"`
	BaseManifestID    string `json:"BaseManifestID,omitempty"`
	BaseManifestKey   string `json:"BaseManifestKey,omitempty"`
	ParentManifestID  string `json:"ParentManifestID,omitempty"`
	ParentManifestKey string `json:"ParentManifestKey,omitempty"`
}

// VMwareInventorySnapshot es la caché del inventario de una instancia
// VMware en el plano de control, actualizada cuando un job VMWARE_INVENTORY
// termina bien. La usa el panel para poblar la vista de inventario.
type VMwareInventorySnapshot struct {
	InstanceID  string          `json:"InstanceID"`
	CollectedAt time.Time       `json:"CollectedAt"`
	Type        string          `json:"Type,omitempty"`
	Data        json.RawMessage `json:"Data"` // contracts.VMwareInventory serializado
}

// VMwareInstance es una conexión a ESXi standalone o vCenter registrada para
// inventario y operación desde el panel (proveedor VMware vía govmomi). La
// contraseña viaja cifrada (PasswordEnc, secrets.Box). Las credenciales NO
// viajan en los payloads de job: el agente las solicita vinculadas al job
// activo por GET /agent/jobs/{id}/vmware-credentials.
type VMwareInstance struct {
	ID   string `json:"ID"`
	Name string `json:"Name"`
	// Type: esxi | vcenter. Vacío hasta la primera prueba de conexión.
	Type        string `json:"Type,omitempty"`
	URL         string `json:"URL"`
	Username    string `json:"Username"`
	PasswordEnc string `json:"PasswordEnc"`
	// VerifyTLS: validación del certificado del servidor (true recomendado;
	// CAPEM aporta la CA privada cuando no es de confianza pública).
	VerifyTLS bool   `json:"VerifyTLS"`
	CAPEM     string `json:"CAPEM,omitempty"`
	// AgentID del agente/worker con conectividad hacia este endpoint: el
	// agente NO necesita correr en el hipervisor. Vacío = sin agente.
	AgentID string `json:"AgentID,omitempty"`
	// MaxConcurrentNFC acota transferencias NFC simultáneas por host
	// (hostd admite pocas sesiones NFC). 0 = defecto (2).
	MaxConcurrentNFC int       `json:"MaxConcurrentNFC,omitempty"`
	CreatedAt        time.Time `json:"CreatedAt"`
	UpdatedAt        time.Time `json:"UpdatedAt"`
	// Resultado de la última prueba de conexión (VMWARE_TEST).
	LastVerifiedAt *time.Time `json:"LastVerifiedAt,omitempty"`
	LastCheck      string     `json:"LastCheck,omitempty"`
	LastType       string     `json:"LastType,omitempty"`
	LastVersion    string     `json:"LastVersion,omitempty"`
}

// StorageTarget es un destino de réplica/remoto para los backups del plano
// de control: S3-compatible (MinIO, AWS, Wasabi…), ruta física local/NFS o
// compartida SMB (//servidor/recurso). El secreto viaja cifrado. ObjectLock
// indica que el bucket tiene lock activo (inmutabilidad, docs/15); en
// filesystem no aplica.
type StorageTarget struct {
	ID                  string    `json:"ID"`
	Name                string    `json:"Name"`
	Kind                string    `json:"Kind,omitempty"` // vacío = s3 | filesystem
	Endpoint            string    `json:"Endpoint,omitempty"`
	Bucket              string    `json:"Bucket,omitempty"`
	Prefix              string    `json:"Prefix,omitempty"`
	Path                string    `json:"Path,omitempty"` // ruta física o SMB (//servidor/recurso)
	SMBUser             string    `json:"SMBUser,omitempty"`
	SMBDomain           string    `json:"SMBDomain,omitempty"`
	SMBPasswordEnc      string    `json:"SMBPasswordEnc,omitempty"`
	Region              string    `json:"Region,omitempty"`
	AccessKey           string    `json:"AccessKey,omitempty"`
	SecretKeyEnc        string    `json:"SecretKeyEnc,omitempty"`
	NoTLS               bool      `json:"NoTLS"`
	ObjectLock          bool      `json:"ObjectLock"`
	RetentionDays       int       `json:"RetentionDays"`
	SyncIntervalMinutes int       `json:"SyncIntervalMinutes"`
	Enabled             bool      `json:"Enabled"`
	CreatedAt           time.Time `json:"CreatedAt"`
	// Repositorio Kopia sobre este destino: contraseña cifrada y marca de
	// repos creado (se aprovisiona en el primer uso). RepoAdopted indica que
	// la contraseña la aportó el operador (repo creado por otra instancia):
	// en ese caso nunca se formatea el destino, solo se conecta.
	RepoPasswordEnc  string     `json:"RepoPasswordEnc,omitempty"`
	RepoAdopted      bool       `json:"RepoAdopted,omitempty"`
	RepoReady        bool       `json:"RepoReady,omitempty"`
	LastSyncAt       *time.Time `json:"LastSyncAt,omitempty"`
	LastSyncStatus   string     `json:"LastSyncStatus,omitempty"`
	LastVerifyAt     *time.Time `json:"LastVerifyAt,omitempty"`
	LastVerifyStatus string     `json:"LastVerifyStatus,omitempty"`
}

// KindName devuelve el tipo normalizado del destino: "s3" (por defecto) o
// "filesystem".
func (t *StorageTarget) KindName() string {
	if t != nil && t.Kind == contracts.RepoKindFilesystem {
		return contracts.RepoKindFilesystem
	}
	return contracts.RepoKindS3
}

// IsFilesystem indica si el destino es una ruta física (no S3).
func (t *StorageTarget) IsFilesystem() bool {
	return t != nil && t.Kind == contracts.RepoKindFilesystem
}

// IsSMB indica si el destino filesystem es una compartida SMB.
func (t *StorageTarget) IsSMB() bool {
	if t == nil || !t.IsFilesystem() {
		return false
	}
	return contracts.IsSMBPath(t.Path)
}

// SMBPath descompone la ruta SMB (host, recurso y subdirectorio). Solo
// válido si IsSMB().
func (t *StorageTarget) SMBPath() contracts.SMBPathInfo {
	info, _ := contracts.ParseSMBPath(t.Path)
	return info
}

// RepoPath es la ruta efectiva de datos para destinos filesystem locales:
// la base con el prefijo como subdirectorio (equivale a bucket+prefix en
// S3). En destinos SMB devuelve la ruta cruda (la descomposición SMB hace
// SMBPath).
func (t *StorageTarget) RepoPath() string {
	if t == nil {
		return ""
	}
	if p := strings.Trim(t.Prefix, "/"); p != "" {
		return filepath.Join(t.Path, p)
	}
	return t.Path
}

// SMBRoot es el subdirectorio raíz de objetos dentro del recurso SMB:
// el subdir de la ruta más el prefijo del destino (equivale a bucket+prefix
// en S3). Devuelve la ruta con "/" como separador, sin "/" inicial.
func (t *StorageTarget) SMBRoot() string {
	if t == nil || !t.IsSMB() {
		return ""
	}
	info := t.SMBPath()
	parts := []string{}
	if info.Subdir != "" {
		parts = append(parts, strings.Trim(info.Subdir, "/"))
	}
	if p := strings.Trim(t.Prefix, "/"); p != "" {
		parts = append(parts, p)
	}
	return strings.Join(parts, "/")
}

// DefaultSettings son los valores iniciales.
func DefaultSettings() Settings {
	return Settings{
		EnvironmentName:     "Producción",
		AgentOfflineMinutes: 15,
		AlertMinSeverity:    contracts.SeverityMedium,
		AlertRenotifyHours:  6,
		SMTPPort:            587,
		SMTPStartTLS:        true,
		SessionHours:        12,
	}
}

// Meta son metadatos del estado.
type Meta struct {
	SchemaVersion int       `json:"SchemaVersion"`
	CreatedAt     time.Time `json:"CreatedAt"`
	ConfigVersion int       `json:"ConfigVersion"`
}

// MaxJobEvents es el máximo de eventos que se guardan por job.
const MaxJobEvents = 300

// MaxInventoryHistory es el máximo de versiones de inventario por agente.
const MaxInventoryHistory = 30

// BareMetalToken autoriza una sesión de restauración bare-metal desde la ISO
// de rescate para un punto de recuperación de imagen concreto (un solo canje).
type BareMetalToken struct {
	ID               string     `json:"ID"`
	CodeHash         string     `json:"CodeHash"`
	SessionTokenHash string     `json:"SessionTokenHash,omitempty"`
	RestorePointID   string     `json:"RestorePointID"`
	CreatedBy        string     `json:"CreatedBy,omitempty"`
	CreatedAt        time.Time  `json:"CreatedAt"`
	ExpiresAt        time.Time  `json:"ExpiresAt"`
	UsedAt           *time.Time `json:"UsedAt,omitempty"`
	CompletedAt      *time.Time `json:"CompletedAt,omitempty"`
	RevokedAt        *time.Time `json:"RevokedAt,omitempty"`
}

// State es el documento completo del plano de control.
type State struct {
	Meta              Meta                                `json:"meta"`
	Settings          Settings                            `json:"settings"`
	Tokens            map[string]*EnrollmentToken         `json:"tokens"`
	Agents            map[string]*Agent                   `json:"agents"`
	Plans             map[string]*Plan                    `json:"plans"`
	Assignments       map[string]*Assignment              `json:"assignments"`
	Groups            map[string]*Group                   `json:"groups"`
	Jobs              map[string]*Job                     `json:"jobs"`
	JobEvents         map[string][]contracts.JobEvent     `json:"job_events"`
	RestorePoints     map[string]*RestorePoint            `json:"restore_points"`
	Alerts            map[string]*Alert                   `json:"alerts"`
	Users             map[string]*User                    `json:"users"`
	Sessions          map[string]*Session                 `json:"sessions"`
	APITokens         map[string]*APIToken                `json:"api_tokens"`
	Idempotency       map[string]*IdempotencyRecord       `json:"idempotency"`
	Inventory         map[string][]InventoryRecord        `json:"inventory_history"`
	RepoCreds         map[string]*RepoCredential          `json:"repository_credentials"`
	Schedule          map[string]*ScheduleEntry           `json:"schedule"`
	PVE               map[string]*PVEInstance             `json:"proxmox_instances"`
	PVEBundles        map[string]*PVEBundle               `json:"pve_bundles,omitempty"`
	PVEOperations     map[string]*PVEOperation            `json:"pve_operations,omitempty"`
	PVEHostPlans      map[string]*PVEHostPlan             `json:"pve_host_plans,omitempty"`
	VMware            map[string]*VMwareInstance          `json:"vmware_instances,omitempty"`
	VMwareInventories map[string]*VMwareInventorySnapshot `json:"vmware_inventories,omitempty"`
	VMwarePlans       map[string]*VMwarePlan              `json:"vmware_plans,omitempty"`
	Storage           map[string]*StorageTarget           `json:"storage_targets"`
	TerminalSessions  map[string]*TerminalSession         `json:"terminal_sessions,omitempty"`
	ScreenSessions    map[string]*ScreenSession           `json:"screen_sessions,omitempty"`
	SQLPlans          map[string]*SQLPlan                 `json:"sql_plans,omitempty"`
	SQLCerts          map[string]*SQLCertificate          `json:"sql_certificates,omitempty"`
	SQLInventories    map[string]*SQLInventorySnapshot    `json:"sql_inventories,omitempty"`
	BareMetalTokens   map[string]*BareMetalToken          `json:"baremetal_tokens,omitempty"`
}

// NewState crea un estado vacío.
func NewState(now time.Time) *State {
	s := &State{
		Meta:     Meta{SchemaVersion: SchemaVersion, CreatedAt: now},
		Settings: DefaultSettings(),
	}
	s.ensureMaps()
	return s
}

func (s *State) ensureMaps() {
	if s.Tokens == nil {
		s.Tokens = map[string]*EnrollmentToken{}
	}
	if s.Agents == nil {
		s.Agents = map[string]*Agent{}
	}
	if s.Plans == nil {
		s.Plans = map[string]*Plan{}
	}
	if s.Assignments == nil {
		s.Assignments = map[string]*Assignment{}
	}
	if s.Groups == nil {
		s.Groups = map[string]*Group{}
	}
	if s.Jobs == nil {
		s.Jobs = map[string]*Job{}
	}
	if s.JobEvents == nil {
		s.JobEvents = map[string][]contracts.JobEvent{}
	}
	if s.RestorePoints == nil {
		s.RestorePoints = map[string]*RestorePoint{}
	}
	if s.Alerts == nil {
		s.Alerts = map[string]*Alert{}
	}
	if s.Users == nil {
		s.Users = map[string]*User{}
	}
	if s.Sessions == nil {
		s.Sessions = map[string]*Session{}
	}
	if s.APITokens == nil {
		s.APITokens = map[string]*APIToken{}
	}
	if s.Idempotency == nil {
		s.Idempotency = map[string]*IdempotencyRecord{}
	}
	if s.Inventory == nil {
		s.Inventory = map[string][]InventoryRecord{}
	}
	if s.RepoCreds == nil {
		s.RepoCreds = map[string]*RepoCredential{}
	}
	if s.Schedule == nil {
		s.Schedule = map[string]*ScheduleEntry{}
	}
	if s.PVE == nil {
		s.PVE = map[string]*PVEInstance{}
	}
	if s.PVEBundles == nil {
		s.PVEBundles = map[string]*PVEBundle{}
	}
	if s.PVEOperations == nil {
		s.PVEOperations = map[string]*PVEOperation{}
	}
	if s.PVEHostPlans == nil {
		s.PVEHostPlans = map[string]*PVEHostPlan{}
	}
	if s.VMware == nil {
		s.VMware = map[string]*VMwareInstance{}
	}
	if s.VMwareInventories == nil {
		s.VMwareInventories = map[string]*VMwareInventorySnapshot{}
	}
	if s.VMwarePlans == nil {
		s.VMwarePlans = map[string]*VMwarePlan{}
	}
	if s.Storage == nil {
		s.Storage = map[string]*StorageTarget{}
	}
	if s.TerminalSessions == nil {
		s.TerminalSessions = map[string]*TerminalSession{}
	}
	if s.ScreenSessions == nil {
		s.ScreenSessions = map[string]*ScreenSession{}
	}
	if s.SQLPlans == nil {
		s.SQLPlans = map[string]*SQLPlan{}
	}
	if s.SQLCerts == nil {
		s.SQLCerts = map[string]*SQLCertificate{}
	}
	if s.SQLInventories == nil {
		s.SQLInventories = map[string]*SQLInventorySnapshot{}
	}
	if s.BareMetalTokens == nil {
		s.BareMetalTokens = map[string]*BareMetalToken{}
	}
}

// Normalize expone normalize para los paquetes que sustituyen el estado
// completo en caliente (p. ej. la restauración DR): garantiza que los mapas
// existan y que Meta/Settings queden completos.
func (s *State) Normalize() {
	s.normalize()
}

// normalize completa campos tras cargar estados antiguos.
func (s *State) normalize() {
	s.ensureMaps()
	if s.Meta.SchemaVersion == 0 {
		s.Meta.SchemaVersion = SchemaVersion
	}
	if s.Settings.SessionHours == 0 && s.Settings.AgentOfflineMinutes == 0 {
		s.Settings = DefaultSettings()
	}
	for _, a := range s.Assignments {
		if a.TargetType == "" && a.AgentID != "" {
			a.TargetType = contracts.TargetAgent
			a.TargetID = a.AgentID
		}
		if a.TargetType == contracts.TargetAgent {
			a.AgentID = a.TargetID
		}
	}
	for _, p := range s.Plans {
		if p.UpdatedAt.IsZero() {
			p.UpdatedAt = p.CreatedAt
		}
		if p.Timezone == "" {
			p.Timezone = "UTC"
		}
		if p.Kind == "" {
			p.Kind = "file"
		}
	}
	for _, j := range s.Jobs {
		if j.MaxAttempts == 0 {
			j.MaxAttempts = 3
		}
	}
	for _, g := range s.Groups {
		if g.MemberIDs == nil {
			g.MemberIDs = []string{}
		}
	}
}

// AgentByAPIKeyHash busca un agente por hash de API key.
func (s *State) AgentByAPIKeyHash(hash string) *Agent {
	for _, a := range s.Agents {
		if a.APIKeyHash == hash {
			return a
		}
	}
	return nil
}

// TokenByHash busca un token de enrolamiento por hash.
func (s *State) TokenByHash(hash string) *EnrollmentToken {
	for _, t := range s.Tokens {
		if t.TokenHash == hash {
			return t
		}
	}
	return nil
}

// BareMetalTokenByCodeHash busca un código de rescate bare-metal por su hash.
func (s *State) BareMetalTokenByCodeHash(hash string) *BareMetalToken {
	for _, t := range s.BareMetalTokens {
		if t.CodeHash == hash {
			return t
		}
	}
	return nil
}

// BareMetalTokenBySessionHash busca una sesión activa de rescate bare-metal.
func (s *State) BareMetalTokenBySessionHash(hash string) *BareMetalToken {
	if hash == "" {
		return nil
	}
	for _, t := range s.BareMetalTokens {
		if t.SessionTokenHash == hash {
			return t
		}
	}
	return nil
}

// UserByEmail busca un usuario por email (sin distinguir mayúsculas).
func (s *State) UserByEmail(email string) *User {
	for _, u := range s.Users {
		if equalFold(u.Email, email) {
			return u
		}
	}
	return nil
}

// APITokenByHash busca un token de API.
func (s *State) APITokenByHash(hash string) *APIToken {
	for _, t := range s.APITokens {
		if t.TokenHash == hash {
			return t
		}
	}
	return nil
}

// AlertByKey devuelve la alerta no resuelta con esa clave.
func (s *State) AlertByKey(key string) *Alert {
	for _, a := range s.Alerts {
		if a.Key == key && a.State != contracts.AlertResolved {
			return a
		}
	}
	return nil
}

// AppendJobEvent añade un evento con secuencia creciente y recorta el histórico.
func (s *State) AppendJobEvent(ev contracts.JobEvent) contracts.JobEvent {
	list := s.JobEvents[ev.JobID]
	ev.Seq = 1
	if n := len(list); n > 0 {
		ev.Seq = list[n-1].Seq + 1
	}
	list = append(list, ev)
	if len(list) > MaxJobEvents {
		list = append([]contracts.JobEvent(nil), list[len(list)-MaxJobEvents:]...)
	}
	s.JobEvents[ev.JobID] = list
	return ev
}

// LeaseJobFor entrega al agente el job pendiente más antiguo. Recupera
// primero los leases caducados (quedan como pending; el programador decide
// el reintento). Devuelve nil si no hay trabajo.
func (s *State) LeaseJobFor(agentID string, now time.Time, lease, _ time.Duration) *Job {
	for _, j := range s.Jobs {
		if (j.State == JobLeased || j.State == JobRunning) && j.LeaseUntil != nil && now.After(*j.LeaseUntil) {
			if j.MaxAttempts > 0 && j.Attempts >= j.MaxAttempts {
				continue
			}
			j.State = JobPending
			j.LeaseUntil = nil
			j.UpdatedAt = now
		}
	}
	var best *Job
	for _, j := range s.Jobs {
		if j.AgentID != agentID || j.State != JobPending {
			continue
		}
		if best == nil || j.CreatedAt.Before(best.CreatedAt) {
			best = j
		}
	}
	if best == nil {
		return nil
	}
	until := now.Add(lease)
	best.State = JobLeased
	best.LeaseUntil = &until
	best.UpdatedAt = now
	return best
}

// BumpConfig incrementa la versión de configuración visible para los agentes.
func (s *State) BumpConfig() { s.Meta.ConfigVersion++ }

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return len([]rune(a)) == len([]rune(b)) && toLower(a) == toLower(b)
	}
	return toLower(a) == toLower(b)
}

func toLower(s string) string {
	b := []rune(s)
	for i, r := range b {
		if r >= 'A' && r <= 'Z' {
			b[i] = r + 32
		}
	}
	return string(b)
}

// Store es el contrato de persistencia del plano de control.
type Store interface {
	Ping(ctx context.Context) error
	// View ejecuta fn con el estado en modo lectura. fn no debe modificarlo
	// ni retener punteros tras volver.
	View(ctx context.Context, fn func(*State) error) error
	// Update ejecuta fn en exclusiva y persiste si fn devuelve nil. fn debe
	// validar antes de mutar: si devuelve error no se persiste nada, pero las
	// mutaciones ya hechas en memoria no se deshacen.
	Update(ctx context.Context, fn func(*State) error) error
	// UpdateLazy es como Update pero difiere la escritura a disco (heartbeats).
	UpdateLazy(ctx context.Context, fn func(*State) error) error
	// Audit devuelve el registro de auditoría.
	Audit() *AuditLog
	// Flush fuerza la escritura de cambios diferidos.
	Flush() error
	Close() error
}
