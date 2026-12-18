"use client";

import { useCallback, useEffect, useState } from "react";
import { Button, ErrorBox, Field, Input, cx } from "@/components/ui";
import {
  ApiError,
  api,
  type AgentList,
  type PVEInstanceSummary,
  type PVEBundle,
  type PVEBundleList,
  type PVEHostRestoreLayers,
  type PVENetworkBridge,
  type PVEOperation,
  type PVEOperationList,
  type PVEStorageItem,
  type PVEStorageList,
  type PVEMigrateRequest,
  type PVEMigrateResponse,
  type PVEVMList,
  type RestorePoint,
  type RestorePointList,
  type RestorePointViewList,
  type StorageTargetList,
  type StorageTargetView,
  type VMwareInstanceList,
  type VMwareInstanceView,
  type VMwareInventorySnapshot,
} from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useT } from "@/lib/language-context";

interface AgentSummary {
  id: string;
  hostname: string;
  os_family?: string;
  agent_version?: string;
  last_seen_at?: string;
  inventory?: {
    cpu_cores?: number;
    ram_mb?: number;
    firmware?: { mode?: string; secure_boot?: boolean; tpm?: boolean };
  };
}

export default function ProxmoxPage() {
  const { token } = useAuth();
  const tr = useT();
  const [instances, setInstances] = useState<PVEInstanceSummary[]>([]);
  const [vms, setVms] = useState<Record<string, PVEVMList | null>>({});
  const [agents, setAgents] = useState<AgentSummary[]>([]);
  const [targets, setTargets] = useState<StorageTargetView[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [showAdd, setShowAdd] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  // Destino de backups seleccionado por instancia.
  const [targetSel, setTargetSel] = useState<Record<string, string>>({});
  // Selección múltiple de VMs/LXC por instancia.
  const [selectedVMIDs, setSelectedVMIDs] = useState<Record<string, number[]>>({});
  // Bundles y operaciones multi-máquina PVE.
  const [bundles, setBundles] = useState<Record<string, PVEBundle[] | null>>({});
  const [operations, setOperations] = useState<PVEOperation[]>([]);
  const [bundlePromptInst, setBundlePromptInst] = useState<string | null>(null);
  const [bundleIncludeHost, setBundleIncludeHost] = useState(true);
  const [bundleIncludeSecrets, setBundleIncludeSecrets] = useState(true);
  const [bundleAllGuests, setBundleAllGuests] = useState(true);
  const [bundleConsistency, setBundleConsistency] = useState<"snapshot" | "shutdown">("snapshot");
  const [bundleContinueOnError, setBundleContinueOnError] = useState(true);

  const defaultLayers: PVEHostRestoreLayers = {
    users_acls: true,
    firewall: true,
    datacenter: true,
    remote_storages: true,
    sdn: false,
    backup_jobs: false,
    stage_system_files: true,
  };
  const [hostOpModal, setHostOpModal] = useState<
    | { mode: "restore_bundle"; instanceId: string; bundle: PVEBundle }
    | { mode: "migrate_pve"; instanceId: string }
    | null
  >(null);
  const [hostOpTargetInst, setHostOpTargetInst] = useState("");
  const [hostOpIncludeConfig, setHostOpIncludeConfig] = useState(true);
  const [hostOpIncludeSecrets, setHostOpIncludeSecrets] = useState(true);
  const [hostOpLayers, setHostOpLayers] = useState<PVEHostRestoreLayers>(defaultLayers);
  const [hostOpSelectedVMIDs, setHostOpSelectedVMIDs] = useState<number[]>([]);
  const [hostOpTargetStorage, setHostOpTargetStorage] = useState("");
  const [hostOpStorageMap, setHostOpStorageMap] = useState<Record<string, string>>({});
  const [hostOpBridgeMap, setHostOpBridgeMap] = useState<Record<string, string>>({});
  const [hostOpDstStorages, setHostOpDstStorages] = useState<PVEStorageItem[]>([]);
  const [hostOpDstBridges, setHostOpDstBridges] = useState<PVENetworkBridge[]>([]);
  const [hostOpSrcBridges, setHostOpSrcBridges] = useState<PVENetworkBridge[]>([]);
  const [hostOpSrcStorages, setHostOpSrcStorages] = useState<PVEStorageItem[]>([]);
  const [hostOpVMIDPolicy, setHostOpVMIDPolicy] = useState<"preserve_or_auto" | "preserve_or_fail" | "auto">("preserve_or_auto");
  const [hostOpStartAfter, setHostOpStartAfter] = useState(false);
  const [hostOpNetLinkDown, setHostOpNetLinkDown] = useState(false);
  const [hostOpConsistency, setHostOpConsistency] = useState<"shutdown" | "snapshot">("shutdown");
  const [hostOpContinueOnError, setHostOpContinueOnError] = useState(true);
  // Puntos de restauración por VM/LXC (clave instanceId/vmid).
  const [rps, setRps] = useState<Record<string, RestorePointViewList | null>>({});
  const [restoreFor, setRestoreFor] = useState<{ rp: string; vmid: number; kind: string } | null>(null);
  const [restoreMode, setRestoreMode] = useState<"in_place" | "new">("in_place");
  const [restoreStorage, setRestoreStorage] = useState("");
  const [restoreStorages, setRestoreStorages] = useState<{ storage: string; avail: number; type: string }[]>([]);
  const [restoreTargetInstance, setRestoreTargetInstance] = useState("");
  const [restoreVerify, setRestoreVerify] = useState(true);
  const [restoreName, setRestoreName] = useState("");
  const [restoreVMID, setRestoreVMID] = useState("");

  // Storages del nodo destino para el modo new (el backend remapea todos
  // los discos, incluidos efidisk0/tpmstate0, al storage elegido).
  useEffect(() => {
    if (restoreMode !== "new" || !restoreTargetInstance) {
      setRestoreStorages([]);
      return;
    }
    api<PVEStorageList>(`/api/v1/admin/proxmox/instances/${restoreTargetInstance}/storage`, token)
      .then((list) => {
        setRestoreStorages(
          (list.items ?? []).filter(
            (s) => s.content.includes("images") || s.content.includes("rootdir"),
          ),
        );
      })
      .catch(() => setRestoreStorages([]));
  }, [restoreMode, restoreTargetInstance, token]);

  const [backupPrompt, setBackupPrompt] = useState<{ instanceId: string; vmid: number; name: string } | null>(null);
  const [backupConsistency, setBackupConsistency] = useState<"snapshot" | "shutdown">("snapshot");

  // Asistente de migración directa (sin pasar por el storage de backup).
  const [migrateFor, setMigrateFor] = useState<{ instanceId: string; vmid: number; name: string; status: string } | null>(null);
  const [migrateTargetKind, setMigrateTargetKind] = useState<"vmware" | "proxmox">("vmware");
  const [migrateConsistency, setMigrateConsistency] = useState<"shutdown" | "snapshot">("shutdown");
  const [migrateTargetInstance, setMigrateTargetInstance] = useState("");
  const [migrateTargetName, setMigrateTargetName] = useState("");
  const [vmwareInstances, setVmwareInstances] = useState<VMwareInstanceView[]>([]);
  const [vmwareInv, setVmwareInv] = useState<Exclude<VMwareInventorySnapshot["Data"], string> | null>(null);
  const [migrateVMwareDatastore, setMigrateVMwareDatastore] = useState("");
  const [migrateVMwareController, setMigrateVMwareController] = useState<"lsilogicsas" | "pvscsi" | "sata">("lsilogicsas");
  const [migrateVMwareNetwork, setMigrateVMwareNetwork] = useState("VM Network");
  const [migrateVMwareFirmware, setMigrateVMwareFirmware] = useState<"" | "bios" | "efi">("");
  const [migrateVMwareCores, setMigrateVMwareCores] = useState("");
  const [migrateVMwareMemoryMiB, setMigrateVMwareMemoryMiB] = useState("");
  const [migrateVMwareConnectNICs, setMigrateVMwareConnectNICs] = useState(false);
  const [migrateVMwarePowerOn, setMigrateVMwarePowerOn] = useState(false);
  const [migratePVEStorages, setMigratePVEStorages] = useState<PVEStorageItem[]>([]);
  const [migratePVEStorage, setMigratePVEStorage] = useState("");
  const [migratePVEVMID, setMigratePVEVMID] = useState("");
  const [migratePVEStartAfter, setMigratePVEStartAfter] = useState(false);

  useEffect(() => {
    if (!migrateFor || migrateTargetKind !== "vmware" || !migrateTargetInstance || !token) {
      setVmwareInv(null);
      return;
    }
    api<VMwareInventorySnapshot>(`/api/v1/admin/vmware/instances/${migrateTargetInstance}/inventory`, token)
      .then((inv) => {
        const data = typeof inv.Data === "string"
          ? (JSON.parse(inv.Data) as Exclude<VMwareInventorySnapshot["Data"], string>)
          : inv.Data;
        setVmwareInv(data ?? null);
        if (data?.datastores?.length && !data.datastores.some((d) => d.moref_id === migrateVMwareDatastore)) {
          setMigrateVMwareDatastore(data.datastores[0].moref_id);
        }
        if (data?.networks?.length && !data.networks.some((n) => n.name === migrateVMwareNetwork)) {
          setMigrateVMwareNetwork(data.networks[0].name ?? "VM Network");
        }
      })
      .catch(() => setVmwareInv(null));
  }, [migrateFor, migrateTargetKind, migrateTargetInstance, token, migrateVMwareDatastore, migrateVMwareNetwork]);

  useEffect(() => {
    if (!migrateFor || migrateTargetKind !== "proxmox" || !migrateTargetInstance || !token) {
      setMigratePVEStorages([]);
      return;
    }
    api<PVEStorageList>(`/api/v1/admin/proxmox/instances/${migrateTargetInstance}/storage`, token)
      .then((list) => {
        const filtered = (list.items ?? []).filter((s) => s.content.includes("images"));
        setMigratePVEStorages(filtered);
        if (filtered.length && !filtered.some((s) => s.storage === migratePVEStorage)) {
          setMigratePVEStorage(filtered[0].storage);
        }
      })
      .catch(() => setMigratePVEStorages([]));
  }, [migrateFor, migrateTargetKind, migrateTargetInstance, token, migratePVEStorage]);

  // Asistente P2V: crear VM nueva desde un punto de recuperación de imagen completa / VSS.
  const [p2vInstanceId, setP2vInstanceId] = useState<string | null>(null);
  const [imageRPs, setImageRPs] = useState<RestorePoint[]>([]);
  const [pveStorages, setPveStorages] = useState<Record<string, PVEStorageItem[]>>({});
  const [p2vRpId, setP2vRpId] = useState("");
  const [p2vStorage, setP2vStorage] = useState("");
  const [p2vName, setP2vName] = useState("");
  const [p2vVMID, setP2vVMID] = useState("");
  const [p2vCores, setP2vCores] = useState("4");
  const [p2vMemoryMiB, setP2vMemoryMiB] = useState("4096");
  const [p2vDiskBus, setP2vDiskBus] = useState<"sata" | "scsi">("sata");
  const [p2vNetBridge, setP2vNetBridge] = useState("vmbr0");
  const [p2vNetLinkDown, setP2vNetLinkDown] = useState(true);
  const [p2vFirmware, setP2vFirmware] = useState<"auto" | "uefi" | "bios">("auto");
  const [p2vTPM, setP2vTPM] = useState(true);
  const [p2vSecureBoot, setP2vSecureBoot] = useState(false);
  const [p2vVerify, setP2vVerify] = useState(true);
  const [p2vStart, setP2vStart] = useState(true);
  const [pendingQueryRP, setPendingQueryRP] = useState<string | null>(null);

  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [tokenUser, setTokenUser] = useState("root@pam");
  const [tokenId, setTokenId] = useState("bdr");
  const [tokenSecret, setTokenSecret] = useState("");
  const [verifyTLS, setVerifyTLS] = useState(false);
  const [agentId, setAgentId] = useState("");

  const load = useCallback(async () => {
    if (!token) return;
    setLoading(true);
    setError(null);
    try {
      const [inst, ag, tg, opsOut] = await Promise.all([
        api<{ items: PVEInstanceSummary[] }>("/api/v1/admin/proxmox/instances", token),
        api<AgentList>("/api/v1/admin/agents", token),
        api<StorageTargetList>("/api/v1/admin/storage/targets", token),
        api<PVEOperationList>("/api/v1/admin/proxmox/operations", token).catch(() => ({ items: [] })),
      ]);
      setInstances(inst.items);
      setOperations(opsOut.items ?? []);
      setAgents((ag.items ?? []).map((a) => ({
        id: a.id,
        hostname: a.hostname,
        os_family: a.os_family,
        agent_version: a.agent_version,
        last_seen_at: a.last_seen_at,
        inventory: a.inventory as AgentSummary["inventory"],
      })));
      setTargets(tg.items ?? []);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not load instances.", "No se pudieron cargar las instancias."));
    } finally {
      setLoading(false);
    }
  }, [token, tr]);

  useEffect(() => {
    if (token) load();
  }, [token, load]);

  const hasActiveOps = operations.some((o) => o.state === "pending" || o.state === "running");
  useEffect(() => {
    if (!token || !hasActiveOps) return;
    const id = setInterval(() => {
      void api<PVEOperationList>("/api/v1/admin/proxmox/operations", token)
        .then((res) => setOperations(res.items ?? []))
        .catch(() => {});
    }, 4000);
    return () => clearInterval(id);
  }, [token, hasActiveOps]);

  useEffect(() => {
    if (!hostOpModal || !hostOpTargetInst || !token) {
      setHostOpDstStorages([]);
      setHostOpDstBridges([]);
      return;
    }
    void api<PVEStorageList>(`/api/v1/admin/proxmox/instances/${hostOpTargetInst}/storage`, token)
      .then((res) => {
        const filtered = (res.items ?? []).filter((s) => s.content.includes("images") || s.content.includes("rootdir"));
        setHostOpDstStorages(filtered);
        if (filtered.length > 0 && !filtered.some((s) => s.storage === hostOpTargetStorage)) {
          setHostOpTargetStorage(filtered[0].storage);
        }
      })
      .catch(() => setHostOpDstStorages([]));
    void api<{ items: PVENetworkBridge[] }>(`/api/v1/admin/proxmox/instances/${hostOpTargetInst}/network`, token)
      .then((res) => setHostOpDstBridges(res.items ?? []))
      .catch(() => setHostOpDstBridges([]));
  }, [hostOpModal, hostOpTargetInst, token, hostOpTargetStorage]);

  useEffect(() => {
    if (!hostOpModal || hostOpModal.mode !== "migrate_pve" || !token) {
      setHostOpSrcBridges([]);
      setHostOpSrcStorages([]);
      return;
    }
    void api<{ items: PVENetworkBridge[] }>(`/api/v1/admin/proxmox/instances/${hostOpModal.instanceId}/network`, token)
      .then((res) => setHostOpSrcBridges(res.items ?? []))
      .catch(() => setHostOpSrcBridges([]));
    void api<PVEStorageList>(`/api/v1/admin/proxmox/instances/${hostOpModal.instanceId}/storage`, token)
      .then((res) => setHostOpSrcStorages((res.items ?? []).filter((s) => s.content.includes("images") || s.content.includes("rootdir"))))
      .catch(() => setHostOpSrcStorages([]));
  }, [hostOpModal, token]);

  useEffect(() => {
    if (typeof window === "undefined") return;
    const qp = new URLSearchParams(window.location.search).get("restore_image");
    if (qp) setPendingQueryRP(qp);
  }, []);

  const applyP2VDefaultsForRP = useCallback((rpId: string, rpList: RestorePoint[]) => {
    const rp = rpList.find((r) => r.id === rpId);
    if (!rp) return;
    const srcAgent = agents.find((a) => a.id === rp.agent_id);
    const host = (rp.hostname || srcAgent?.hostname || "restored").toLowerCase().replace(/[^a-z0-9.-]+/g, "-").replace(/^-+|-+$/g, "");
    setP2vName(`${host || "restored"}-pve`);

    const isWin = !srcAgent || srcAgent.os_family === "windows" || !srcAgent.os_family;
    setP2vDiskBus(isWin ? "sata" : "scsi");

    const applyInv = (inv?: AgentSummary["inventory"]) => {
      if (inv?.cpu_cores && inv.cpu_cores > 0) {
        setP2vCores(String(Math.min(8, Math.max(2, inv.cpu_cores))));
      } else {
        setP2vCores("4");
      }
      if (inv?.ram_mb && inv.ram_mb > 0) {
        setP2vMemoryMiB(String(Math.min(16384, Math.max(4096, inv.ram_mb))));
      } else {
        setP2vMemoryMiB("4096");
      }
      if (inv?.firmware?.mode === "bios") {
        setP2vFirmware("bios");
        setP2vTPM(false);
      } else if (inv?.firmware?.mode === "uefi") {
        setP2vFirmware("uefi");
        setP2vTPM(isWin);
      } else {
        setP2vFirmware("auto");
        setP2vTPM(isWin);
      }
      // Secure Boot desactivado por defecto en P2V (pre-enrolled-keys=0) para no
      // bloquear cargadores sin firma Microsoft; el operador puede activarlo.
      setP2vSecureBoot(false);
    };

    applyInv(srcAgent?.inventory);
    if (token && rp.agent_id && !srcAgent?.inventory) {
      void api<{ inventory?: AgentSummary["inventory"] }>(`/api/v1/admin/agents/${rp.agent_id}`, token)
        .then((detail) => {
          if (detail?.inventory) applyInv(detail.inventory);
        })
        .catch(() => {});
    }
  }, [agents, token]);

  const openP2VWizard = useCallback(async (instanceId: string, preferredRpId?: string) => {
    setBusy(`p2v-load-${instanceId}`);
    setError(null);
    try {
      const [rpsOut, stOut] = await Promise.all([
        api<RestorePointList>("/api/v1/admin/restore-points?limit=150", token),
        api<PVEStorageList>(`/api/v1/admin/proxmox/instances/${instanceId}/storage`, token),
      ]);
      const imgs = (rpsOut.items ?? []).filter((r) => r.kind === "image");
      const imgStorages = (stOut.items ?? []).filter((s) =>
        (s.content ?? "").split(",").map((c) => c.trim()).includes("images"),
      );
      setImageRPs(imgs);
      setPveStorages((prev) => ({ ...prev, [instanceId]: imgStorages }));
      setP2vInstanceId(instanceId);

      const chosenStorage = imgStorages[0]?.storage ?? "";
      setP2vStorage(chosenStorage);

      const chosenRP = (preferredRpId && imgs.some((r) => r.id === preferredRpId))
        ? preferredRpId
        : (imgs[0]?.id ?? "");
      setP2vRpId(chosenRP);
      if (chosenRP) {
        applyP2VDefaultsForRP(chosenRP, imgs);
      }
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not load Proxmox images or storages.", "No se pudieron cargar las imágenes o el almacenamiento de Proxmox."));
    } finally {
      setBusy(null);
    }
  }, [token, applyP2VDefaultsForRP, tr]);

  const openMigrateWizard = useCallback(async (instanceId: string, vmid: number, vmName: string, status: string) => {
    setError(null);
    setNotice(null);
    setMigrateFor({ instanceId, vmid, name: vmName || `vm-${vmid}`, status });
    setMigrateTargetName(vmName ? `${vmName}-migrated` : `vm-${vmid}-migrated`);
    setMigrateConsistency("shutdown");
    setMigrateVMwareCores("");
    setMigrateVMwareMemoryMiB("");
    setMigrateVMwareConnectNICs(false);
    setMigrateVMwarePowerOn(false);
    setMigratePVEVMID("");
    setMigratePVEStartAfter(false);

    try {
      const vmw = await api<VMwareInstanceList>("/api/v1/admin/vmware/instances", token);
      const list = vmw.items ?? [];
      setVmwareInstances(list);
      if (list.length > 0) {
        setMigrateTargetKind("vmware");
        setMigrateTargetInstance(list[0].id);
      } else {
        setMigrateTargetKind("proxmox");
        const other = instances.find((i) => i.instance_id !== instanceId) ?? instances[0];
        setMigrateTargetInstance(other?.instance_id ?? "");
      }
    } catch {
      setMigrateTargetKind("proxmox");
      const other = instances.find((i) => i.instance_id !== instanceId) ?? instances[0];
      setMigrateTargetInstance(other?.instance_id ?? "");
    }
  }, [token, instances]);

  const submitMigration = async () => {
    if (!migrateFor || !migrateTargetInstance) return;
    setBusy(`migrate-${migrateFor.instanceId}-${migrateFor.vmid}`);
    setError(null);
    setNotice(null);
    try {
      const body: PVEMigrateRequest = {
        target_kind: migrateTargetKind,
        target_instance_id: migrateTargetInstance,
        consistency_mode: migrateConsistency,
        target_name: migrateTargetName.trim() || undefined,
      };
      if (migrateTargetKind === "vmware") {
        body.target_datastore = migrateVMwareDatastore.trim();
        body.disk_controller = migrateVMwareController;
        body.network = migrateVMwareNetwork.trim() || undefined;
        body.connect_nics = migrateVMwareConnectNICs;
        body.firmware = migrateVMwareFirmware || undefined;
        if (migrateVMwareCores.trim()) body.cores = Number(migrateVMwareCores);
        if (migrateVMwareMemoryMiB.trim()) body.memory_mib = Number(migrateVMwareMemoryMiB);
        body.power_on = migrateVMwarePowerOn;
      } else {
        body.target_storage = migratePVEStorage.trim();
        if (migratePVEVMID.trim()) body.target_vmid = Number(migratePVEVMID);
        body.start_after = migratePVEStartAfter;
      }

      const res = await api<PVEMigrateResponse>(
        `/api/v1/admin/proxmox/instances/${migrateFor.instanceId}/vms/${migrateFor.vmid}/migrate`,
        token,
        { method: "POST", body: JSON.stringify(body) },
      );
      if (res.target_kind === "vmware" || !res.recv_job_id) {
        const jid = res.job_id || res.send_job_id;
        setNotice(tr(
          `Direct migration queued (job ${jid}). Track progress in Jobs.`,
          `Migración directa encolada (job ${jid}). Sigue el progreso en Trabajos.`,
        ));
      } else {
        setNotice(tr(
          `Direct Proxmox→Proxmox migration queued (source job ${res.send_job_id}, target job ${res.recv_job_id}). Track progress in Jobs.`,
          `Migración directa Proxmox→Proxmox encolada (emisor ${res.send_job_id}, receptor ${res.recv_job_id}). Sigue el progreso en Trabajos.`,
        ));
      }
      setMigrateFor(null);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not start migration.", "No se pudo iniciar la migración."));
    } finally {
      setBusy(null);
    }
  };

  useEffect(() => {
    if (!pendingQueryRP || loading || instances.length === 0) return;
    const withAgent = instances.find((i) => i.agent_id) ?? instances[0];
    if (withAgent) {
      const targetRp = pendingQueryRP;
      setPendingQueryRP(null);
      void openP2VWizard(withAgent.instance_id, targetRp);
    }
  }, [pendingQueryRP, loading, instances, openP2VWizard]);

  async function launchP2VRestore(e: React.FormEvent) {
    e.preventDefault();
    if (!p2vInstanceId || !p2vRpId) {
      setError(tr("Select a machine image to restore.", "Selecciona una imagen de máquina para restaurar."));
      return;
    }
    if (!p2vStorage) {
      setError(tr("Select the destination storage in Proxmox.", "Selecciona el almacenamiento de destino en Proxmox."));
      return;
    }
    setBusy(`p2v-go-${p2vInstanceId}`);
    setError(null);
    try {
      const rp = imageRPs.find((r) => r.id === p2vRpId);
      const srcAgent = agents.find((a) => a.id === rp?.agent_id);
      const isWin = !srcAgent || srcAgent.os_family === "windows" || !srcAgent.os_family;
      const out = await api<{ job_id: string }>("/api/v1/admin/proxmox/restore", token, {
        method: "POST",
        body: JSON.stringify({
          restore_point_id: p2vRpId,
          target_instance_id: p2vInstanceId,
          mode: "new",
          target_vmid: Number(p2vVMID) || 0,
          target_name: p2vName.trim() || undefined,
          target_storage: p2vStorage,
          cores: Number(p2vCores) || 4,
          memory_mib: Number(p2vMemoryMiB) || 4096,
          disk_bus: p2vDiskBus,
          net_bridge: p2vNetBridge.trim() || "vmbr0",
          net_model: isWin ? "e1000" : "virtio",
          net_link_down: p2vNetLinkDown,
          firmware: p2vFirmware === "auto" ? "" : p2vFirmware,
          tpm: p2vTPM,
          secure_boot: p2vSecureBoot,
          verify: p2vVerify,
          start_after_restore: p2vStart,
        }),
      });
      setNotice(tr(`P2V restore in progress (job ${out.job_id.slice(0, 8)}). Follow its progress in Jobs.`, `Restauración P2V en curso (trabajo ${out.job_id.slice(0, 8)}). Sigue su progreso en Trabajos.`));
      setP2vInstanceId(null);
      setP2vVMID("");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not start the P2V restore.", "No se pudo iniciar la restauración P2V."));
    } finally {
      setBusy(null);
    }
  }

  async function loadVMs(instanceId: string) {
    setBusy(instanceId);
    setError(null);
    try {
      const out = await api<PVEVMList>(
        `/api/v1/admin/proxmox/instances/${instanceId}/vms`,
        token,
      );
      setVms((prev) => ({ ...prev, [instanceId]: out }));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not query Proxmox.", "No se pudo consultar Proxmox."));
    } finally {
      setBusy(null);
    }
  }

  async function saveInstance(e: React.FormEvent) {
    e.preventDefault();
    setBusy("save");
    setError(null);
    const body: Record<string, unknown> = {
      name, url,
      token_user: tokenUser, token_id: tokenId,
      verify_tls: verifyTLS,
      agent_id: agentId || undefined,
    };
    if (tokenSecret) body.token_secret = tokenSecret;
    try {
      await api(
        editingId ? `/api/v1/admin/proxmox/instances/${editingId}` : "/api/v1/admin/proxmox/instances",
        token, { method: editingId ? "PUT" : "POST", body: JSON.stringify(body) },
      );
      setShowAdd(false);
      setEditingId(null);
      setNotice(tr("Instance saved.", "Instancia guardada."));
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not save the instance.", "No se pudo guardar la instancia."));
    } finally {
      setBusy(null);
    }
  }

  function startEdit(id: string) {
    const inst = instances.find((i) => i.instance_id === id);
    if (!inst) return;
    setEditingId(id);
    setShowAdd(true);
    setError(null);
    setName(inst.name);
    setUrl(inst.url);
    setTokenSecret("");
    setAgentId((inst as unknown as { agent_id?: string }).agent_id ?? "");
  }

  async function backupGuest(
    instanceId: string,
    vmid: number,
    name: string,
    type: string,
    status?: string,
    consistencyMode?: "snapshot" | "shutdown",
  ) {
    const storage = targetSel[instanceId];
    if (!storage) {
      setError(tr("Choose a storage target for VM and LXC backups.", "Elige un destino de almacenamiento para las copias de VMs y LXC."));
      return;
    }
    if (type !== "lxc" && status === "running" && !consistencyMode) {
      setBackupConsistency("snapshot");
      setBackupPrompt({ instanceId, vmid, name });
      return;
    }
    setBusy(`bk-${instanceId}-${vmid}`);
    setError(null);
    const base = type === "lxc"
      ? `/api/v1/admin/proxmox/instances/${instanceId}/lxc/${vmid}/backup`
      : `/api/v1/admin/proxmox/instances/${instanceId}/vms/${vmid}/backup`;
    try {
      const bodyPayload = type === "lxc"
        ? { storage_target_id: storage }
        : { storage_target_id: storage, consistency_mode: consistencyMode ?? "snapshot" };
      const out = await api<{ job_id: string }>(base, token,
        { method: "POST", body: JSON.stringify(bodyPayload) });
      const what = type === "lxc" ? `del LXC ${name || vmid}` : `de la VM ${name || vmid}`;
      setNotice(tr(`Backup ${what} in progress (job ${out.job_id.slice(0, 8)}). Follow its progress in Jobs.`, `Copia ${what} en curso (trabajo ${out.job_id.slice(0, 8)}). Sigue su progreso en Trabajos.`));
      setBackupPrompt(null);
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not start the backup.", "No se pudo iniciar la copia."));
    } finally {
      setBusy(null);
    }
  }

  async function loadRPs(instanceId: string, vmid: number) {
    const key = `${instanceId}/${vmid}`;
    setBusy(`rps-${key}`);
    setError(null);
    try {
      const out = await api<RestorePointViewList>(
        `/api/v1/admin/proxmox/instances/${instanceId}/vms/${vmid}/restore-points`, token);
      setRps((prev) => ({ ...prev, [key]: out }));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not load restore points.", "No se pudieron cargar los puntos de restauración."));
    } finally {
      setBusy(null);
    }
  }

  async function restoreVM(instanceId: string, vmid: number, rpId: string, mode: "in_place" | "new") {
    setBusy(`rs-${rpId}`);
    setError(null);
    try {
      const out = await api<{ job_id: string }>("/api/v1/admin/proxmox/restore", token, {
        method: "POST",
        body: JSON.stringify({
          restore_point_id: rpId,
          target_instance_id: restoreTargetInstance || instanceId,
          mode,
          target_vmid: mode === "in_place" ? vmid : (Number(restoreVMID) || 0),
          target_name: mode === "new" ? restoreName : undefined,
          target_storage: mode === "new" ? (restoreStorage || undefined) : undefined,
          verify: restoreVerify,
        }),
      });
      setNotice(tr(`Restore in progress (job ${out.job_id.slice(0, 8)}). Follow its progress in Jobs.`, `Restauración en curso (trabajo ${out.job_id.slice(0, 8)}). Sigue su progreso en Trabajos.`));
      setRestoreFor(null);
      setRestoreName("");
      setRestoreVMID("");
      setRestoreStorage("");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not start the restore.", "No se pudo iniciar la restauración."));
    } finally {
      setBusy(null);
    }
  }

  async function remove(id: string) {
    setBusy(id);
    try {
      await api(`/api/v1/admin/proxmox/instances/${id}`, token, { method: "DELETE" });
      setVms((prev) => {
        const next = { ...prev };
        delete next[id];
        return next;
      });
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not delete.", "No se pudo eliminar."));
    } finally {
      setBusy(null);
    }
  }

  function toggleVMSelection(instanceId: string, vmid: number) {
    setSelectedVMIDs((prev) => {
      const cur = prev[instanceId] ?? [];
      const next = cur.includes(vmid) ? cur.filter((id) => id !== vmid) : [...cur, vmid];
      return { ...prev, [instanceId]: next };
    });
  }

  function toggleSelectAllVMs(instanceId: string, allIds: number[]) {
    setSelectedVMIDs((prev) => {
      const cur = prev[instanceId] ?? [];
      const allSelected = allIds.length > 0 && allIds.every((id) => cur.includes(id));
      return { ...prev, [instanceId]: allSelected ? [] : allIds };
    });
  }

  async function loadBundles(instanceId: string) {
    setBusy(`bundles-${instanceId}`);
    setError(null);
    try {
      const res = await api<PVEBundleList>(`/api/v1/admin/proxmox/instances/${instanceId}/bundles`, token);
      setBundles((prev) => ({ ...prev, [instanceId]: res.items ?? [] }));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not load bundles.", "No se pudieron cargar los bundles."));
    } finally {
      setBusy(null);
    }
  }

  async function deleteBundle(instanceId: string, bundleId: string) {
    setBusy(`del-bundle-${bundleId}`);
    setError(null);
    try {
      await api(`/api/v1/admin/proxmox/bundles/${bundleId}`, token, { method: "DELETE" });
      await loadBundles(instanceId);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not delete bundle.", "No se pudo eliminar el bundle."));
    } finally {
      setBusy(null);
    }
  }

  function openBundleBackupWizard(instanceId: string) {
    const sel = selectedVMIDs[instanceId] ?? [];
    setBundleIncludeHost(true);
    setBundleIncludeSecrets(true);
    setBundleAllGuests(sel.length === 0);
    setBundleConsistency("snapshot");
    setBundleContinueOnError(true);
    setBundlePromptInst(instanceId);
  }

  async function submitBundleBackup(instanceId: string) {
    const storage = targetSel[instanceId];
    if (!storage) {
      setError(tr("Choose a storage target first.", "Elige primero un destino de almacenamiento."));
      return;
    }
    const sel = selectedVMIDs[instanceId] ?? [];
    setBusy(`bk-bundle-${instanceId}`);
    setError(null);
    setNotice(null);
    try {
      const op = await api<PVEOperation>(`/api/v1/admin/proxmox/instances/${instanceId}/backup-bundle`, token, {
        method: "POST",
        body: JSON.stringify({
          storage_target_id: storage,
          include_host_config: bundleIncludeHost,
          include_secrets: bundleIncludeSecrets,
          all_guests: bundleAllGuests,
          vmids: bundleAllGuests ? [] : sel,
          consistency_mode: bundleConsistency,
          continue_on_error: bundleContinueOnError,
        }),
      });
      setOperations((prev) => [op, ...prev]);
      setBundlePromptInst(null);
      setNotice(tr(`PVE bundle backup started (${op.total_steps} steps).`, `Backup completo de PVE iniciado (${op.total_steps} pasos).`));
      void loadBundles(instanceId);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not start PVE bundle backup.", "No se pudo iniciar el backup del PVE."));
    } finally {
      setBusy(null);
    }
  }

  function openRestoreBundleModal(instanceId: string, bundle: PVEBundle) {
    setError(null);
    setNotice(null);
    const other = instances.find((i) => i.instance_id !== instanceId && i.agent_id) ?? instances.find((i) => i.agent_id) ?? instances[0];
    setHostOpTargetInst(other?.instance_id ?? instanceId);
    setHostOpIncludeConfig(Boolean(bundle.host_restore_point_id));
    setHostOpLayers(defaultLayers);
    setHostOpSelectedVMIDs(bundle.guests.filter((g) => Boolean(g.restore_point_id)).map((g) => g.vmid));
    setHostOpTargetStorage("");
    setHostOpStorageMap({});
    setHostOpBridgeMap({});
    setHostOpVMIDPolicy("preserve_or_auto");
    setHostOpStartAfter(false);
    setHostOpNetLinkDown(false);
    setHostOpContinueOnError(true);
    setHostOpModal({ mode: "restore_bundle", instanceId, bundle });
  }

  function openMigratePVEModal(instanceId: string) {
    setError(null);
    setNotice(null);
    const other = instances.find((i) => i.instance_id !== instanceId && i.agent_id) ?? instances.find((i) => i.instance_id !== instanceId) ?? instances[0];
    const sel = selectedVMIDs[instanceId] ?? [];
    const list = vms[instanceId]?.items ?? [];
    const initialIDs = sel.length > 0 ? sel : list.map((v) => v.vmid);
    setHostOpTargetInst(other?.instance_id ?? "");
    setHostOpIncludeConfig(true);
    setHostOpIncludeSecrets(true);
    setHostOpLayers(defaultLayers);
    setHostOpSelectedVMIDs(initialIDs);
    setHostOpTargetStorage("");
    setHostOpStorageMap({});
    setHostOpBridgeMap({});
    setHostOpVMIDPolicy("preserve_or_auto");
    setHostOpStartAfter(false);
    setHostOpNetLinkDown(false);
    setHostOpConsistency("shutdown");
    setHostOpContinueOnError(true);
    setHostOpModal({ mode: "migrate_pve", instanceId });
  }

  async function submitHostOp() {
    if (!hostOpModal || !hostOpTargetInst) return;
    setBusy(`hostop-${hostOpModal.instanceId}`);
    setError(null);
    setNotice(null);
    try {
      let op: PVEOperation;
      if (hostOpModal.mode === "restore_bundle") {
        op = await api<PVEOperation>(`/api/v1/admin/proxmox/bundles/${hostOpModal.bundle.id}/restore`, token, {
          method: "POST",
          body: JSON.stringify({
            target_instance_id: hostOpTargetInst,
            restore_host_config: hostOpIncludeConfig,
            host_layers: hostOpLayers,
            all_guests: false,
            vmids: hostOpSelectedVMIDs,
            target_storage: hostOpTargetStorage,
            storage_map: hostOpStorageMap,
            bridge_map: hostOpBridgeMap,
            vmid_policy: hostOpVMIDPolicy,
            start_after: hostOpStartAfter,
            net_link_down: hostOpNetLinkDown,
            continue_on_error: hostOpContinueOnError,
          }),
        });
      } else {
        op = await api<PVEOperation>(`/api/v1/admin/proxmox/instances/${hostOpModal.instanceId}/migrate`, token, {
          method: "POST",
          body: JSON.stringify({
            target_instance_id: hostOpTargetInst,
            include_host_config: hostOpIncludeConfig,
            include_secrets: hostOpIncludeSecrets,
            host_layers: hostOpLayers,
            all_guests: hostOpSelectedVMIDs.length === 0,
            vmids: hostOpSelectedVMIDs,
            consistency_mode: hostOpConsistency,
            target_storage: hostOpTargetStorage,
            storage_map: hostOpStorageMap,
            bridge_map: hostOpBridgeMap,
            vmid_policy: hostOpVMIDPolicy,
            start_after: hostOpStartAfter,
            net_link_down: hostOpNetLinkDown,
            continue_on_error: hostOpContinueOnError,
          }),
        });
      }
      setOperations((prev) => [op, ...prev]);
      setHostOpModal(null);
      setNotice(tr(`PVE operation queued (${op.total_steps} steps).`, `Operación PVE encolada (${op.total_steps} pasos).`));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not start PVE operation.", "No se pudo iniciar la operación PVE."));
    } finally {
      setBusy(null);
    }
  }

  async function cancelOp(opId: string) {
    setBusy(`op-cancel-${opId}`);
    try {
      const updated = await api<PVEOperation>(`/api/v1/admin/proxmox/operations/${opId}/cancel`, token, { method: "POST" });
      setOperations((prev) => prev.map((o) => (o.id === opId ? updated : o)));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not cancel operation.", "No se pudo cancelar la operación."));
    } finally {
      setBusy(null);
    }
  }

  async function retryOp(opId: string) {
    setBusy(`op-retry-${opId}`);
    try {
      const updated = await api<PVEOperation>(`/api/v1/admin/proxmox/operations/${opId}/retry-failed`, token, { method: "POST" });
      setOperations((prev) => prev.map((o) => (o.id === opId ? updated : o)));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not retry operation.", "No se pudo reintentar la operación."));
    } finally {
      setBusy(null);
    }
  }

  return (
    <div className="mx-auto max-w-6xl px-6 py-8">
      <div className="flex items-start justify-between gap-4">
        <div>
          <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
            {tr("Virtualization", "Virtualización")}
          </p>
          <h1 className="mt-1 font-display text-4xl uppercase tracking-wide text-slate-100">
            Proxmox
          </h1>
          <p className="mt-2 max-w-2xl text-sm text-slate-400">
            {tr(
              "Instances connected via API token. Backup and restore of VMs through the agent installed on the PVE node: link an agent to the instance, choose a storage target (S3 or physical path) and start backups or restore in place or as a new instance.",
              "Instancias conectadas mediante token de API. Copia de seguridad y restauración de VMs a través del agente instalado en el nodo PVE: enlaza un agente a la instancia, elige un destino de almacenamiento (S3 o ruta física) y lanza copias o restaura in situ o como instancia nueva.",
            )}
          </p>
        </div>
        <Button onClick={() => { setShowAdd((v) => !v); setEditingId(null); }}>
          {showAdd ? tr("Close", "Cerrar") : tr("Add instance", "Añadir instancia")}
        </Button>
      </div>

      {notice ? (
        <div className="mt-4 border border-signal/30 bg-signal/5 px-4 py-3 font-mono text-xs text-signal">
          {notice}
        </div>
      ) : null}

      {showAdd ? (
        <form onSubmit={saveInstance} className="panel mt-6 space-y-4 p-5">
          <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
            {editingId ? tr("Edit instance", "Editar instancia") : tr("New instance", "Nueva instancia")}
          </p>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label={tr("Name", "Nombre")} hint={tr("Label in the panel", "Etiqueta en el panel")}>
              <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="pve-home" required />
            </Field>
            <Field label={tr("API URL", "URL de la API")} hint="https://host:8006">
              <Input value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://203.0.113.10:8006" required />
            </Field>
            <Field label={tr("Token user", "Usuario del token")} hint={tr("e.g. root@pam", "p. ej. root@pam")}>
              <Input value={tokenUser} onChange={(e) => setTokenUser(e.target.value)} required />
            </Field>
            <Field label={tr("Token ID", "ID del token")} hint={tr("e.g. bdr", "p. ej. bdr")}>
              <Input value={tokenId} onChange={(e) => setTokenId(e.target.value)} required />
            </Field>
            <Field label={tr("Token secret", "Secreto del token")} hint={editingId ? tr("Empty = keep the current one", "Vacío = conserva el actual") : tr("Stored encrypted (AES-256-GCM)", "Se guarda cifrado (AES-256-GCM)")}>
              <Input
                type="password"
                value={tokenSecret}
                onChange={(e) => setTokenSecret(e.target.value)}
                required={!editingId}
              />
            </Field>
            <Field label={tr("PVE node agent", "Agente del nodo PVE")} hint={tr("Install bdr-agent on the Proxmox node and select it here", "Instala bdr-agent en el nodo Proxmox y selecciónalo aquí")}>
              <select
                value={agentId}
                onChange={(e) => setAgentId(e.target.value)}
                className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
              >
                <option value="">{tr("— no agent (inventory only) —", "— sin agente (solo inventario) —")}</option>
                {agents.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.hostname} ({a.agent_version ?? "?"})
                  </option>
                ))}
              </select>
            </Field>
            <Field label={tr("Verify TLS", "Verificar TLS")} hint={tr("Disabled by default (PVE self-signed certificates)", "Desactivado por defecto (certificados autofirmados de PVE)")}>
              <select
                value={verifyTLS ? "on" : "off"}
                onChange={(e) => setVerifyTLS(e.target.value === "on")}
                className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
              >
                <option value="off">{tr("Do not verify (self-signed)", "No verificar (autofirmado)")}</option>
                <option value="on">{tr("Verify (installed CA)", "Verificar (CA instalada)")}</option>
              </select>
            </Field>
          </div>
          {error ? <ErrorBox message={error} /> : null}
          <div className="flex justify-end gap-2">
            {editingId ? (
              <Button type="button" variant="ghost" onClick={() => { setShowAdd(false); setEditingId(null); }}>
                {tr("Cancel", "Cancelar")}
              </Button>
            ) : null}
            <Button type="submit" loading={busy === "save"}>
              {editingId ? tr("Save changes", "Guardar cambios") : tr("Register instance", "Registrar instancia")}
            </Button>
          </div>
        </form>
      ) : null}

      {error && !showAdd ? <div className="mt-4"><ErrorBox message={error} /></div> : null}

      {operations.length > 0 ? (
        <div className="panel mt-6 p-4">
          <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
            {tr("PVE multi-machine operations", "Operaciones PVE multi-máquina")}
          </p>
          <div className="mt-3 space-y-3">
            {operations.slice(0, 5).map((op) => {
              const pct = op.total_steps > 0 ? Math.round((op.completed_steps / op.total_steps) * 100) : 0;
              const isRunning = op.state === "pending" || op.state === "running";
              const hasFailed = op.steps.some((s) => s.state === "failed" || s.state === "canceled" || s.state === "skipped");
              return (
                <div key={op.id} className="border border-ink-700 bg-ink-900/60 p-3">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="font-mono text-xs text-slate-200">
                      <span className="uppercase text-signal">{op.kind}</span> ·{" "}
                      <span>{op.completed_steps}/{op.total_steps} ({pct}%)</span> ·{" "}
                      <span className={cx(
                        op.state === "succeeded" ? "text-emerald-400" :
                        op.state === "failed" ? "text-alert" :
                        op.state === "partial" ? "text-amber-300" : "text-ice",
                      )}>{op.state}</span>
                    </div>
                    <div className="flex gap-2">
                      {isRunning ? (
                        <Button size="sm" variant="ghost" loading={busy === `op-cancel-${op.id}`} onClick={() => cancelOp(op.id)}>
                          {tr("Cancel", "Cancelar")}
                        </Button>
                      ) : null}
                      {!isRunning && hasFailed ? (
                        <Button size="sm" variant="secondary" loading={busy === `op-retry-${op.id}`} onClick={() => retryOp(op.id)}>
                          {tr("Retry failed", "Reintentar fallidos")}
                        </Button>
                      ) : null}
                    </div>
                  </div>
                  <div className="mt-2 flex flex-wrap gap-1.5">
                    {op.steps.map((s) => (
                      <span key={s.id} title={s.error || s.state} className={cx(
                        "border px-2 py-0.5 font-mono text-[10px]",
                        s.state === "succeeded" ? "border-emerald-500/40 text-emerald-300" :
                        s.state === "failed" ? "border-alert/50 text-alert" :
                        s.state === "running" ? "border-signal/60 text-signal" :
                        "border-ink-700 text-slate-400",
                      )}>
                        {s.kind === "host_config" ? tr("Host Config", "Config Host") : `${s.kind.toUpperCase()} ${s.vmid}${s.target_vmid && s.target_vmid !== s.vmid ? `→${s.target_vmid}` : ""}`} · {s.state}
                      </span>
                    ))}
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      ) : null}

      <div className="mt-8 space-y-6">
        {loading ? (
          <p className="text-sm text-slate-500">{tr("Loading…", "Cargando…")}</p>
        ) : instances.length === 0 ? (
          <p className="text-sm text-slate-500">
            {tr("No instances registered. Add a Proxmox instance with an API token.", "No hay instancias registradas. Añade una instancia de Proxmox con un token de API.")}
          </p>
        ) : (
          instances.map((inst) => {
            const boundAgent = agents.find((a) => a.id === (inst as unknown as { agent_id?: string }).agent_id);
            return (
            <div key={inst.instance_id} className="panel p-5">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div>
                  <h2 className="font-display text-xl uppercase tracking-wide text-slate-100">
                    {inst.name}
                  </h2>
                  <p className="mt-1 font-mono text-[10px] text-slate-500">
                    {inst.url} · {inst.last_check ?? tr("not verified", "sin verificar")} ·{" "}
                    {boundAgent ? (
                      <span className="text-emerald-400">{tr("agent:", "agente:")} {boundAgent.hostname}</span>
                    ) : (
                      <span className="text-alert">{tr("no agent on the node", "sin agente en el nodo")}</span>
                    )}
                  </p>
                </div>
                <div className="flex flex-wrap gap-2">
                  <Button size="sm" variant="ghost" onClick={() => startEdit(inst.instance_id)}>{tr("Edit", "Editar")}</Button>
                  <Button size="sm" variant="secondary"
                    disabled={!boundAgent}
                    onClick={() => openBundleBackupWizard(inst.instance_id)}>
                    {tr("Backup PVE…", "Backup PVE…")}
                  </Button>
                  <Button size="sm" variant="secondary"
                    disabled={!boundAgent || instances.length < 2}
                    onClick={() => openMigratePVEModal(inst.instance_id)}>
                    {tr("Migrate PVE…", "Migrar PVE…")}
                  </Button>
                  <Button size="sm" variant="ghost"
                    loading={busy === `bundles-${inst.instance_id}`}
                    onClick={() => loadBundles(inst.instance_id)}>
                    {tr("Bundles", "Bundles")}
                  </Button>
                  <Button size="sm" variant="secondary"
                    disabled={!boundAgent}
                    loading={busy === `p2v-load-${inst.instance_id}`}
                    onClick={() => openP2VWizard(inst.instance_id)}>
                    {tr("Create VM from image (P2V)", "Crear VM desde imagen (P2V)")}
                  </Button>
                  <Button size="sm" variant="ghost" loading={busy === inst.instance_id}
                    onClick={() => loadVMs(inst.instance_id)}>{tr("View VMs", "Ver VMs")}</Button>
                  <Button size="sm" variant="ghost" loading={busy === inst.instance_id}
                    onClick={() => remove(inst.instance_id)}>{tr("Delete", "Eliminar")}</Button>
                </div>
              </div>

              <div className="mt-3">
                <Field label={tr("VM backup target", "Destino de copias de VMs")} hint={tr("S3 or physical path target where segments and manifests are uploaded", "Destino en S3 o ruta física donde se suben los segmentos y manifiestos")}>
                  <select
                    value={targetSel[inst.instance_id] ?? ""}
                    onChange={(e) => setTargetSel((prev) => ({ ...prev, [inst.instance_id]: e.target.value }))}
                    className="w-full max-w-md border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                  >
                    <option value="">{tr("— choose target —", "— elige destino —")}</option>
                    {targets.map((t) => (
                      <option key={t.id} value={t.id}>
                        {t.name} · {t.kind === "filesystem" ? t.path : `${t.endpoint}/${t.bucket}`}{t.prefix ? "/" + t.prefix : ""}
                      </option>
                    ))}
                  </select>
                </Field>
              </div>

              {vms[inst.instance_id] ? (
                <table className="mt-4 w-full border-collapse text-left">
                  <thead>
                    <tr className="border-b border-ink-700 font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                      <th className="py-2 pr-3">
                        <input
                          type="checkbox"
                          className="accent-signal"
                          aria-label={tr("Select all", "Seleccionar todas")}
                          checked={(vms[inst.instance_id]?.items.length ?? 0) > 0 && (vms[inst.instance_id]?.items ?? []).every((v) => (selectedVMIDs[inst.instance_id] ?? []).includes(v.vmid))}
                          onChange={() => toggleSelectAllVMs(inst.instance_id, (vms[inst.instance_id]?.items ?? []).map((v) => v.vmid))}
                        />
                      </th>
                      <th className="py-2 pr-4">VMID</th>
                      <th className="py-2 pr-4">{tr("Name", "Nombre")}</th>
                      <th className="py-2 pr-4">{tr("Node", "Nodo")}</th>
                      <th className="py-2 pr-4">{tr("Status", "Estado")}</th>
                      <th className="py-2 pr-4">RAM</th>
                      <th className="py-2 pr-4">{tr("Actions", "Acciones")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {vms[inst.instance_id]!.items.map((v) => {
                      const key = `${inst.instance_id}/${v.vmid}`;
                      const list = rps[key];
                      const isLXC = v.type === "lxc";
                      return (
                        <tr key={v.vmid} className="border-b border-ink-800/80 align-top text-sm text-slate-300">
                          <td className="py-2 pr-3">
                            <input
                              type="checkbox"
                              className="accent-signal"
                              checked={(selectedVMIDs[inst.instance_id] ?? []).includes(v.vmid)}
                              onChange={() => toggleVMSelection(inst.instance_id, v.vmid)}
                            />
                          </td>
                          <td className="py-2 pr-4 font-mono text-signal">{v.vmid}</td>
                          <td className="py-2 pr-4">
                            {v.name || "—"}
                            {isLXC ? (
                              <span className="ml-2 border border-ice/40 px-1.5 py-0.5 font-mono text-[9px] uppercase text-ice">LXC</span>
                            ) : null}
                          </td>
                          <td className="py-2 pr-4 font-mono text-xs">{v.node}</td>
                          <td className="py-2 pr-4">
                            <span className={cx("font-mono text-xs",
                              v.status === "running" ? "text-emerald-400" : "text-slate-500")}>
                              {v.status}
                            </span>
                          </td>
                          <td className="py-2 pr-4 font-mono text-xs">{v.mem_mib} MB</td>
                          <td className="py-2 pr-4">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <Button size="sm" variant="secondary"
                                loading={busy === `bk-${inst.instance_id}-${v.vmid}`}
                                onClick={() => backupGuest(inst.instance_id, v.vmid, v.name, v.type, v.status)}>
                                {tr("Backup", "Copia")}
                              </Button>
                              <Button size="sm" variant="ghost"
                                loading={busy === `rps-${key}`}
                                onClick={() => loadRPs(inst.instance_id, v.vmid)}>
                                {tr("Points", "Puntos")}
                              </Button>
                              {!isLXC ? (
                                <Button size="sm" variant="ghost"
                                  disabled={!boundAgent}
                                  onClick={() => openMigrateWizard(inst.instance_id, v.vmid, v.name, v.status)}>
                                  {tr("Migrate", "Migrar")}
                                </Button>
                              ) : null}
                            </div>
                            {list ? (
                              <div className="mt-2 space-y-1.5">
                                {list.items.length === 0 ? (
                                  <p className="font-mono text-[10px] text-slate-600">{tr("no backups yet", "sin copias aún")}</p>
                                ) : (
                                  list.items.map((rp) => (
                                    <div key={rp.id} className="flex flex-wrap items-center gap-2 border border-ink-700 px-2 py-1">
                                      <span className="font-mono text-[10px] text-slate-400">
                                        {rp.created_at?.slice(0, 16).replace("T", " ")} · {Math.round((rp.size_bytes ?? 0) / (1 << 30))} GiB
                                      </span>
                                      <Button size="sm" variant="ghost"
                                        onClick={() => { setRestoreFor({ rp: rp.id, vmid: v.vmid, kind: rp.kind }); setRestoreMode("in_place"); setRestoreTargetInstance(inst.instance_id); }}>
                                        {tr("Restore", "Restaurar")}
                                      </Button>
                                    </div>
                                  ))
                                )}
                              </div>
                            ) : null}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              ) : (
                <p className="mt-3 font-mono text-[10px] text-slate-600">
                  {tr("Press «View VMs» to query the inventory.", "Pulsa «Ver VMs» para consultar el inventario.")}
                </p>
              )}

              {bundles[inst.instance_id] ? (
                <div className="mt-4 border border-ink-700 bg-ink-900/40 p-3">
                  <p className="font-mono text-[10px] uppercase tracking-widest2 text-ice">
                    {tr("PVE full backups (Bundles)", "Backups completos de PVE (Bundles)")}
                  </p>
                  {bundles[inst.instance_id]!.length === 0 ? (
                    <p className="mt-2 font-mono text-xs text-slate-500">{tr("No PVE bundles yet.", "Aún no hay bundles de este PVE.")}</p>
                  ) : (
                    <div className="mt-2 space-y-2">
                      {bundles[inst.instance_id]!.map((b) => (
                        <div key={b.id} className="flex flex-wrap items-center justify-between gap-2 border border-ink-700 bg-ink-950/50 px-3 py-2 text-xs">
                          <div className="font-mono text-slate-300">
                            <span>{b.created_at.slice(0, 16).replace("T", " ")}</span> ·{" "}
                            <span className={cx(b.status === "complete" ? "text-emerald-400" : b.status === "partial" ? "text-amber-300" : "text-slate-400")}>{b.status}</span> ·{" "}
                            <span>{b.host_restore_point_id ? tr("Host Config + ", "Config Host + ") : ""}{b.guests.length} {tr("guests", "máquinas")}</span> ·{" "}
                            <span>{Math.round((b.total_bytes ?? 0) / (1 << 30))} GiB</span>
                          </div>
                          <div className="flex gap-2">
                            <Button size="sm" variant="secondary" onClick={() => openRestoreBundleModal(inst.instance_id, b)}>
                              {tr("Restore to PVE…", "Restaurar en PVE…")}
                            </Button>
                            <Button size="sm" variant="ghost" loading={busy === `del-bundle-${b.id}`} onClick={() => deleteBundle(inst.instance_id, b.id)}>
                              {tr("Delete", "Eliminar")}
                            </Button>
                          </div>
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              ) : null}

              {bundlePromptInst === inst.instance_id ? (
                <div className="mt-4 border border-signal/50 bg-ink-900/70 p-4">
                  <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal">
                    {tr("Backup PVE (Host Config + Selected Guests)", "Backup PVE (Configuración del Host + Máquinas)")} · {inst.name}
                  </p>
                  <div className="mt-3 space-y-2 text-xs text-slate-200">
                    <label className="flex items-center gap-2">
                      <input type="checkbox" checked={bundleIncludeHost} onChange={(e) => setBundleIncludeHost(e.target.checked)} className="accent-signal" />
                      {tr("Include PVE host configuration (/etc/pve, users, ACLs, firewall, storages, config.db)", "Incluir configuración del nodo PVE (/etc/pve, usuarios, ACLs, firewall, storages, config.db)")}
                    </label>
                    {bundleIncludeHost ? (
                      <label className="ml-5 flex items-center gap-2 text-slate-400">
                        <input type="checkbox" checked={bundleIncludeSecrets} onChange={(e) => setBundleIncludeSecrets(e.target.checked)} className="accent-signal" />
                        {tr("Include storage passwords (/etc/pve/priv/storage/*.pw)", "Incluir contraseñas de storages (/etc/pve/priv/storage/*.pw)")}
                      </label>
                    ) : null}
                    <label className="flex items-center gap-2">
                      <input type="checkbox" checked={bundleAllGuests} onChange={(e) => setBundleAllGuests(e.target.checked)} className="accent-signal" />
                      {tr(
                        `Back up ALL VMs & LXC containers (uncheck to use current selection: ${(selectedVMIDs[inst.instance_id] ?? []).length} selected)`,
                        `Respaldar TODAS las VMs y LXC (desmarcar para usar selección actual: ${(selectedVMIDs[inst.instance_id] ?? []).length} seleccionadas)`,
                      )}
                    </label>
                    <label className="flex items-center gap-2">
                      <input type="checkbox" checked={bundleContinueOnError} onChange={(e) => setBundleContinueOnError(e.target.checked)} className="accent-signal" />
                      {tr("Continue with remaining machines if one fails", "Continuar con el resto si falla una máquina")}
                    </label>
                    <div className="pt-1">
                      <Field label={tr("VM consistency mode", "Modo de consistencia de VMs")}>
                        <select
                          value={bundleConsistency}
                          onChange={(e) => setBundleConsistency(e.target.value as "snapshot" | "shutdown")}
                          className="w-full max-w-xs border border-ink-600 bg-ink-900 px-3 py-1.5 text-xs text-slate-200"
                        >
                          <option value="snapshot">{tr("Hot snapshot (keep running)", "Snapshot en caliente (sin apagar)")}</option>
                          <option value="shutdown">{tr("Cold shutdown (clean stop & restart)", "Apagar para backup en frío")}</option>
                        </select>
                      </Field>
                    </div>
                  </div>
                  <div className="mt-4 flex justify-end gap-2">
                    <Button variant="ghost" onClick={() => setBundlePromptInst(null)}>{tr("Cancel", "Cancelar")}</Button>
                    <Button loading={busy === `bk-bundle-${inst.instance_id}`} onClick={() => submitBundleBackup(inst.instance_id)}>
                      {tr("Start PVE backup", "Iniciar backup de PVE")}
                    </Button>
                  </div>
                </div>
              ) : null}

              {hostOpModal && hostOpModal.instanceId === inst.instance_id ? (() => {
                const isRestore = hostOpModal.mode === "restore_bundle";
                const guestChoices = isRestore
                  ? hostOpModal.bundle.guests.filter((g) => Boolean(g.restore_point_id)).map((g) => ({ vmid: g.vmid, name: g.name, type: g.type }))
                  : (vms[inst.instance_id]?.items ?? []).map((v) => ({ vmid: v.vmid, name: v.name, type: v.type }));
                const srcStorages = isRestore
                  ? Array.from(new Set(hostOpModal.bundle.guests.flatMap((g) => g.source_storages ?? [])))
                  : hostOpSrcStorages.map((s) => s.storage);
                const srcBridges = isRestore
                  ? Array.from(new Set([...(hostOpModal.bundle.source_bridges ?? []), ...hostOpModal.bundle.guests.flatMap((g) => g.source_bridges ?? [])]))
                  : hostOpSrcBridges.map((b) => b.name);

                return (
                  <div className="mt-4 border border-ice/50 bg-ink-900/80 p-4">
                    <div className="flex items-start justify-between gap-2">
                      <div>
                        <p className="font-mono text-[10px] uppercase tracking-widest2 text-ice">
                          {isRestore
                            ? tr("Restore PVE Bundle to Destination PVE", "Restaurar Bundle PVE en Destino")
                            : tr("Direct PVE → PVE Migration (Host + Guests)", "Migración Directa PVE → PVE (Host + Máquinas)")}
                        </p>
                      </div>
                      <Button size="sm" variant="ghost" onClick={() => setHostOpModal(null)}>{tr("Close", "Cerrar")}</Button>
                    </div>

                    <div className="mt-3 grid gap-3 sm:grid-cols-2">
                      <Field label={tr("Destination PVE instance", "Instancia PVE destino")}>
                        <select
                          value={hostOpTargetInst}
                          onChange={(e) => setHostOpTargetInst(e.target.value)}
                          className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200"
                        >
                          <option value="">{tr("— choose destination PVE —", "— elige PVE destino —")}</option>
                          {instances.filter((i) => isRestore || i.instance_id !== inst.instance_id).map((i) => (
                            <option key={i.instance_id} value={i.instance_id}>{i.name} ({i.url})</option>
                          ))}
                        </select>
                      </Field>
                      <Field label={tr("Default destination storage", "Storage destino por defecto")}>
                        {hostOpDstStorages.length > 0 ? (
                          <select
                            value={hostOpTargetStorage}
                            onChange={(e) => setHostOpTargetStorage(e.target.value)}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200"
                          >
                            {hostOpDstStorages.map((s) => (
                              <option key={s.storage} value={s.storage}>
                                {s.storage} ({s.type}) · {Math.round((s.avail ?? 0) / (1 << 30))} GiB {tr("free", "libres")}
                              </option>
                            ))}
                          </select>
                        ) : (
                          <Input value={hostOpTargetStorage} onChange={(e) => setHostOpTargetStorage(e.target.value)} placeholder="local-lvm" />
                        )}
                      </Field>
                      <Field label={tr("VMID conflict policy", "Política de VMID")}>
                        <select
                          value={hostOpVMIDPolicy}
                          onChange={(e) => setHostOpVMIDPolicy(e.target.value as "preserve_or_auto" | "preserve_or_fail" | "auto")}
                          className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200"
                        >
                          <option value="preserve_or_auto">{tr("Keep VMID if free, auto on conflict", "Conservar VMID si está libre (auto si existe)")}</option>
                          <option value="preserve_or_fail">{tr("Keep VMID strictly (fail on conflict)", "Conservar VMID siempre (fallar si existe)")}</option>
                          <option value="auto">{tr("Always assign next free VMID", "Asignar siempre siguiente VMID libre")}</option>
                        </select>
                      </Field>
                      {!isRestore ? (
                        <Field label={tr("Consistency mode", "Modo de consistencia")}>
                          <select
                            value={hostOpConsistency}
                            onChange={(e) => setHostOpConsistency(e.target.value as "shutdown" | "snapshot")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200"
                          >
                            <option value="shutdown">{tr("Cold shutdown (recommended)", "Apagado en frío (recomendado)")}</option>
                            <option value="snapshot">{tr("Hot snapshot (keep running)", "Snapshot en caliente")}</option>
                          </select>
                        </Field>
                      ) : null}
                    </div>

                    <div className="mt-3 border border-ink-700 bg-ink-950/50 p-3 text-xs text-slate-300">
                      <label className="flex items-center gap-2 font-medium text-slate-100">
                        <input type="checkbox" checked={hostOpIncludeConfig} onChange={(e) => setHostOpIncludeConfig(e.target.checked)} className="accent-signal" />
                        {isRestore
                          ? tr("Restore PVE host configuration layers", "Restaurar capas de configuración del host PVE")
                          : tr("Migrate PVE host configuration layers", "Migrar capas de configuración del host PVE")}
                      </label>
                      {hostOpIncludeConfig ? (
                        <div className="mt-2 grid gap-1.5 pl-5 sm:grid-cols-2">
                          <label className="flex items-center gap-2">
                            <input type="checkbox" checked={hostOpLayers.users_acls} onChange={(e) => setHostOpLayers((l) => ({ ...l, users_acls: e.target.checked }))} className="accent-signal" />
                            {tr("Users, roles & ACLs", "Usuarios, roles y ACLs")}
                          </label>
                          <label className="flex items-center gap-2">
                            <input type="checkbox" checked={hostOpLayers.firewall} onChange={(e) => setHostOpLayers((l) => ({ ...l, firewall: e.target.checked }))} className="accent-signal" />
                            {tr("Firewall (cluster, host & guests)", "Firewall (clúster, host y máquinas)")}
                          </label>
                          <label className="flex items-center gap-2">
                            <input type="checkbox" checked={hostOpLayers.datacenter} onChange={(e) => setHostOpLayers((l) => ({ ...l, datacenter: e.target.checked }))} className="accent-signal" />
                            {tr("Datacenter & CPU models", "Datacenter y modelos CPU")}
                          </label>
                          <label className="flex items-center gap-2">
                            <input type="checkbox" checked={hostOpLayers.remote_storages} onChange={(e) => setHostOpLayers((l) => ({ ...l, remote_storages: e.target.checked }))} className="accent-signal" />
                            {tr("Remote storages (NFS/SMB/PBS) safe merge", "Storages remotos (NFS/SMB/PBS) merge seguro")}
                          </label>
                          <label className="flex items-center gap-2">
                            <input type="checkbox" checked={hostOpLayers.sdn} onChange={(e) => setHostOpLayers((l) => ({ ...l, sdn: e.target.checked }))} className="accent-signal" />
                            SDN
                          </label>
                          <label className="flex items-center gap-2">
                            <input type="checkbox" checked={hostOpLayers.backup_jobs} onChange={(e) => setHostOpLayers((l) => ({ ...l, backup_jobs: e.target.checked }))} className="accent-signal" />
                            {tr("PVE backup jobs (jobs.cfg)", "Tareas de backup PVE (jobs.cfg)")}
                          </label>
                        </div>
                      ) : null}
                      <p className="mt-2 font-mono text-[10px] text-amber-300/90">
                        {tr(
                          "Management network (/etc/network/interfaces) and local storages are never overwritten; staged safely in /var/backups/bdr-pve-restore/ with automatic pre-restore rollback.",
                          "La red de gestión (/etc/network/interfaces) y los storages locales nunca se sobrescriben; se depositan en /var/backups/bdr-pve-restore/ con rollback automático previo.",
                        )}
                      </p>
                    </div>

                    {srcStorages.length > 0 || srcBridges.length > 0 ? (
                      <div className="mt-3 grid gap-3 sm:grid-cols-2">
                        {srcStorages.length > 0 ? (
                          <div className="border border-ink-700 p-2.5 text-xs">
                            <p className="font-mono text-[10px] uppercase text-slate-400">{tr("Storage remapping", "Remapeo de storages")}</p>
                            {srcStorages.map((stName) => (
                              <div key={stName} className="mt-1.5 flex items-center gap-2">
                                <span className="w-24 font-mono text-slate-300">{stName} →</span>
                                <select
                                  value={hostOpStorageMap[stName] ?? ""}
                                  onChange={(e) => setHostOpStorageMap((m) => ({ ...m, [stName]: e.target.value }))}
                                  className="flex-1 border border-ink-600 bg-ink-900 px-2 py-1 text-xs text-slate-200"
                                >
                                  <option value="">{tr(`Default (${hostOpTargetStorage || "auto"})`, `Por defecto (${hostOpTargetStorage || "auto"})`)}</option>
                                  {hostOpDstStorages.map((ds) => (
                                    <option key={ds.storage} value={ds.storage}>{ds.storage}</option>
                                  ))}
                                </select>
                              </div>
                            ))}
                          </div>
                        ) : null}
                        {srcBridges.length > 0 ? (
                          <div className="border border-ink-700 p-2.5 text-xs">
                            <p className="font-mono text-[10px] uppercase text-slate-400">{tr("Network bridge remapping", "Remapeo de puentes de red")}</p>
                            {srcBridges.map((br) => (
                              <div key={br} className="mt-1.5 flex items-center gap-2">
                                <span className="w-24 font-mono text-slate-300">{br} →</span>
                                <select
                                  value={hostOpBridgeMap[br] ?? ""}
                                  onChange={(e) => setHostOpBridgeMap((m) => ({ ...m, [br]: e.target.value }))}
                                  className="flex-1 border border-ink-600 bg-ink-900 px-2 py-1 text-xs text-slate-200"
                                >
                                  <option value="">{tr("Keep original", "Mantener original")}</option>
                                  {hostOpDstBridges.map((db) => (
                                    <option key={db.name} value={db.name}>{db.name}{db.cidr ? ` (${db.cidr})` : ""}</option>
                                  ))}
                                </select>
                              </div>
                            ))}
                          </div>
                        ) : null}
                      </div>
                    ) : null}

                    {guestChoices.length > 0 ? (
                      <div className="mt-3 border border-ink-700 p-2.5 text-xs">
                        <p className="font-mono text-[10px] uppercase text-slate-400">
                          {tr("Machines to include", "Máquinas a incluir")} ({hostOpSelectedVMIDs.length}/{guestChoices.length})
                        </p>
                        <div className="mt-1.5 flex flex-wrap gap-2">
                          {guestChoices.map((g) => {
                            const checked = hostOpSelectedVMIDs.includes(g.vmid);
                            return (
                              <label key={g.vmid} className="flex items-center gap-1.5 border border-ink-700 px-2 py-1 text-slate-300">
                                <input
                                  type="checkbox"
                                  checked={checked}
                                  onChange={() => setHostOpSelectedVMIDs((prev) => checked ? prev.filter((id) => id !== g.vmid) : [...prev, g.vmid])}
                                  className="accent-signal"
                                />
                                <span className="font-mono">{g.vmid}</span> {g.name}
                              </label>
                            );
                          })}
                        </div>
                      </div>
                    ) : null}

                    <div className="mt-3 flex flex-wrap gap-4 text-xs text-slate-300">
                      <label className="flex items-center gap-2">
                        <input type="checkbox" checked={hostOpStartAfter} onChange={(e) => setHostOpStartAfter(e.target.checked)} className="accent-signal" />
                        {tr("Start machines after completion", "Arrancar máquinas al terminar")}
                      </label>
                      <label className="flex items-center gap-2">
                        <input type="checkbox" checked={hostOpNetLinkDown} onChange={(e) => setHostOpNetLinkDown(e.target.checked)} className="accent-signal" />
                        {tr("Disconnect NICs (link_down)", "Desconectar NICs (link_down)")}
                      </label>
                      <label className="flex items-center gap-2">
                        <input type="checkbox" checked={hostOpContinueOnError} onChange={(e) => setHostOpContinueOnError(e.target.checked)} className="accent-signal" />
                        {tr("Continue if a machine fails", "Continuar si falla una máquina")}
                      </label>
                    </div>

                    <div className="mt-4 flex justify-end gap-2">
                      <Button variant="ghost" onClick={() => setHostOpModal(null)}>{tr("Cancel", "Cancelar")}</Button>
                      <Button
                        disabled={!hostOpTargetInst || (!hostOpIncludeConfig && hostOpSelectedVMIDs.length === 0)}
                        loading={busy === `hostop-${inst.instance_id}`}
                        onClick={submitHostOp}
                      >
                        {isRestore ? tr("Start bundle restore", "Iniciar restauración") : tr("Start PVE migration", "Iniciar migración PVE")}
                      </Button>
                    </div>
                  </div>
                );
              })() : null}

              {p2vInstanceId === inst.instance_id ? (
                <form onSubmit={launchP2VRestore} className="mt-4 border border-ice/40 bg-ink-900/60 p-4">
                  <div className="flex items-start justify-between gap-3">
                    <div>
                      <p className="font-mono text-[10px] uppercase tracking-widest2 text-ice">
                        {tr("P2V · Create a new VM from an image / VSS backup", "P2V · Crear una VM nueva desde una imagen / copia VSS")}
                      </p>
                      <p className="mt-1 text-xs text-slate-400">
                        {tr("Create a virtual machine on", "Crea una máquina virtual en")}{" "}
                        <strong className="text-slate-200">{inst.name}</strong>{" "}
                        {tr("and write the disks of the chosen restore point (including Windows images with VSS and folder exclusions).", "y escribe los discos del punto de restauración elegido (incluye imágenes de Windows con VSS y exclusiones de carpetas).")}
                      </p>
                    </div>
                    <Button type="button" size="sm" variant="ghost" onClick={() => setP2vInstanceId(null)}>{tr("Close", "Cerrar")}</Button>
                  </div>

                  {imageRPs.length === 0 ? (
                    <p className="mt-3 font-mono text-xs text-alert">
                      {tr("No full-machine image restore points (kind=image) available yet.", "Aún no hay puntos de restauración de imagen de máquina completa (kind=image).")}
                    </p>
                  ) : (
                    <>
                      <div className="mt-4 grid gap-3 sm:grid-cols-2">
                        <Field label={tr("Machine image to restore", "Imagen de máquina a restaurar")}>
                          <select
                            value={p2vRpId}
                            onChange={(e) => {
                              setP2vRpId(e.target.value);
                              applyP2VDefaultsForRP(e.target.value, imageRPs);
                            }}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            {imageRPs.map((rp) => (
                              <option key={rp.id} value={rp.id}>
                                {(rp.hostname || rp.agent_id.slice(0, 8))} · {rp.created_at.slice(0, 16).replace("T", " ")} · {Math.round((rp.size_bytes ?? 0) / (1 << 30))} GiB ({rp.consistency})
                              </option>
                            ))}
                          </select>
                        </Field>
                        <Field label={tr("Destination storage in Proxmox", "Almacenamiento de destino en Proxmox")} hint={tr("Only storages that support disks (images)", "Solo almacenamientos que admiten discos (images)")}>
                          <select
                            value={p2vStorage}
                            onChange={(e) => setP2vStorage(e.target.value)}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                            required
                          >
                            {(pveStorages[inst.instance_id] ?? []).length === 0 ? (
                              <option value="">{tr("No image storages detected", "No se detectaron almacenamientos de imágenes")}</option>
                            ) : (
                              (pveStorages[inst.instance_id] ?? []).map((st) => (
                                <option key={st.storage} value={st.storage}>
                                  {st.storage} ({st.type}) · {Math.round((st.avail ?? 0) / (1 << 30))} {tr("GiB free", "GiB libres")}
                                </option>
                              ))
                            )}
                          </select>
                        </Field>
                        <Field label={tr("New VM name", "Nombre de la VM nueva")}>
                          <Input value={p2vName} onChange={(e) => setP2vName(e.target.value)} placeholder="win11-pve" required />
                        </Field>
                        <Field label={tr("VMID (optional)", "VMID (opcional)")} hint={tr("Empty = next free ID on the node", "Vacío = el siguiente ID libre del nodo")}>
                          <Input value={p2vVMID} onChange={(e) => setP2vVMID(e.target.value)} placeholder="120" inputMode="numeric" />
                        </Field>
                        <Field label={tr("CPU (cores)", "CPU (núcleos)")}>
                          <Input type="number" min={1} max={64} value={p2vCores} onChange={(e) => setP2vCores(e.target.value)} />
                        </Field>
                        <Field label={tr("RAM (MiB)", "RAM (MiB)")}>
                          <Input type="number" min={512} step={512} value={p2vMemoryMiB} onChange={(e) => setP2vMemoryMiB(e.target.value)} />
                        </Field>
                        <Field label={tr("Disk bus", "Bus del disco")} hint={tr("SATA boots Windows without prior VirtIO drivers", "SATA arranca Windows sin drivers VirtIO previos")}>
                          <select
                            value={p2vDiskBus}
                            onChange={(e) => setP2vDiskBus(e.target.value as "sata" | "scsi")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="sata">{tr("SATA (recommended for physical Windows → VM)", "SATA (recomendado para Windows físico → VM)")}</option>
                            <option value="scsi">{tr("VirtIO SCSI (Linux or Windows with VirtIO installed)", "VirtIO SCSI (Linux o Windows con VirtIO instalado)")}</option>
                          </select>
                        </Field>
                        <Field label={tr("Network bridge", "Puente de red")}>
                          <Input value={p2vNetBridge} onChange={(e) => setP2vNetBridge(e.target.value)} placeholder="vmbr0" />
                        </Field>
                        <Field label={tr("Firmware", "Firmware")}>
                          <select
                            value={p2vFirmware}
                            onChange={(e) => setP2vFirmware(e.target.value as "auto" | "uefi" | "bios")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="auto">{tr("Automatic (detect from image)", "Automático (detectar desde la imagen)")}</option>
                            <option value="uefi">{tr("UEFI (OVMF + ESP)", "UEFI (OVMF + ESP)")}</option>
                            <option value="bios">{tr("Legacy BIOS (SeaBIOS)", "BIOS legacy (SeaBIOS)")}</option>
                          </select>
                        </Field>
                      </div>

                      <div className="mt-4 grid gap-2 sm:grid-cols-2">
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vNetLinkDown} onChange={(e) => setP2vNetLinkDown(e.target.checked)} className="accent-signal" />
                          {tr("Start with network disconnected (avoids IP/AD conflict)", "Arrancar con la red desconectada (evita conflictos de IP/AD)")}
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vTPM} onChange={(e) => setP2vTPM(e.target.checked)} className="accent-signal" />
                          {tr("Add vTPM 2.0 (recommended on Windows 11/Server)", "Añadir vTPM 2.0 (recomendado en Windows 11/Server)")}
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vSecureBoot} onChange={(e) => setP2vSecureBoot(e.target.checked)} disabled={p2vFirmware === "bios"} className="accent-signal" />
                          {tr("Secure Boot (preinstalled Microsoft keys)", "Secure Boot (claves de Microsoft preinstaladas)")}
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vVerify} onChange={(e) => setP2vVerify(e.target.checked)} className="accent-signal" />
                          {tr("Verify disks bit-for-bit (SHA-256) before booting", "Verificar los discos bit a bit (SHA-256) antes de arrancar")}
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vStart} onChange={(e) => setP2vStart(e.target.checked)} className="accent-signal" />
                          {tr("Start the VM automatically when finished", "Arrancar la VM automáticamente al terminar")}
                        </label>
                      </div>

                      <div className="mt-4 flex justify-end gap-2">
                        <Button type="button" variant="ghost" onClick={() => setP2vInstanceId(null)}>{tr("Cancel", "Cancelar")}</Button>
                        <Button type="submit" loading={busy === `p2v-go-${inst.instance_id}`} disabled={!p2vStorage || !p2vRpId}>
                          {tr("Create VM and restore", "Crear VM y restaurar")}
                        </Button>
                      </div>
                    </>
                  )}
                </form>
              ) : null}

              {backupPrompt && backupPrompt.instanceId === inst.instance_id ? (
                <div className="mt-4 border border-signal/50 bg-ink-900/70 p-4">
                  <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal">
                    {tr("Running VM backup", "Copia de VM encendida")} · VM {backupPrompt.vmid} ({backupPrompt.name || tr("unnamed", "sin nombre")})
                  </p>
                  <p className="mt-1 text-xs text-slate-400">
                    {tr("The VM is currently running. Choose how to capture a consistent disk image:", "La VM está encendida. Elige cómo capturar una imagen de disco consistente:")}
                  </p>
                  <div className="mt-3 space-y-2 text-xs text-slate-200">
                    <label className="flex cursor-pointer items-start gap-2 border border-ink-700 bg-ink-950/60 p-2.5">
                      <input
                        type="radio"
                        name={`consistency-${inst.instance_id}`}
                        checked={backupConsistency === "snapshot"}
                        onChange={() => setBackupConsistency("snapshot")}
                        className="mt-0.5 accent-signal"
                      />
                      <span>
                        <strong className="text-slate-100">{tr("Hot snapshot (fsfreeze + qm snapshot)", "Snapshot en caliente (fsfreeze + qm snapshot)")}</strong>
                        <span className="mt-0.5 block text-slate-400">
                          {tr("Keeps the VM running.", "Mantiene la VM encendida.")} {tr("Checks storage free space first; if the storage does not support snapshots (no thin-provisioning) or lacks headroom, continues with an explicit", "Comprueba primero el espacio libre del almacenamiento; si este no admite snapshots (sin thin-provisioning) o no tiene margen, continúa con un aviso explícito de")} <code className="text-signal">live_unquiesced</code> {tr("warning.", ".")}
                        </span>
                      </span>
                    </label>
                    <label className="flex cursor-pointer items-start gap-2 border border-ink-700 bg-ink-950/60 p-2.5">
                      <input
                        type="radio"
                        name={`consistency-${inst.instance_id}`}
                        checked={backupConsistency === "shutdown"}
                        onChange={() => setBackupConsistency("shutdown")}
                        className="mt-0.5 accent-signal"
                      />
                      <span>
                        <strong className="text-slate-100">{tr("Shut down VM for cold backup", "Apagar la VM para backup en frío")}</strong>
                        <span className="mt-0.5 block text-slate-400">
                          {tr("Cleanly shuts down the VM (", "Apaga la VM de forma limpia (")}<code className="text-signal">qm shutdown</code>{tr("), captures the disks completely at rest (0 extra snapshot space), and starts the VM again when finished.", "), captura los discos completamente en reposo (0 espacio extra de snapshot) y vuelve a arrancarla al terminar.")}
                        </span>
                      </span>
                    </label>
                  </div>
                  <div className="mt-3 flex justify-end gap-2">
                    <Button variant="ghost" onClick={() => setBackupPrompt(null)}>{tr("Cancel", "Cancelar")}</Button>
                    <Button
                      loading={busy === `bk-${backupPrompt.instanceId}-${backupPrompt.vmid}`}
                      onClick={() => backupGuest(backupPrompt.instanceId, backupPrompt.vmid, backupPrompt.name, "qemu", "running", backupConsistency)}
                    >
                      {tr("Start backup", "Iniciar copia")}
                    </Button>
                  </div>
                </div>
              ) : null}

              {restoreFor ? (
                <div className="mt-4 border border-ink-600 bg-ink-900/50 p-4">
                  <p className="font-mono text-[10px] uppercase tracking-widest2 text-slate-400">
                    {tr("Restore", "Restaurar")} {restoreFor.kind === "lxc" ? tr("LXC container", "contenedor LXC") : tr("VM", "VM")} {restoreFor.vmid}
                  </p>
                  <div className="mt-3 grid gap-3 sm:grid-cols-2">
                    <Field label={tr("Mode", "Modo")}>
                      <select
                        value={restoreMode}
                        onChange={(e) => setRestoreMode(e.target.value as "in_place" | "new")}
                        className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                      >
                        {restoreFor.kind === "lxc" ? (
                          <>
                            <option value="in_place">{tr("In place (destroys and restores the container)", "In situ (destruye y restaura el contenedor)")}</option>
                            <option value="new">{tr("New container (creates a CT with the same configuration)", "Contenedor nuevo (crea un CT con la misma configuración)")}</option>
                          </>
                        ) : (
                          <>
                            <option value="in_place">{tr("In place (overwrites the VM disks)", "In situ (sobrescribe los discos de la VM)")}</option>
                            <option value="new">{tr("New instance (creates the VM with the same configuration)", "Instancia nueva (crea la VM con la misma configuración)")}</option>
                          </>
                        )}
                      </select>
                    </Field>
                    <Field label={tr("Destination instance", "Instancia de destino")}>
                      <select
                        value={restoreTargetInstance}
                        onChange={(e) => setRestoreTargetInstance(e.target.value)}
                        className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                      >
                        {instances.map((i) => (
                          <option key={i.instance_id} value={i.instance_id}>{i.name}</option>
                        ))}
                      </select>
                    </Field>
                    {restoreMode === "new" ? (
                      <>
                      <Field label={restoreFor.kind === "lxc" ? tr("New CT hostname", "Hostname del CT nuevo") : tr("New VM name", "Nombre de la VM nueva")}>
                        <Input value={restoreName} onChange={(e) => setRestoreName(e.target.value)}
                          placeholder={restoreFor.kind === "lxc" ? "web-restored" : "win11-restored"} />
                      </Field>
                      <Field label={tr("VMID (optional)", "VMID (opcional)")} hint={tr("Empty = the node picks the next free one", "Vacío = el nodo elige el siguiente libre")}>
                        <Input value={restoreVMID} onChange={(e) => setRestoreVMID(e.target.value)}
                          placeholder="110" inputMode="numeric" />
                      </Field>
                      <Field label={tr("Storage / volume", "Storage / volumen")} hint={tr(
                        "Where the disks (and efidisk/tpmstate) are created. Empty = the original storage from the manifest.",
                        "Dónde se crean los discos (y efidisk/tpmstate). Vacío = el storage original del manifiesto.",
                      )}>
                        {restoreStorages.length ? (
                          <select
                            value={restoreStorage}
                            onChange={(e) => setRestoreStorage(e.target.value)}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="">{tr("— original from manifest —", "— el original del manifiesto —")}</option>
                            {restoreStorages.map((s) => (
                              <option key={s.storage} value={s.storage}>
                                {s.storage} ({s.type}) · {s.avail >= 1 << 30 ? `${(s.avail / (1 << 30)).toFixed(0)} GiB` : `${(s.avail / (1 << 20)).toFixed(0)} MB`} {tr("free", "libres")}
                              </option>
                            ))}
                          </select>
                        ) : (
                          <Input value={restoreStorage} onChange={(e) => setRestoreStorage(e.target.value)} placeholder="local-lvm" />
                        )}
                      </Field>
                      </>
                    ) : null}
                  </div>
                  <p className="mt-2 text-xs text-slate-500">
                    {restoreFor.kind === "lxc" ? (
                      <>{tr("The restore downloads the vzdump file verifying SHA-256 per segment and restores it with", "La restauración descarga el fichero vzdump verificando SHA-256 por segmento y lo restaura con")} <code className="text-signal">pct restore</code>. {tr("In place it stops, destroys and restores the container with the backup config; in new mode it creates a CT with the hostname, memory, network and rootfs from the manifest.", "In situ detiene, destruye y restaura el contenedor con la configuración del backup; en modo nuevo crea un CT con el hostname, la memoria, la red y el rootfs del manifiesto.")}</>
                    ) : (
                      <>{tr("The restore stops the VM (in place), rewrites the disks verifying SHA-256 and boots it. In new mode, it creates the VM with cores, RAM, BIOS, network and disks from the manifest.", "La restauración apaga la VM (in situ), reescribe los discos verificando SHA-256 y la arranca. En modo nuevo, crea la VM con los núcleos, la RAM, la BIOS, la red y los discos del manifiesto.")}</>
                    )}
                  </p>
                  <label className="mt-3 flex items-center gap-2 text-xs text-slate-300">
                    <input
                      type="checkbox"
                      checked={restoreVerify}
                      onChange={(e) => setRestoreVerify(e.target.checked)}
                      className="accent-signal"
                    />
                    {tr("Verify disks bit-for-bit before booting (SHA-256 on the destination disk)", "Verificar los discos bit a bit antes de arrancar (SHA-256 sobre el disco de destino)")}
                  </label>
                  <div className="mt-3 flex justify-end gap-2">
                    <Button variant="ghost" onClick={() => setRestoreFor(null)}>{tr("Close", "Cerrar")}</Button>
                    <Button loading={busy === `rs-${restoreFor.rp}`}
                      onClick={() => restoreVM(restoreTargetInstance, restoreFor.vmid, restoreFor.rp, restoreMode)}>
                      {tr("Restore", "Restaurar")}
                    </Button>
                  </div>
                </div>
              ) : null}

              {migrateFor && migrateFor.instanceId === inst.instance_id ? (
                <div className="mt-4 border border-ice/40 bg-ink-850 p-4">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <p className="font-mono text-xs uppercase tracking-widest2 text-ice">
                      {tr("Direct VM migration (without backup storage)", "Migración directa de VM (sin pasar por storage)")} · VM {migrateFor.vmid} ({migrateFor.name})
                    </p>
                    <Button size="sm" variant="ghost" onClick={() => setMigrateFor(null)}>
                      {tr("Close", "Cerrar")}
                    </Button>
                  </div>

                  <div className="mt-3 grid gap-3 md:grid-cols-3">
                    <Field label={tr("Target hypervisor", "Hipervisor destino")}>
                      <select
                        value={migrateTargetKind}
                        onChange={(e) => {
                          const kind = e.target.value as "vmware" | "proxmox";
                          setMigrateTargetKind(kind);
                          if (kind === "vmware") {
                            setMigrateTargetInstance(vmwareInstances[0]?.id ?? "");
                          } else {
                            const other = instances.find((i) => i.instance_id !== inst.instance_id) ?? instances[0];
                            setMigrateTargetInstance(other?.instance_id ?? "");
                          }
                        }}
                        className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                      >
                        <option value="vmware">VMware (ESXi / vCenter)</option>
                        <option value="proxmox">Proxmox VE</option>
                      </select>
                    </Field>

                    <Field label={tr("Target instance", "Instancia destino")}>
                      <select
                        value={migrateTargetInstance}
                        onChange={(e) => setMigrateTargetInstance(e.target.value)}
                        className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                      >
                        <option value="">{tr("— choose target —", "— elige destino —")}</option>
                        {migrateTargetKind === "vmware"
                          ? vmwareInstances.map((v) => (
                              <option key={v.id} value={v.id}>{v.name} ({v.type || "vmware"})</option>
                            ))
                          : instances.map((i) => (
                              <option key={i.instance_id} value={i.instance_id}>{i.name}</option>
                            ))}
                      </select>
                    </Field>

                    <Field label={tr("Consistency mode", "Modo de consistencia")}>
                      <select
                        value={migrateConsistency}
                        onChange={(e) => setMigrateConsistency(e.target.value as "shutdown" | "snapshot")}
                        className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                      >
                        <option value="shutdown">{tr("Cold (shut down source VM)", "En frío (apagar VM origen)")}</option>
                        <option value="snapshot">{tr("Snapshot (no downtime on source)", "Snapshot (sin corte en origen)")}</option>
                      </select>
                    </Field>

                    <Field label={tr("Target VM name", "Nombre en destino")}>
                      <Input value={migrateTargetName} onChange={(e) => setMigrateTargetName(e.target.value)} placeholder="vm-migrated" />
                    </Field>

                    {migrateTargetKind === "vmware" ? (
                      <>
                        <Field label={tr("Target datastore", "Datastore destino")}>
                          {vmwareInv?.datastores?.length ? (
                            <select
                              value={migrateVMwareDatastore}
                              onChange={(e) => setMigrateVMwareDatastore(e.target.value)}
                              className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                            >
                              {vmwareInv.datastores.map((ds) => (
                                <option key={ds.moref_id} value={ds.moref_id}>
                                  {ds.name} ({ds.type ?? "VMFS"}) · {Math.round((ds.free_bytes ?? 0) / (1 << 30))} GiB {tr("free", "libres")}
                                </option>
                              ))}
                            </select>
                          ) : (
                            <Input value={migrateVMwareDatastore} onChange={(e) => setMigrateVMwareDatastore(e.target.value)} placeholder="datastore1" />
                          )}
                        </Field>
                        <Field label={tr("Disk controller", "Controladora de disco")}>
                          <select
                            value={migrateVMwareController}
                            onChange={(e) => setMigrateVMwareController(e.target.value as "lsilogicsas" | "pvscsi" | "sata")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="lsilogicsas">LSI Logic SAS ({tr("recommended", "recomendado")})</option>
                            <option value="sata">SATA / AHCI ({tr("Windows fallback", "salvavidas Windows")})</option>
                            <option value="pvscsi">VMware Paravirtual (PVSCSI)</option>
                          </select>
                        </Field>
                        <Field label={tr("Target network", "Red destino")}>
                          {vmwareInv?.networks?.length ? (
                            <select
                              value={migrateVMwareNetwork}
                              onChange={(e) => setMigrateVMwareNetwork(e.target.value)}
                              className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                            >
                              {vmwareInv.networks.filter((n) => Boolean(n.name)).map((n) => (
                                <option key={n.moref_id || n.name} value={n.name!}>{n.name}</option>
                              ))}
                            </select>
                          ) : (
                            <Input value={migrateVMwareNetwork} onChange={(e) => setMigrateVMwareNetwork(e.target.value)} placeholder="VM Network" />
                          )}
                        </Field>
                        <Field label="Firmware">
                          <select
                            value={migrateVMwareFirmware}
                            onChange={(e) => setMigrateVMwareFirmware(e.target.value as "" | "bios" | "efi")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="">{tr("Auto (from source config)", "Automático (según origen)")}</option>
                            <option value="bios">BIOS</option>
                            <option value="efi">UEFI / EFI</option>
                          </select>
                        </Field>
                        <Field label={tr("vCPU / RAM MiB (optional)", "vCPU / RAM MiB (opcional)")}>
                          <div className="flex gap-2">
                            <Input value={migrateVMwareCores} onChange={(e) => setMigrateVMwareCores(e.target.value)} placeholder="vCPU" inputMode="numeric" />
                            <Input value={migrateVMwareMemoryMiB} onChange={(e) => setMigrateVMwareMemoryMiB(e.target.value)} placeholder="MiB" inputMode="numeric" />
                          </div>
                        </Field>
                      </>
                    ) : (
                      <>
                        <Field label={tr("Target storage", "Storage destino")}>
                          {migratePVEStorages.length ? (
                            <select
                              value={migratePVEStorage}
                              onChange={(e) => setMigratePVEStorage(e.target.value)}
                              className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                            >
                              {migratePVEStorages.map((s) => (
                                <option key={s.storage} value={s.storage}>
                                  {s.storage} ({s.type}) · {Math.round(s.avail / (1 << 30))} GiB {tr("free", "libres")}
                                </option>
                              ))}
                            </select>
                          ) : (
                            <Input value={migratePVEStorage} onChange={(e) => setMigratePVEStorage(e.target.value)} placeholder="local-lvm" />
                          )}
                        </Field>
                        <Field label={tr("Target VMID (optional)", "VMID destino (opcional)")}>
                          <Input value={migratePVEVMID} onChange={(e) => setMigratePVEVMID(e.target.value)} placeholder={tr("Auto", "Automático")} inputMode="numeric" />
                        </Field>
                      </>
                    )}
                  </div>

                  {migrateTargetKind === "vmware" ? (
                    <div className="mt-3 flex flex-wrap gap-4 text-xs text-slate-300">
                      <label className="flex items-center gap-2">
                        <input type="checkbox" checked={migrateVMwareConnectNICs} onChange={(e) => setMigrateVMwareConnectNICs(e.target.checked)} className="accent-signal" />
                        {tr("Connect NICs on target", "Conectar tarjetas de red en destino")}
                      </label>
                      <label className="flex items-center gap-2">
                        <input type="checkbox" checked={migrateVMwarePowerOn} onChange={(e) => setMigrateVMwarePowerOn(e.target.checked)} className="accent-signal" />
                        {tr("Power on VM after migration", "Arrancar VM al finalizar")}
                      </label>
                    </div>
                  ) : (
                    <div className="mt-3 flex flex-wrap gap-4 text-xs text-slate-300">
                      <label className="flex items-center gap-2">
                        <input type="checkbox" checked={migratePVEStartAfter} onChange={(e) => setMigratePVEStartAfter(e.target.checked)} className="accent-signal" />
                        {tr("Start VM on target after migration", "Arrancar VM en destino al finalizar")}
                      </label>
                    </div>
                  )}

                  <div className="mt-3 border border-amber-500/30 bg-amber-500/10 p-2.5 text-xs text-amber-200">
                    {migrateConsistency === "shutdown"
                      ? tr(
                          "Cold mode shuts down the source VM and leaves it powered off after the transfer (it is never deleted automatically) to avoid IP/MAC conflicts.",
                          "El modo en frío apaga la VM origen y la deja apagada tras la transferencia (nunca se borra automáticamente) para evitar conflictos de IP/MAC.",
                        )
                      : tr(
                          "Snapshot mode clones the VM at a point in time without stopping the source (it is not live migration: writes after the snapshot are not replicated). The source VM is never deleted.",
                          "El modo snapshot clona la VM en un punto en el tiempo sin parar el origen (no es live migration: los cambios posteriores al snapshot no se replican). La VM origen nunca se borra.",
                        )}
                  </div>

                  <div className="mt-3 flex justify-end gap-2">
                    <Button variant="ghost" onClick={() => setMigrateFor(null)}>{tr("Cancel", "Cancelar")}</Button>
                    <Button
                      disabled={!migrateTargetInstance || (migrateTargetKind === "vmware" ? !migrateVMwareDatastore : !migratePVEStorage)}
                      loading={busy === `migrate-${migrateFor.instanceId}-${migrateFor.vmid}`}
                      onClick={submitMigration}
                    >
                      {tr("Start migration", "Iniciar migración")}
                    </Button>
                  </div>
                </div>
              ) : null}
            </div>
            );
          })
        )}
      </div>
    </div>
  );
}
