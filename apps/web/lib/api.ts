// Tipos alineados con packages/contracts (contracts.go y admin.go).
// Los campos opcionales reflejan los `omitempty` de Go: pueden ausentarse en JSON.
//
// El panel se sirve embebido en el binario del servidor (mismo origen), de
// modo que BASE es cadena vacía en producción. En desarrollo, con el panel
// en :3000 y el control en :8080, se fija NEXT_PUBLIC_API_BASE=http://127.0.0.1:8080.
import { CSRF_STORAGE_KEY } from "@/lib/auth";

export const API_BASE = (process.env.NEXT_PUBLIC_API_BASE || "").replace(/\/+$/, "");

export type AgentStatus = "online" | "offline" | "pending" | "revoked";

export type JobState =
  | "pending"
  | "leased"
  | "running"
  | "succeeded"
  | "failed"
  | "canceled"
  | "expired";

export type VerifyState =
  | "unverified"
  | "running"
  | "structural_ok"
  | "content_ok"
  | "bit_exact_ok"
  | "failed";

export type AlertSeverity = "critical" | "high" | "medium" | "low";
export type AlertState = "open" | "acknowledged" | "resolved";

export type TargetType = "agent" | "group";

// --- Inventario (contracts.Inventory) ---

export interface Disk {
  name: string;
  mountpoint: string;
  fs_type?: string;
  total_bytes: number;
  free_bytes: number;
}

export interface BlockDevice {
  name: string;
  type: string; // disk | part | lvm | crypt | raid | rom
  size_bytes: number;
  model?: string;
  serial?: string;
  fs_type?: string;
  mountpoint?: string;
  uuid?: string;
  partition_table?: string;
  removable?: boolean;
  children?: BlockDevice[];
}

export interface NetInterface {
  name: string;
  mac?: string;
  addresses?: string[];
  up: boolean;
}

export interface Firmware {
  mode?: string; // uefi | bios
  secure_boot?: boolean | null;
  tpm?: boolean | null;
  tpm_version?: string;
}

export interface EncryptedVolume {
  volume: string;
  kind: string; // bitlocker | luks
  protection?: string;
  locked?: boolean;
}

export interface Inventory {
  collected_at: string;
  hostname: string;
  os_family: string;
  os_version: string;
  arch: string;
  cpu_cores: number;
  ram_mb: number;
  agent_version: string;
  disks?: Disk[];
  block_devices?: BlockDevice[];
  network?: NetInterface[];
  firmware?: Firmware | null;
  encrypted_volumes?: EncryptedVolume[];
  extra?: Record<string, unknown>;
}

// --- Agentes ---

export interface GroupRef {
  id: string;
  name: string;
}

export interface Agent {
  id: string;
  hostname: string;
  os_family: string;
  os_version: string;
  arch: string;
  agent_version: string;
  status: AgentStatus;
  reported_state?: string;
  current_job_id?: string;
  last_seen_at?: string;
  enrolled_at: string;
  revoked_at?: string;
  revoked_reason?: string;
  inventory?: Inventory;
  groups: GroupRef[];
  cert_expires_at?: string;
  repository_username?: string;
  last_backup_at?: string;
  last_backup_state?: string;
  next_backup_at?: string;
  upgrade_requested_at?: string;
}

export interface AgentList {
  items: Agent[];
}

export interface AgentDetail {
  agent: Agent;
  effective_plans: EffectivePlan[];
  recent_jobs: Job[];
  restore_points: RestorePoint[];
  open_alerts: Alert[];
}

// --- Grupos (admin.GroupView) ---

export interface Group {
  id: string;
  name: string;
  description?: string;
  parent_id?: string;
  member_ids: string[];
  plan_ids: string[];
  created_at: string;
  updated_at: string;
}

export interface GroupList {
  items: Group[];
}

// --- Planes (contracts.PlanView) ---

export interface Retention {
  keep_latest: number;
  keep_hourly: number;
  keep_daily: number;
  keep_weekly: number;
  keep_monthly: number;
  keep_annual: number;
}

export interface TimeWindow {
  start: string; // "HH:MM"
  end: string; // "HH:MM"; si end < start cruza la medianoche
}

export interface Assignment {
  id: string;
  plan_id: string;
  target_type: TargetType;
  target_id: string;
  target_name?: string;
  agent_id?: string;
  enabled: boolean;
  created_at: string;
}

export interface AssignmentList {
  items: Assignment[];
}

export interface Plan {
  id: string;
  name: string;
  description?: string;
  kind: string;
  paths?: string[]; // null en planes de imagen (equipo completo)
  excludes?: string[];
  disks?: number[]; // planes de imagen: índices a capturar; vacío = todos los discos fijos
  enabled: boolean;
  schedule?: string; // cron de 5 campos; vacío = solo manual
  timezone: string;
  window?: TimeWindow | null;
  retention: Retention;
  rpo_hours?: number;
  storage_target_id?: string; // destino propio; vacío = repo central
  created_at: string;
  updated_at: string;
  assignments?: Assignment[];
  next_runs?: string[];
}

export interface PlanList {
  items: Plan[];
}

export interface PlanValidation {
  valid: boolean;
  errors: string[];
  warnings: string[];
  next_runs: string[];
}

export interface EffectivePlan {
  plan: Plan;
  via: TargetType;
  assignment_id: string;
  group_id?: string;
  group_name?: string;
  shadowed?: string[];
  next_run_at?: string;
  last_run_at?: string;
}

export interface EffectivePlanList {
  items: EffectivePlan[];
}

// --- Jobs (contracts.JobView) ---

export interface SnapshotSummary {
  path: string;
  id: string;
  root_object_id?: string;
  source_host?: string;
  source_user?: string;
  start_time?: string;
  end_time?: string;
  size_bytes: number;
  files: number;
  dirs: number;
  error_count: number;
  excluded_files?: number;
  excluded_dirs?: number;
}

export interface RestoredItem {
  item: string;
  destination: string;
  files: number;
  dirs: number;
  bytes: number;
  verified?: boolean;
  verified_files?: number;
  verified_bytes?: number;
  root_sha256?: string;
}

// contracts.Result es json.RawMessage: puede ser BackupJobResult o RestoreJobResult.
export interface JobResult {
  snapshots?: SnapshotSummary[];
  bytes_total?: number;
  duration_ms?: number;
  kopia_version?: string;
  retention_note?: string;
  restored?: RestoredItem[];
  verified?: boolean;
  manifest_sha256?: string;
  // Fallo de backup (0.16.33+): prefijo del destino con objetos a medias.
  dest_prefix?: string;
  cleaned?: boolean;
}

export interface Job {
  id: string;
  type: string;
  state: JobState;
  agent_id: string;
  plan_id?: string;
  restore_point_id?: string;
  trigger?: string; // manual | schedule | retry | api
  progress: number;
  message?: string;
  bytes_done?: number;
  bytes_total?: number;
  payload?: Record<string, unknown>;
  result?: JobResult;
  error_code?: string;
  error_message?: string;
  attempts: number;
  max_attempts: number;
  retry_of?: string;
  created_by?: string;
  created_at: string;
  updated_at: string;
  started_at?: string;
  finished_at?: string;
  lease_until?: string;
  cancel_requested_at?: string;
}

export interface JobList {
  items: Job[];
  next_cursor?: string;
}

export interface JobEvent {
  seq: number;
  job_id: string;
  at: string;
  kind: "state" | "progress" | "log";
  state?: string;
  percent?: number;
  level?: string;
  message?: string;
}

export interface JobEventList {
  items: JobEvent[];
}

// --- Puntos de recuperación (admin.RestorePointView) ---

export interface RestorePoint {
  id: string;
  agent_id: string;
  hostname?: string;
  plan_id?: string;
  plan_name?: string;
  job_id: string;
  kind: string; // file
  snapshot_id: string;
  root_object_id?: string;
  target_id?: string;
  source_path: string;
  source_host?: string;
  source_user?: string;
  created_at: string;
  start_time: string;
  end_time: string;
  size_bytes: number;
  files: number;
  dirs: number;
  error_count: number;
  consistency: string; // crash_consistent | app_consistent | filesystem_consistent | cold_stopped | cold_shutdown | quiesced | live_unquiesced
  encrypted: boolean;
  destination: string;
  verify_state: VerifyState;
  verified_at?: string;
  verify_detail?: string;
  expired_at?: string;
  browsable: boolean;
  verifiable?: boolean;
  root_sha256?: string;
  manifest_object_id?: string;
  vmware?: RestorePointVMwareView;
}

export interface RestorePointList {
  items: RestorePoint[];
  next_cursor?: string;
}

export interface FileEntry {
  name: string;
  path: string; // relativa a la raíz del snapshot, separador "/"
  type: "file" | "dir" | "symlink" | "other" | string;
  size: number;
  mtime: string;
  mode?: string;
  files?: number;
}

export interface FileListing {
  restore_point_id: string;
  path: string;
  entries: FileEntry[];
}

export interface FileSearchResult {
  restore_point_id: string;
  path: string;
  query: string;
  truncated: boolean;
  items: FileEntry[];
}

export interface RestoreResponse {
  restore_id: string;
  job_id: string;
  state: string;
}

export interface BareMetalTokenResponse {
  id: string;
  code: string;
  server_url: string;
  restore_point_id: string;
  source_host?: string;
  expires_at: string;
}

export interface RescueISOInfo {
  version: string;
  arch: string;
  filename: string;
  download_url: string;
  source: "local" | "github_release" | string;
  sha256?: string;
  size_bytes?: number;
}

// --- Alertas (admin.AlertView) ---

export interface Alert {
  id: string;
  key: string;
  kind: string;
  severity: AlertSeverity | string;
  state: AlertState | string;
  title: string;
  detail?: string;
  agent_id?: string;
  plan_id?: string;
  job_id?: string;
  count: number;
  first_at: string;
  last_at: string;
  ack_by?: string;
  ack_at?: string;
  resolved_by?: string;
  resolved_at?: string;
  notified_at?: string;
}

export interface AlertList {
  items: Alert[];
}

// --- Usuarios (contracts.UserView / UserList) ---

export interface UserView {
  id: string;
  email: string;
  name: string;
  role: string; // admin | operator | viewer
  totp_enabled: boolean;
  disabled: boolean;
  created_at: string;
  last_login_at?: string | null;
}

export interface UserList {
  items: UserView[];
}

// --- Resumen (admin.Summary) ---

export interface Ratio {
  succeeded: number;
  failed: number;
  percent: number; // 0–100; -1 si no hay datos
}

export interface UpcomingRun {
  at: string;
  plan_id: string;
  plan_name: string;
  agent_id: string;
  hostname: string;
}

export interface DayCount {
  day: string; // YYYY-MM-DD
  succeeded: number;
  failed: number;
}

export interface Summary {
  generated_at: string;
  agents_total: number;
  agents_online: number;
  agents_protected: number;
  agents_revoked: number;
  plans_total: number;
  jobs_active: number;
  success_24h: Ratio;
  success_7d: Ratio;
  restore_points: number;
  logical_bytes: number;
  stored_bytes?: number;
  bytes_read_24h: number;
  upcoming: UpcomingRun[];
  alerts_open: Record<string, number> | null;
  recent_restores: Job[];
  backups_per_day: DayCount[];
  repository_status: string; // ok | limited | error | unknown | unconfigured
  last_scheduler_tick?: string;
}

// --- Repositorios (admin.RepositoryView) ---

export interface Repository {
  id: string;
  name: string;
  kind: string; // server | filesystem
  url?: string;
  path?: string;
  fingerprint?: string;
  server_side: boolean;
  destination: string;
  status: string; // ok | error | unknown | unconfigured
  status_detail?: string;
  checked_at?: string;
  snapshot_count: number;
  logical_bytes: number;
  stored_bytes?: number;
  agents_with_creds: number;
}

export interface RepositoryList {
  items: Repository[];
}

// --- Enrolamiento ---

export interface EnrollmentToken {
  id: string;
  token: string;
  expires_at: string;
  server_url?: string;
  agent_url?: string;
  server_fingerprint?: string;
}

export interface EnrollmentTokenView {
  id: string;
  created_at: string;
  expires_at: string;
  used_at?: string;
  used_by_agent_id?: string;
  expected_hostname?: string;
  agent_id?: string;
  expired: boolean;
  revoked_at?: string;
  group_id?: string;
  plan_id?: string;
  note?: string;
  created_by?: string;
}

// Token de reconexión (reenlaza un agente existente sin crear uno nuevo).
export interface ReconnectToken {
  id: string;
  token: string;
  expires_at: string;
  agent_id: string;
  hostname: string;
  os: string;
  arch: string;
  installer_url?: string;
  installer_path?: string;
  one_liner?: string;
}

export interface EnrollmentTokenList {
  items: EnrollmentTokenView[];
}

// --- Tokens de API (admin.APITokenView) ---

export interface APIToken {
  id: string;
  name: string;
  role: string;
  prefix: string;
  owner_user_id?: string;
  created_at: string;
  created_by?: string;
  expires_at?: string;
  last_used_at?: string;
  revoked_at?: string;
}

export interface APITokenCreated extends APIToken {
  token: string;
}

export interface APITokenList {
  items: APIToken[];
}

// --- Inventario histórico ---

export interface InventoryRecord {
  hash: string;
  collected_at: string;
  inventory: Inventory;
}

export interface InventoryHistory {
  items: InventoryRecord[];
}

export interface Health {
  status: string;
  version: string;
}

// --- Actualizaciones (modo notificación) ---

export interface UpdateStatus {
  check_enabled: boolean;
  current: string;
  latest?: string;
  channel?: string;
  notes_url?: string;
  update_available: boolean;
  checked_at?: string;
  last_error?: string;
  platform?: string;
}

export interface UpdateInstallResponse {
  restarting: boolean;
  version: string;
  message?: string;
}

// --- Copia de seguridad / restauración de configuración (migración) ---

export interface ConfigBackupSettings {
  environment_name: string;
  agent_offline_minutes: number;
  alert_min_severity: string;
  alert_renotify_hours: number;
  webhook_configured: boolean;
  smtp_host: string;
  smtp_port: number;
  smtp_username: string;
  smtp_configured: boolean;
  smtp_from: string;
  smtp_to: string[];
  smtp_starttls: boolean;
  session_hours: number;
}

export interface ConfigBackupAgent {
  id: string;
  hostname: string;
  os_family: string;
  os_version: string;
  arch: string;
  agent_version: string;
  enrolled_at: string;
  last_seen_at?: string;
  revoked_at?: string;
  revoked_reason?: string;
  upgrade_requested_at?: string;
}

export interface ConfigBackupPlan {
  id: string;
  name: string;
  description?: string;
  kind: string;
  paths?: string[];
  excludes?: string[];
  disks?: number[];
  enabled: boolean;
  schedule?: string;
  timezone?: string;
  window?: TimeWindow | null;
  retention: Retention;
  rpo_hours?: number;
  storage_target_id?: string;
}

export interface ConfigBackupAssignment {
  id: string;
  plan_id: string;
  target_type: TargetType;
  target_id: string;
  agent_id?: string;
  enabled: boolean;
}

export interface ConfigBackupGroup {
  id: string;
  name: string;
  description?: string;
  parent_id?: string;
  member_ids: string[];
}

export interface ConfigBackupStorage {
  id: string;
  name: string;
  kind: "s3" | "filesystem";
  endpoint?: string;
  bucket?: string;
  prefix?: string;
  region?: string;
  path?: string;
  smb?: boolean;
  smb_user?: string;
  smb_domain?: string;
  access_key?: string;
  no_tls: boolean;
  object_lock: boolean;
  retention_days: number;
  sync_interval_minutes: number;
  enabled: boolean;
}

export interface ConfigBackupRepoCredential {
  agent_id: string;
  username: string;
  hostname: string;
  version: number;
  rotated_at?: string;
}

export interface ConfigBackupSQLPlan {
  id: string;
  agent_id: string;
  server: string;
  instance?: string;
  database: string;
  type: string;
  schedule: string;
  timezone?: string;
  storage_target_id: string;
  retention_days?: number;
  verify?: boolean;
  enabled: boolean;
  verify_cron?: string;
}

export interface ConfigBackupSQLCert {
  name: string;
  server: string;
  instance?: string;
  target_id?: string;
  cert_uri?: string;
  pvk_uri?: string;
  last_backup_at?: string;
  created_at?: string;
}

export interface ConfigBackupSQLInventory {
  agent_id: string;
  server: string;
  instance?: string;
  items?: unknown[];
  updated_at?: string;
}

// ConfigBackup es el documento de exportación/restauración de la
// configuración del plano (formato v1, para migración de servidor).
export interface ConfigBackup {
  schema_version: number;
  exported_at: string;
  settings: ConfigBackupSettings;
  agents: ConfigBackupAgent[];
  plans: ConfigBackupPlan[];
  assignments: ConfigBackupAssignment[];
  groups: ConfigBackupGroup[];
  storage: ConfigBackupStorage[];
  repo_credentials: ConfigBackupRepoCredential[];
  sql_plans: ConfigBackupSQLPlan[];
  sql_certs: ConfigBackupSQLCert[];
  sql_inventories: ConfigBackupSQLInventory[];
}

export async function apiConfigBackup(token: string): Promise<ConfigBackup> {
  return api<ConfigBackup>("/api/v1/admin/config/backup", token);
}

export async function apiConfigRestore(token: string, snapshot: ConfigBackup): Promise<{ restored: boolean }> {
  return api("/api/v1/admin/config/restore", token, {
    method: "POST",
    body: JSON.stringify(snapshot),
  });
}

export class ApiError extends Error {
  status: number;
  code: string;
  requestId?: string;

  constructor(status: number, code: string, detail: string, requestId?: string) {
    super(detail);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.requestId = requestId;
  }
}

interface Problem {
  title?: string;
  detail?: string;
  code?: string;
  request_id?: string;
}

async function parseProblem(res: Response): Promise<ApiError> {
  let problem: Problem = {};
  try {
    problem = (await res.json()) as Problem;
  } catch {
    // sin cuerpo JSON
  }
  return new ApiError(
    res.status,
    problem.code ?? "E_HTTP",
    problem.detail ?? problem.title ?? `Error HTTP ${res.status}`,
    problem.request_id,
  );
}

export async function api<T>(
  path: string,
  token: string,
  init: RequestInit = {},
): Promise<T> {
  // Sesión de cookie (login por cuenta): la credencial viaja en la cookie
  // HttpOnly (credentials: include) y las mutaciones llevan X-CSRF-Token.
  // Con bearer de administración, la cabecera Authorization manda.
  const csrf = typeof window !== "undefined" ? window.sessionStorage.getItem(CSRF_STORAGE_KEY) : null;
  const headers: Record<string, string> = {
    Accept: "application/json",
    "Content-Type": "application/json",
    ...(init.headers as Record<string, string> | undefined),
  };
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  }
  if (csrf) {
    headers["X-CSRF-Token"] = csrf;
  }
  const res = await fetch(`${API_BASE}${path}`, {
    ...init,
    cache: "no-store",
    credentials: "include",
    headers,
  });

  if (!res.ok) {
    if (
      res.status === 401 &&
      typeof window !== "undefined" &&
      !path.startsWith("/api/v1/auth/login") &&
      !path.startsWith("/api/v1/auth/me")
    ) {
      window.dispatchEvent(new CustomEvent("bdr:unauthorized"));
    }
    throw await parseProblem(res);
  }
  if (res.status === 204) {
    return undefined as T;
  }

  // Algunos endpoints responden 202 con cuerpo vacío; no fallar por eso.
  const text = await res.text();
  if (!text) return undefined as T;
  try {
    return JSON.parse(text) as T;
  } catch {
    return undefined as T;
  }
}

// Descarga binaria autenticada (p. ej. ficheros de un snapshot): bearer si
// hay token, cookie de sesión si no (GET: no necesita CSRF).
export async function apiDownload(path: string, token: string): Promise<Blob> {
  const headers: Record<string, string> = {};
  if (token) {
    headers.Authorization = `Bearer ${token}`;
  }
  const res = await fetch(`${API_BASE}${path}`, {
    cache: "no-store",
    credentials: "include",
    headers,
  });
  if (!res.ok) {
    if (
      res.status === 401 &&
      typeof window !== "undefined" &&
      !path.startsWith("/api/v1/auth/login") &&
      !path.startsWith("/api/v1/auth/me")
    ) {
      window.dispatchEvent(new CustomEvent("bdr:unauthorized"));
    }
    throw await parseProblem(res);
  }
  return await res.blob();
}

export async function publicHealth(): Promise<Health | null> {
  try {
    const res = await fetch(`${API_BASE}/healthz`, { cache: "no-store" });
    if (!res.ok) return null;
    return (await res.json()) as Health;
  } catch {
    return null;
  }
}

// --- Instaladores («Añadir equipo») y Proxmox ---

export interface InstallerOut {
  os: string;
  arch: string;
  token: string;
  expires_at: string;
  installer_path: string;
  one_liner: string;
}

export interface PVEInstanceSummary {
  instance_id: string;
  name: string;
  url: string;
  last_check?: string;
  agent_id?: string;
}

export interface PVEVM {
  vmid: number;
  name: string;
  node: string;
  status: string;
  type: string;
  mem_mib: number;
  disk_gib: number;
  cores?: number;
}

export interface PVEVMList {
  instance_id: string;
  name: string;
  url: string;
  agent_id?: string;
  items: PVEVM[];
  last_check?: string;
}

// Lista de puntos de restauración (genérica; usada por Proxmox para VMs).
export interface RestorePointViewList {
  items: RestorePoint[];
}

// --- VMware (proveedor ESXi/vCenter) ---

export interface VMwareInstanceView {
  id: string;
  name: string;
  type?: string; // esxi | vcenter
  url: string;
  username: string;
  verify_tls: boolean;
  has_ca: boolean;
  agent_id?: string;
  agent_hostname?: string;
  max_concurrent_nfc?: number;
  last_check?: string; // ok | failed
  last_verified_at?: string;
  last_type?: string;
  last_version?: string;
  created_at: string;
}

export interface VMwareInstanceList {
  items: VMwareInstanceView[];
}

export interface VMwareDiskMeta {
  device_key: number;
  controller_key: number;
  unit_number?: number;
  capacity_bytes: number;
  label?: string;
  file_name?: string;
  datastore_name?: string;
  thin?: boolean;
  disk_mode?: string;
  controller_type?: string;
  is_rdm?: boolean;
  independent?: boolean;
  supported: boolean;
  exclude_reason?: string;
}

export interface VMwareSnapshotInfo {
  moref_id: string;
  name?: string;
  created_at?: string;
}

export interface VMwareVM {
  moref_id: string;
  instance_uuid?: string;
  bios_uuid?: string;
  name: string;
  power_state?: string; // poweredOn | poweredOff | suspended
  guest_family?: string;
  guest_full_name?: string;
  tools_status?: string;
  host_name?: string;
  datacenter_id?: string;
  cluster_id?: string;
  num_cpu?: number;
  memory_mb?: number;
  firmware?: string;
  template?: boolean;
  cbt_enabled?: boolean | null;
  encrypted?: boolean;
  tpm?: boolean;
  disks?: VMwareDiskMeta[];
  snapshots?: VMwareSnapshotInfo[];
}

export interface VMwareInventorySnapshot {
  InstanceID: string;
  CollectedAt: string;
  Type?: string;
  Data: {
    vms?: VMwareVM[];
    datastores?: {
      moref_id: string;
      name: string;
      type?: string;
      capacity_bytes?: number;
      free_bytes?: number;
      accessible?: boolean;
    }[];
    networks?: { moref_id?: string; name?: string }[];
  } | string;
}

// Metadatos VMware de un punto de restauración (cadena incremental CBT).
export interface RestorePointVMwareView {
  instance_id?: string;
  vm_moref?: string;
  vm_instance_uuid?: string;
  name?: string;
  backup_type?: string; // full | incremental
  consistency?: string;
  manifest_id?: string;
  sequence?: number;
  base_manifest_id?: string;
  parent_manifest_id?: string;
}

// Plan programado de backup VMware.
export interface VMwarePlanView {
  id: string;
  instance_id: string;
  instance_name?: string;
  vm_moref: string;
  vm_name?: string;
  backup_type?: string;
  consistency_mode?: string;
  enable_cbt: boolean;
  schedule: string;
  timezone?: string;
  window?: string;
  storage_target_id: string;
  retention_days?: number;
  enabled: boolean;
  rpo_hours?: number;
  last_job_id?: string;
  last_job_state?: string;
  next_run_at?: string | null;
  created_at: string;
  updated_at: string;
}

export interface VMwarePlanList {
  items: VMwarePlanView[];
}

// Restauración cross-hipervisor (VMware ↔ Proxmox ↔ físico).
export type DiskResizeMode = "auto" | "expand-last" | "proportional" | "keep";

export interface DiskResizeSpec {
  disk_index: number;
  size_bytes?: number;
  size_gib?: number;
  mode?: DiskResizeMode;
}

export interface RestoreCrossRequest {
  restore_point_id: string;
  storage_target_id?: string;
  target_type: "vmware" | "pve";
  target_instance_id: string;
  target_name?: string;
  connect_nics_on_boot?: boolean;
  verify?: boolean;
  start_after_restore?: boolean;
  // → VMware
  target_datastore?: string;
  target_host?: string;
  target_pool?: string;
  target_datacenter?: string;
  disk_controller?: "lsilogicsas" | "pvscsi" | "sata";
  network?: string;
  cores?: number;
  memory_mib?: number;
  tpm?: boolean;
  // → Proxmox
  node?: string;
  target_storage?: string;
  target_vmid?: number;
  disk_bus?: "sata" | "scsi" | "virtio";
  net_bridge?: string;
  net_model?: "e1000" | "virtio";
  firmware?: "uefi" | "bios";
  secure_boot?: boolean;
  // → Redimensionado de disco destino
  disk_resizes?: DiskResizeSpec[];
  disk_resize_mode?: DiskResizeMode;
}

export interface RestoreCrossResponse {
  job_id: string;
  state: string;
  warnings?: string[];
}

export interface PVEStorageItem {
  storage: string;
  type: string;
  total: number;
  used: number;
  avail: number;
  content: string;
  path?: string;
}

export interface PVEStorageList {
  node: string;
  items: PVEStorageItem[];
}

export interface PVEMigrateRequest {
  target_kind: "vmware" | "proxmox";
  target_instance_id: string;
  consistency_mode?: "shutdown" | "snapshot";
  target_name?: string;
  // VMware
  target_datastore?: string;
  disk_controller?: "lsilogicsas" | "pvscsi" | "sata";
  network?: string;
  connect_nics?: boolean;
  firmware?: "" | "bios" | "efi";
  cores?: number;
  memory_mib?: number;
  power_on?: boolean;
  // Proxmox
  target_storage?: string;
  target_vmid?: number;
  start_after?: boolean;
}

export interface PVEMigrateResponse {
  target_kind: "vmware" | "proxmox";
  job_id?: string;
  session_id?: string;
  send_job_id?: string;
  recv_job_id?: string;
}

export interface PVEHostRestoreLayers {
  users_acls: boolean;
  firewall: boolean;
  datacenter: boolean;
  remote_storages: boolean;
  sdn: boolean;
  backup_jobs: boolean;
  stage_system_files: boolean;
}

export interface PVENetworkBridge {
  name: string;
  cidr?: string;
  ports?: string;
  active: boolean;
  comments?: string;
}

export interface PVEStorageSummary {
  storage: string;
  type: string;
  content?: string;
  shared?: boolean;
}

export interface PVEBundleGuest {
  vmid: number;
  name: string;
  type: "qemu" | "lxc";
  node?: string;
  restore_point_id?: string;
  size_bytes?: number;
  status: string;
  error?: string;
  source_storages?: string[];
  source_bridges?: string[];
}

export interface PVEBundle {
  id: string;
  instance_id: string;
  instance_name?: string;
  node?: string;
  storage_target_id: string;
  operation_id?: string;
  status: "running" | "complete" | "partial" | "failed";
  host_restore_point_id?: string;
  pve_version?: string;
  source_bridges?: string[];
  source_storages?: PVEStorageSummary[];
  guests: PVEBundleGuest[];
  total_bytes: number;
  created_at: string;
  created_by?: string;
}

export interface PVEBundleList {
  items: PVEBundle[];
}

export interface PVEOperationStep {
  id: string;
  kind: "host_config" | "qemu" | "lxc";
  vmid?: number;
  name?: string;
  state: string;
  job_id?: string;
  recv_job_id?: string;
  session_id?: string;
  restore_point_id?: string;
  target_vmid?: number;
  error?: string;
  started_at?: string;
  finished_at?: string;
}

export interface PVEOperation {
  id: string;
  kind: "backup_bundle" | "restore_bundle" | "migrate_pve";
  source_instance_id?: string;
  target_instance_id?: string;
  storage_target_id?: string;
  bundle_id?: string;
  state: string;
  continue_on_error: boolean;
  steps: PVEOperationStep[];
  completed_steps: number;
  total_steps: number;
  created_at: string;
  updated_at: string;
  finished_at?: string;
  created_by?: string;
}

export interface PVEOperationList {
  items: PVEOperation[];
}

export interface PVEHostBackupRequest {
  storage_target_id: string;
  retention_days?: number;
  include_secrets?: boolean;
  custom_paths?: string[];
  exclude_patterns?: string[];
  age_public_key?: string;
  local_copy_path?: string;
}

export interface PVEHostRestoreRequest {
  target_instance_id: string;
  restore_point_id: string;
  layers: PVEHostRestoreLayers;
  age_secret_key?: string;
  dry_run?: boolean;
}

export interface PVEHostPlanRequest {
  name: string;
  instance_id: string;
  storage_target_id: string;
  schedule_cron: string;
  retention_days?: number;
  include_secrets?: boolean;
  custom_paths?: string[];
  exclude_patterns?: string[];
  age_public_key?: string;
  local_copy_path?: string;
  enabled: boolean;
}

export interface PVEHostPlanView {
  id: string;
  name: string;
  instance_id: string;
  instance_name?: string;
  storage_target_id: string;
  schedule_cron: string;
  retention_days: number;
  include_secrets: boolean;
  custom_paths?: string[];
  exclude_patterns?: string[];
  age_public_key?: string;
  local_copy_path?: string;
  enabled: boolean;
  last_run_at?: string;
  last_job_id?: string;
  last_job_state?: string;
  created_at: string;
  updated_at: string;
}

export interface PVEHostPlanList {
  items: PVEHostPlanView[];
}

export interface VMwareMigrateToPVERequest {
  target_instance_id: string;
  target_storage: string;
  target_name?: string;
  target_vmid?: number;
  consistency_mode?: "shutdown" | "snapshot" | "quiesce" | "cold";
  disk_bus?: "sata" | "scsi" | "virtio";
  net_bridge?: string;
  net_model?: "e1000" | "virtio";
  firmware?: "" | "uefi" | "bios";
  start_after?: boolean;
}

export interface AgentMigrateRequest {
  target_kind: "proxmox" | "vmware";
  target_instance_id: string;
  target_name?: string;
  cores?: number;
  memory_mib?: number;
  firmware?: "" | "uefi" | "bios";
  // Proxmox
  target_storage?: string;
  target_vmid?: number;
  disk_bus?: "sata" | "scsi";
  net_bridge?: string;
  net_model?: "e1000" | "virtio";
  start_after?: boolean;
  // VMware
  target_datastore?: string;
  disk_controller?: "lsilogicsas" | "pvscsi" | "sata";
  network?: string;
  connect_nics?: boolean;
  power_on?: boolean;
}

export interface StorageTargetView {
  id: string;
  name: string;
  kind: "s3" | "filesystem";
  endpoint?: string;
  bucket?: string;
  prefix?: string;
  region?: string;
  path?: string;
  smb?: boolean;
  smb_user?: string;
  smb_domain?: string;
  access_key?: string;
  no_tls: boolean;
  object_lock: boolean;
  retention_days: number;
  sync_interval_minutes: number;
  enabled: boolean;
  repo_password_set?: boolean;
  created_at: string;
  last_sync_at?: string;
  last_sync_status?: string;
  last_verify_at?: string;
  last_verify_status?: string;
}

export interface StorageTargetList {
  items: StorageTargetView[];
}

// --- Terminal remota (Remote Access) ---

export interface TerminalCapabilities {
  agent_id: string;
  online: boolean;
  os_family: string;
  shells: string[];
  privileges: string[];
}

export interface TerminalSessionView {
  session_id: string;
  agent_id: string;
  hostname?: string;
  os_family?: string;
  shell: string;
  privilege: string;
  state: string;
  cols: number;
  rows: number;
  created_at: string;
  opened_at?: string;
  closed_at?: string;
  expires_at: string;
  reason?: string;
  operator_id: string;
  operator_name?: string;
  stream_url?: string;
  /** Solo en la creación: credencial del WebSocket del stream (query param ?ticket=…). */
  stream_ticket?: string;
}

export interface TerminalSessionList {
  items: TerminalSessionView[];
}

export interface CreateTerminalSessionRequest {
  shell?: string;
  cols?: number;
  rows?: number;
  privilege?: string;
}

export interface CreateTerminalSessionResponse {
  session_id: string;
  agent_id: string;
  state: string;
  expires_at: string;
  stream_url?: string;
}

export async function apiListTokens(token: string): Promise<APITokenList> {
  return api<APITokenList>("/api/v1/admin/api-tokens", token);
}

export async function apiCreateToken(
  token: string,
  req: { name: string; role: string; expires_in_seconds?: number },
): Promise<APITokenCreated> {
  return api<APITokenCreated>("/api/v1/admin/api-tokens", token, {
    method: "POST",
    body: JSON.stringify(req),
  });
}

export async function apiRevokeToken(token: string, id: string): Promise<void> {
  await api<void>(`/api/v1/admin/api-tokens/${encodeURIComponent(id)}`, token, {
    method: "DELETE",
  });
}

export async function apiListSelfTokens(token: string): Promise<APITokenList> {
  return api<APITokenList>("/api/v1/auth/tokens", token);
}

export async function apiCreateSelfToken(
  token: string,
  req: { name: string; expires_in_seconds?: number },
): Promise<APITokenCreated> {
  return api<APITokenCreated>("/api/v1/auth/tokens", token, {
    method: "POST",
    body: JSON.stringify(req),
  });
}

export async function apiRevokeSelfToken(token: string, id: string): Promise<void> {
  await api<void>(`/api/v1/auth/tokens/${encodeURIComponent(id)}`, token, {
    method: "DELETE",
  });
}
