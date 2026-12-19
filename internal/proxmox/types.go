package proxmox

import "time"

// NodeInventory captures the full Proxmox VE node discovery state.
type NodeInventory struct {
	Hostname    string           `json:"hostname"`
	PVEVersion  string           `json:"pve_version,omitempty"`
	ScannedAt   time.Time        `json:"scanned_at"`
	Storages    []StorageInfo    `json:"storages"`
	ZFSDatasets []ZFSDatasetInfo `json:"zfs_datasets,omitempty"`
	LVMVolumes  []LVMVolumeInfo  `json:"lvm_volumes,omitempty"`
	Guests      []GuestInfo      `json:"guests,omitempty"`
	Orphans     []VolumeRef      `json:"orphans,omitempty"`
	Warnings    []string         `json:"warnings,omitempty"`
}

// StorageInfo describes a Proxmox storage definition merged with pvesm status.
type StorageInfo struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"`   // dir, lvmthin, zfspool, lvm, nfs, cifs, pbs, btrfs
	Status     string   `json:"status"` // active, inactive
	Path       string   `json:"path,omitempty"`
	Pool       string   `json:"pool,omitempty"`
	VGName     string   `json:"vgname,omitempty"`
	ThinPool   string   `json:"thinpool,omitempty"`
	Content    []string `json:"content,omitempty"`
	Shared     bool     `json:"shared,omitempty"`
	Disabled   bool     `json:"disabled,omitempty"`
	TotalBytes uint64   `json:"total_bytes"`
	UsedBytes  uint64   `json:"used_bytes"`
	AvailBytes uint64   `json:"avail_bytes"`
}

// ZFSDatasetInfo describes a ZFS dataset or zvol returned by zfs list.
type ZFSDatasetInfo struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"` // filesystem, volume
	Role       string   `json:"role"` // dataset, pve_volume, pool_root
	UsedBytes  uint64   `json:"used_bytes"`
	AvailBytes uint64   `json:"avail_bytes"`
	ReferBytes uint64   `json:"refer_bytes"`
	Mountpoint string   `json:"mountpoint,omitempty"`
	Snapshots  []string `json:"snapshots,omitempty"`
}

// LVMVolumeInfo describes a logical volume returned by lvs.
type LVMVolumeInfo struct {
	LVName      string  `json:"lv_name"`
	VGName      string  `json:"vg_name"`
	SizeBytes   uint64  `json:"size_bytes"`
	PoolLV      string  `json:"pool_lv,omitempty"`
	DataPercent float64 `json:"data_percent,omitempty"`
}

// GuestInfo describes a QEMU VM or LXC container parsed from /etc/pve.
type GuestInfo struct {
	VMID       int            `json:"vmid"`
	Type       string         `json:"type"` // qemu, lxc
	Name       string         `json:"name,omitempty"`
	Status     string         `json:"status,omitempty"` // running, stopped, unknown
	ConfigPath string         `json:"config_path,omitempty"`
	Volumes    []VolumeRef    `json:"volumes,omitempty"`
	BindMounts []BindMountRef `json:"bind_mounts,omitempty"`
}

// VolumeRef describes a disk or subvolume reference in a storage or guest config.
type VolumeRef struct {
	Storage   string `json:"storage"`
	VolID     string `json:"volid"`
	Format    string `json:"format,omitempty"`
	Content   string `json:"content,omitempty"`
	Key       string `json:"key,omitempty"` // rootfs, mp0, scsi0, efidisk0, tpmstate0, unused0
	SizeBytes uint64 `json:"size_bytes"`
	OwnerVMID int    `json:"owner_vmid,omitempty"`
	OwnerType string `json:"owner_type,omitempty"` // qemu, lxc
}

// BindMountRef describes an LXC host bind-mount (mpN: /host/path,mp=/container/path).
type BindMountRef struct {
	Key       string `json:"key"`
	HostPath  string `json:"host_path"`
	GuestPath string `json:"guest_path,omitempty"`
}

// Manifest is the unified backup manifest written to manifest.json.
type Manifest struct {
	SchemaVersion int                  `json:"schema_version"`
	JobID         string               `json:"job_id"`
	Hostname      string               `json:"hostname"`
	PVEVersion    string               `json:"pve_version,omitempty"`
	CreatedAt     time.Time            `json:"created_at"`
	CompletedAt   time.Time            `json:"completed_at"`
	HostConfig    *HostConfigBackup    `json:"host_config,omitempty"`
	Datasets      []DatasetBackupEntry `json:"datasets,omitempty"`
	Volumes       []VolumeBackupEntry  `json:"volumes,omitempty"`
	Dirs          []DirBackupEntry     `json:"dirs,omitempty"`
	Inventory     *NodeInventory       `json:"inventory,omitempty"`
}

// HostConfigBackup records the ProxSave host configuration archive metadata.
type HostConfigBackup struct {
	Engine       string `json:"engine"` // proxsave-embedded | proxsave-external
	Version      string `json:"version,omitempty"`
	ProxmoxType  string `json:"proxmox_type,omitempty"`
	Artifact     string `json:"artifact"`
	SHA256       string `json:"sha256"`
	SizeBytes    int64  `json:"size_bytes"`
	Encrypted    bool   `json:"encrypted"`
	FilesCount   int    `json:"files_count,omitempty"`
	FilesFailed  int    `json:"files_failed,omitempty"`
}

// DatasetBackupEntry records a backed-up ZFS dataset or zvol.
type DatasetBackupEntry struct {
	Dataset      string            `json:"dataset"`
	Type         string            `json:"type"` // filesystem, volume
	Snapshot     string            `json:"snapshot"`
	BaseSnapshot string            `json:"base_snapshot,omitempty"`
	Incremental  bool              `json:"incremental"`
	Artifact     string            `json:"artifact"`
	SHA256       string            `json:"sha256"`
	SizeBytes    int64             `json:"size_bytes"`
	Properties   map[string]string `json:"properties,omitempty"`
}

// VolumeBackupEntry records a backed-up VM/LXC (vzdump or ZFS) or loose LV.
type VolumeBackupEntry struct {
	Kind       string   `json:"kind"` // vzdump_qemu, vzdump_lxc, zfs_guest, lv_raw
	VMID       int      `json:"vmid,omitempty"`
	GuestName  string   `json:"guest_name,omitempty"`
	GuestType  string   `json:"guest_type,omitempty"` // qemu, lxc
	Storage    string   `json:"storage,omitempty"`
	VGName     string   `json:"vg_name,omitempty"`
	LVName     string   `json:"lv_name,omitempty"`
	Mode       string   `json:"mode,omitempty"` // snapshot, stop, zfs_send
	Artifact   string   `json:"artifact"`
	ConfigFile string   `json:"config_file,omitempty"`
	SHA256     string   `json:"sha256"`
	SizeBytes  int64    `json:"size_bytes"`
	Datasets   []string `json:"datasets,omitempty"`
}

// DirBackupEntry records a directory storage archive and file-level hash index.
type DirBackupEntry struct {
	Storage   string          `json:"storage"`
	Path      string          `json:"path"`
	Artifact  string          `json:"artifact,omitempty"`
	IndexFile string          `json:"index_file"`
	SHA256    string          `json:"sha256,omitempty"`
	SizeBytes int64           `json:"size_bytes"`
	Files     []FileHashEntry `json:"files,omitempty"`
}

// FileHashEntry records a single file's metadata and SHA-256 for dir incremental checks.
type FileHashEntry struct {
	RelPath   string `json:"rel_path"`
	SizeBytes int64  `json:"size_bytes"`
	ModTime   int64  `json:"mod_time_unix"`
	SHA256    string `json:"sha256"`
	Unchanged bool   `json:"unchanged,omitempty"`
}

// MoveOptions configures a volume or dataset migration.
type MoveOptions struct {
	Source         string `json:"source"`
	Target         string `json:"target"`
	Remote         string `json:"remote,omitempty"`
	VMID           int    `json:"vmid,omitempty"`
	DiskKey        string `json:"disk_key,omitempty"`
	DryRun         bool   `json:"dry_run"`
	DeleteSource   bool   `json:"delete_source"`
	AllowStop      bool   `json:"allow_stop"`
	SkipSpaceCheck bool   `json:"skip_space_check"`
}

// MovePlan describes the computed execution plan for a move operation.
type MovePlan struct {
	Source                string   `json:"source"`
	Target                string   `json:"target"`
	Remote                string   `json:"remote,omitempty"`
	Method                string   `json:"method"` // zfs_send_recv, zfs_send_ssh, qm_disk_move, pct_move_volume, rsync_stream
	SourceUsedBytes       uint64   `json:"source_used_bytes"`
	RequiredBytes         uint64   `json:"required_bytes"` // source * 1.15
	TargetAvailBytes      uint64   `json:"target_avail_bytes"`
	SourceMountpoint      string   `json:"source_mountpoint,omitempty"`
	InUse                 bool     `json:"in_use"`
	RequiresBriefDowntime bool     `json:"requires_brief_downtime"`
	OwnerVMID             int      `json:"owner_vmid,omitempty"`
	OwnerType             string   `json:"owner_type,omitempty"`
	DiskKey               string   `json:"disk_key,omitempty"`
	Steps                 []string `json:"steps"`
	Warnings              []string `json:"warnings,omitempty"`
}

// MoveResult summarizes the outcome of a move execution (or dry-run).
type MoveResult struct {
	Plan          MovePlan `json:"plan"`
	Executed      bool     `json:"executed"`
	SourceDeleted bool     `json:"source_deleted"`
	Verified      bool     `json:"verified"`
}

// RestoreOptions configures staged disaster recovery restoration.
type RestoreOptions struct {
	ManifestPath  string            `json:"manifest_path"`
	DryRun        bool              `json:"dry_run"`
	SkipNetwork   bool              `json:"skip_network"`
	AgeSecretKey  string            `json:"-"`
	Stages        []string          `json:"stages,omitempty"` // host, datasets, guests, verify
	PoolMap       map[string]string `json:"pool_map,omitempty"`
	StorageMap    map[string]string `json:"storage_map,omitempty"`
	TargetStorage string            `json:"target_storage,omitempty"`
	Force         bool              `json:"force"`
}

// RestoreStageResult captures the outcome of a single restore stage.
type RestoreStageResult struct {
	Stage        string   `json:"stage"`
	Status       string   `json:"status"` // ok, skipped, planned, failed
	Applied      []string `json:"applied,omitempty"`
	Skipped      []string `json:"skipped,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
	RollbackPath string   `json:"rollback_path,omitempty"`
}

// InventoryDiff compares expected manifest state against post-restore Scan().
type InventoryDiff struct {
	MissingDatasets     []string `json:"missing_datasets,omitempty"`
	MountpointMismatch  []string `json:"mountpoint_mismatch,omitempty"`
	MissingGuests       []int    `json:"missing_guests,omitempty"`
	MatchedDatasets     int      `json:"matched_datasets"`
	MatchedGuests       int      `json:"matched_guests"`
}

// RestoreReport summarizes the entire 4-stage DR restore operation.
type RestoreReport struct {
	JobID      string               `json:"job_id"`
	DryRun     bool                 `json:"dry_run"`
	Status     string               `json:"status"` // ok, warnings, mismatch, planned
	Stages     []RestoreStageResult `json:"stages"`
	Validation *InventoryDiff       `json:"validation,omitempty"`
}
