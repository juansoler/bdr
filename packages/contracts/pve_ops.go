// Contratos para backup/restore de configuración de nodos Proxmox VE,
// migración directa de contenedores LXC y operaciones multi-máquina (bundles).
package contracts

import "time"

// PVEHostRestoreLayers selecciona las capas aplicables al restaurar o migrar
// la configuración de un nodo Proxmox VE sobre un destino.
type PVEHostRestoreLayers struct {
	UsersACLs        bool `json:"users_acls"`         // user.cfg, domains.cfg, tfa.cfg, priv/token.cfg
	Firewall         bool `json:"firewall"`           // cluster.fw, nodes/<dst>/host.fw, firewall/<vmid>.fw
	Datacenter       bool `json:"datacenter"`         // datacenter.cfg, notifications.cfg, virtual-guest/*
	RemoteStorages   bool `json:"remote_storages"`    // merge seguro de nfs/cifs/pbs/iscsi + priv/storage/*.pw
	SDN              bool `json:"sdn"`                // sdn/*
	BackupJobs       bool `json:"backup_jobs"`        // jobs.cfg
	StageSystemFiles bool `json:"stage_system_files"` // deposita network/interfaces, fstab, modprobe.d, config.db en staging
}

// DefaultPVEHostRestoreLayers devuelve las capas seguras recomendadas por defecto.
func DefaultPVEHostRestoreLayers() PVEHostRestoreLayers {
	return PVEHostRestoreLayers{
		UsersACLs:        true,
		Firewall:         true,
		Datacenter:       true,
		RemoteStorages:   true,
		SDN:              false,
		BackupJobs:       false,
		StageSystemFiles: true,
	}
}

// PVEStorageSummary resume un storage detectado en el nodo PVE origen.
type PVEStorageSummary struct {
	Storage string `json:"storage"`
	Type    string `json:"type"`
	Content string `json:"content,omitempty"`
	Shared  bool   `json:"shared,omitempty"`
}

// PVENetworkBridge describe un puente de red (vmbr*) de un nodo PVE.
type PVENetworkBridge struct {
	Name     string `json:"name"`
	CIDR     string `json:"cidr,omitempty"`
	Ports    string `json:"ports,omitempty"`
	Active   bool   `json:"active"`
	Comments string `json:"comments,omitempty"`
}

// BackupPVEHostJobPayload es el payload de BACKUP_PVE_HOST.
type BackupPVEHostJobPayload struct {
	InstanceID      string   `json:"instance_id"`
	Node            string   `json:"node,omitempty"`
	StorageTargetID string   `json:"storage_target_id"`
	RetentionDays   int      `json:"retention_days,omitempty"`
	IncludeSecrets  bool     `json:"include_secrets,omitempty"`
	CustomPaths     []string `json:"custom_paths,omitempty"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty"`
	AgePublicKey    string   `json:"age_public_key,omitempty"`
	LocalCopyPath   string   `json:"local_copy_path,omitempty"`
	ResumePrefix    string   `json:"resume_prefix,omitempty"`
}

// PVEHostBackupResult es el resultado de BACKUP_PVE_HOST.
type PVEHostBackupResult struct {
	ManifestID     string              `json:"manifest_id"`
	ManifestKey    string              `json:"manifest_key"`
	ManifestSHA256 string              `json:"manifest_sha256,omitempty"`
	ArchiveSHA256  string              `json:"archive_sha256"`
	Node           string              `json:"node"`
	Engine         string              `json:"engine,omitempty"`
	ProxmoxType    string              `json:"proxmox_type,omitempty"`
	Encrypted      bool                `json:"encrypted,omitempty"`
	LocalCopyPath  string              `json:"local_copy_path,omitempty"`
	PVEVersion     string              `json:"pve_version,omitempty"`
	ClusterName    string              `json:"cluster_name,omitempty"`
	Bridges        []string            `json:"bridges,omitempty"`
	Storages       []PVEStorageSummary `json:"storages,omitempty"`
	FilesCount     int                 `json:"files_count"`
	BytesTotal     int64               `json:"bytes_total"`
	DurationMS     int64               `json:"duration_ms"`
}

// RestorePVEHostJobPayload es el payload de RESTORE_PVE_HOST.
type RestorePVEHostJobPayload struct {
	InstanceID      string               `json:"instance_id"`
	Node            string               `json:"node,omitempty"`
	ManifestKey     string               `json:"manifest_key"`
	StorageTargetID string               `json:"storage_target_id"`
	Layers          PVEHostRestoreLayers `json:"layers"`
	VMIDMap         map[int]int          `json:"vmid_map,omitempty"`
	AgeSecretKey    string               `json:"age_secret_key,omitempty"`
	DryRun          bool                 `json:"dry_run,omitempty"`
	OperationID     string               `json:"operation_id,omitempty"`
}

// PVEHostRestoreResult es el resultado de RESTORE_PVE_HOST y MIGRATE_PVE_HOST_RECV.
type PVEHostRestoreResult struct {
	Node                 string   `json:"node"`
	AppliedFiles         []string `json:"applied_files,omitempty"`
	SkippedFiles         []string `json:"skipped_files,omitempty"`
	MergedStorages       []string `json:"merged_storages,omitempty"`
	SkippedLocalStorages []string `json:"skipped_local_storages,omitempty"`
	StagedDir            string   `json:"staged_dir,omitempty"`
	RollbackArchive      string   `json:"rollback_archive,omitempty"`
	Warnings             []string `json:"warnings,omitempty"`
	DryRun               bool     `json:"dry_run,omitempty"`
	DurationMS           int64    `json:"duration_ms"`
}

// MigratePVEHostSendJobPayload es el payload de MIGRATE_PVE_HOST_SEND.
type MigratePVEHostSendJobPayload struct {
	InstanceID     string                        `json:"instance_id"`
	Node           string                        `json:"node,omitempty"`
	SessionID      string                        `json:"session_id"`
	IncludeSecrets bool                          `json:"include_secrets,omitempty"`
	LocalRecv      *MigratePVEHostRecvJobPayload `json:"local_recv,omitempty"`
}

// MigratePVEHostRecvJobPayload es el payload de MIGRATE_PVE_HOST_RECV.
type MigratePVEHostRecvJobPayload struct {
	InstanceID  string               `json:"instance_id"`
	Node        string               `json:"node,omitempty"`
	SessionID   string               `json:"session_id"`
	SourceJobID string               `json:"source_job_id"`
	Layers      PVEHostRestoreLayers `json:"layers"`
	DryRun      bool                 `json:"dry_run,omitempty"`
	OperationID string               `json:"operation_id,omitempty"`
}

// MigrateLXCSendJobPayload es el payload de MIGRATE_LXC_SEND.
type MigrateLXCSendJobPayload struct {
	InstanceID      string                   `json:"instance_id"`
	Node            string                   `json:"node,omitempty"`
	VMID            int                      `json:"vmid"`
	Name            string                   `json:"name,omitempty"`
	ConsistencyMode string                   `json:"consistency_mode,omitempty"` // "shutdown" | "snapshot"
	SessionID       string                   `json:"session_id"`
	LocalRecv       *MigrateLXCRecvJobPayload `json:"local_recv,omitempty"`
}

// MigrateLXCRecvJobPayload es el payload de MIGRATE_LXC_RECV.
type MigrateLXCRecvJobPayload struct {
	InstanceID    string            `json:"instance_id"`
	TargetStorage string            `json:"target_storage"`
	StorageMap    map[string]string `json:"storage_map,omitempty"`
	BridgeMap     map[string]string `json:"bridge_map,omitempty"`
	TargetVMID    int               `json:"target_vmid,omitempty"`
	VMIDPolicy    string            `json:"vmid_policy,omitempty"` // preserve_or_auto | preserve_or_fail | auto
	TargetName    string            `json:"target_name,omitempty"`
	NetLinkDown   *bool             `json:"net_link_down,omitempty"`
	StartAfter    bool              `json:"start_after,omitempty"`
	Verify        *bool             `json:"verify,omitempty"`
	SessionID     string            `json:"session_id"`
	SourceJobID   string            `json:"source_job_id"`
}

// MigrateLXCSendJobResult es el resultado de MIGRATE_LXC_SEND.
type MigrateLXCSendJobResult struct {
	SessionID     string  `json:"session_id"`
	Mode          string  `json:"mode"`
	ArchiveSHA256 string  `json:"archive_sha256"`
	BytesSentRaw  int64   `json:"bytes_sent_raw"`
	BytesSentWire int64   `json:"bytes_sent_wire,omitempty"`
	DurationSec   float64 `json:"duration_sec"`
}

// MigrateLXCRecvJobResult es el resultado de MIGRATE_LXC_RECV.
type MigrateLXCRecvJobResult struct {
	SessionID     string  `json:"session_id"`
	TargetVMID    int     `json:"target_vmid"`
	TargetName    string  `json:"target_name"`
	TargetStorage string  `json:"target_storage"`
	Verified      bool    `json:"verified"`
	DurationSec   float64 `json:"duration_sec"`
}

// --- API de Bundles y Operaciones PVE multi-máquina ---

// PVEBackupBundleRequest solicita un backup completo o selectivo de un nodo PVE.
type PVEBackupBundleRequest struct {
	StorageTargetID   string `json:"storage_target_id"`
	IncludeHostConfig bool   `json:"include_host_config"`
	IncludeSecrets    bool   `json:"include_secrets"`
	AllGuests         bool   `json:"all_guests"`
	VMIDs             []int  `json:"vmids,omitempty"`
	ConsistencyMode   string `json:"consistency_mode,omitempty"` // "snapshot" | "shutdown"
	ContinueOnError   *bool  `json:"continue_on_error,omitempty"`
}

// PVERestoreBundleRequest solicita restaurar un PVEBundle en un PVE (mismo o nuevo vacío).
type PVERestoreBundleRequest struct {
	TargetInstanceID  string               `json:"target_instance_id"`
	RestoreHostConfig bool                 `json:"restore_host_config"`
	HostLayers        PVEHostRestoreLayers `json:"host_layers"`
	AllGuests         bool                 `json:"all_guests"`
	VMIDs             []int                `json:"vmids,omitempty"`
	TargetStorage     string               `json:"target_storage,omitempty"`
	StorageMap        map[string]string    `json:"storage_map,omitempty"`
	BridgeMap         map[string]string    `json:"bridge_map,omitempty"`
	VMIDPolicy        string               `json:"vmid_policy,omitempty"` // preserve_or_auto | preserve_or_fail | auto
	StartAfter        bool                 `json:"start_after,omitempty"`
	NetLinkDown       bool                 `json:"net_link_down,omitempty"`
	Verify            *bool                `json:"verify,omitempty"`
	ContinueOnError   *bool                `json:"continue_on_error,omitempty"`
	DryRunHost        bool                 `json:"dry_run_host,omitempty"`
}

// PVEMigrateHostRequest solicita migrar un PVE (host config + selección de guests) a otro PVE.
type PVEMigrateHostRequest struct {
	TargetInstanceID  string               `json:"target_instance_id"`
	IncludeHostConfig bool                 `json:"include_host_config"`
	IncludeSecrets    bool                 `json:"include_secrets"`
	HostLayers        PVEHostRestoreLayers `json:"host_layers"`
	AllGuests         bool                 `json:"all_guests"`
	VMIDs             []int                `json:"vmids,omitempty"`
	ConsistencyMode   string               `json:"consistency_mode,omitempty"` // "shutdown" | "snapshot"
	TargetStorage     string               `json:"target_storage"`
	StorageMap        map[string]string    `json:"storage_map,omitempty"`
	BridgeMap         map[string]string    `json:"bridge_map,omitempty"`
	VMIDPolicy        string               `json:"vmid_policy,omitempty"` // preserve_or_auto | preserve_or_fail | auto
	StartAfter        bool                 `json:"start_after,omitempty"`
	NetLinkDown       bool                 `json:"net_link_down,omitempty"`
	ContinueOnError   *bool                `json:"continue_on_error,omitempty"`
}

// PVEBundleGuestView representa una VM o LXC dentro de un PVEBundle.
type PVEBundleGuestView struct {
	VMID           int      `json:"vmid"`
	Name           string   `json:"name"`
	Type           string   `json:"type"` // "qemu" | "lxc"
	Node           string   `json:"node,omitempty"`
	RestorePointID string   `json:"restore_point_id,omitempty"`
	SizeBytes      int64    `json:"size_bytes,omitempty"`
	Status         string   `json:"status"` // pending | succeeded | failed
	Error          string   `json:"error,omitempty"`
	SourceStorages []string `json:"source_storages,omitempty"`
	SourceBridges  []string `json:"source_bridges,omitempty"`
}

// PVEBundleView es la vista API de un backup completo/selectivo de PVE.
type PVEBundleView struct {
	ID                 string               `json:"id"`
	InstanceID         string               `json:"instance_id"`
	InstanceName       string               `json:"instance_name,omitempty"`
	Node               string               `json:"node,omitempty"`
	StorageTargetID    string               `json:"storage_target_id"`
	OperationID        string               `json:"operation_id,omitempty"`
	Status             string               `json:"status"` // running | complete | partial | failed
	HostRestorePointID string               `json:"host_restore_point_id,omitempty"`
	PVEVersion         string               `json:"pve_version,omitempty"`
	SourceBridges      []string             `json:"source_bridges,omitempty"`
	SourceStorages     []PVEStorageSummary  `json:"source_storages,omitempty"`
	Guests             []PVEBundleGuestView `json:"guests"`
	TotalBytes         int64                `json:"total_bytes"`
	CreatedAt          time.Time            `json:"created_at"`
	CreatedBy          string               `json:"created_by,omitempty"`
}

// PVEBundleList es la respuesta de listado de bundles.
type PVEBundleList struct {
	Items []PVEBundleView `json:"items"`
}

// PVEOperationStepView describe un paso individual dentro de una PVEOperation.
type PVEOperationStepView struct {
	ID             string     `json:"id"`
	Kind           string     `json:"kind"` // host_config | qemu | lxc
	VMID           int        `json:"vmid,omitempty"`
	Name           string     `json:"name,omitempty"`
	State          string     `json:"state"` // pending | running | succeeded | failed | canceled | skipped
	JobID          string     `json:"job_id,omitempty"`
	RecvJobID      string     `json:"recv_job_id,omitempty"`
	SessionID      string     `json:"session_id,omitempty"`
	RestorePointID string     `json:"restore_point_id,omitempty"`
	TargetVMID     int        `json:"target_vmid,omitempty"`
	Error          string     `json:"error,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

// PVEOperationView es la vista API de una operación orquestada PVE.
type PVEOperationView struct {
	ID               string                 `json:"id"`
	Kind             string                 `json:"kind"` // backup_bundle | restore_bundle | migrate_pve
	SourceInstanceID string                 `json:"source_instance_id,omitempty"`
	TargetInstanceID string                 `json:"target_instance_id,omitempty"`
	StorageTargetID  string                 `json:"storage_target_id,omitempty"`
	BundleID         string                 `json:"bundle_id,omitempty"`
	State            string                 `json:"state"` // pending | running | succeeded | partial | failed | canceled
	ContinueOnError  bool                   `json:"continue_on_error"`
	Steps            []PVEOperationStepView `json:"steps"`
	CompletedSteps   int                    `json:"completed_steps"`
	TotalSteps       int                    `json:"total_steps"`
	CreatedAt        time.Time              `json:"created_at"`
	UpdatedAt        time.Time              `json:"updated_at"`
	FinishedAt       *time.Time             `json:"finished_at,omitempty"`
	CreatedBy        string                 `json:"created_by,omitempty"`
}

// PVEOperationList es la respuesta de listado de operaciones PVE.
type PVEOperationList struct {
	Items []PVEOperationView `json:"items"`
}

// --- API de Backup/Restore de Host Proxmox (ProxSave embebido) y Planes Cron ---

// PVEHostBackupRequest solicita un backup de configuración del host Proxmox (ProxSave).
type PVEHostBackupRequest struct {
	StorageTargetID string   `json:"storage_target_id"`
	RetentionDays   int      `json:"retention_days,omitempty"`
	IncludeSecrets  bool     `json:"include_secrets,omitempty"`
	CustomPaths     []string `json:"custom_paths,omitempty"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty"`
	AgePublicKey    string   `json:"age_public_key,omitempty"`
	LocalCopyPath   string   `json:"local_copy_path,omitempty"`
}

// PVEHostRestoreRequest solicita restaurar un punto de configuración del host Proxmox en modo SAFE.
type PVEHostRestoreRequest struct {
	TargetInstanceID string               `json:"target_instance_id"`
	RestorePointID   string               `json:"restore_point_id"`
	Layers           PVEHostRestoreLayers `json:"layers"`
	AgeSecretKey     string               `json:"age_secret_key,omitempty"`
	DryRun           bool                 `json:"dry_run,omitempty"`
}

// PVEHostPlanRequest crea o actualiza un plan programado de backup de host Proxmox.
type PVEHostPlanRequest struct {
	Name            string   `json:"name"`
	InstanceID      string   `json:"instance_id"`
	StorageTargetID string   `json:"storage_target_id"`
	ScheduleCron    string   `json:"schedule_cron"`
	RetentionDays   int      `json:"retention_days,omitempty"`
	IncludeSecrets  bool     `json:"include_secrets,omitempty"`
	CustomPaths     []string `json:"custom_paths,omitempty"`
	ExcludePatterns []string `json:"exclude_patterns,omitempty"`
	AgePublicKey    string   `json:"age_public_key,omitempty"`
	LocalCopyPath   string   `json:"local_copy_path,omitempty"`
	Enabled         bool     `json:"enabled"`
}

// PVEHostPlanView es la vista API de un plan programado de backup de host Proxmox.
type PVEHostPlanView struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	InstanceID      string     `json:"instance_id"`
	InstanceName    string     `json:"instance_name,omitempty"`
	StorageTargetID string     `json:"storage_target_id"`
	ScheduleCron    string     `json:"schedule_cron"`
	RetentionDays   int        `json:"retention_days"`
	IncludeSecrets  bool       `json:"include_secrets"`
	CustomPaths     []string   `json:"custom_paths,omitempty"`
	ExcludePatterns []string   `json:"exclude_patterns,omitempty"`
	AgePublicKey    string     `json:"age_public_key,omitempty"`
	LocalCopyPath   string     `json:"local_copy_path,omitempty"`
	Enabled         bool       `json:"enabled"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	LastJobID       string     `json:"last_job_id,omitempty"`
	LastJobState    string     `json:"last_job_state,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// PVEHostPlanList es la respuesta de listado de planes de host Proxmox.
type PVEHostPlanList struct {
	Items []PVEHostPlanView `json:"items"`
}
