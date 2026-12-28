"use client";

// Proveedor VMware (ESXi/vCenter): instancias, inventario de VMs, backup
// completo/incremental CBT y asistente de restauración. Los jobs (test,
// inventario, backup, restore) se disparan en el agente vinculado y se
// siguen por polling del job; las credenciales nunca se muestran (el
// servidor las sella y las entrega solo al agente durante el job).
import { useCallback, useEffect, useRef, useState } from "react";
import Link from "next/link";
import { Badge, Button, Card, ErrorBox, Field, Input, PageHeader, Select, StatusBadge, VerifyBadge, cx } from "@/components/ui";
import { Modal } from "@/components/Modal";
import { DiskResizeFields, buildDiskResizePayload, defaultDiskResizeValue, type DiskResizeValue } from "@/components/DiskResizeFields";
import { ApiError, api, type AgentList, type PVEInstanceSummary, type PVEMigrateResponse, type PVEStorageItem, type PVEStorageList, type RestorePoint, type RestorePointViewList, type StorageTargetList, type StorageTargetView, type VMwareInstanceList, type VMwareInstanceView, type VMwareInventorySnapshot, type VMwareMigrateToPVERequest, type VMwarePlanList, type VMwarePlanView, type VMwareVM } from "@/lib/api";import { useAuth } from "@/lib/auth";
import { useT } from "@/lib/language-context";

const JOB_TERMINAL = ["succeeded", "failed", "canceled", "expired"];

const fmtGiB = (b?: number) => {
  if (!b) return "—";
  if (b < 1 << 30) return `${(b / (1 << 20)).toFixed(1)} MB`;
  return `${(b / (1 << 30)).toFixed(b < 10 << 30 ? 1 : 0)} GiB`;
};

const fmtDate = (iso?: string) =>
  iso ? new Date(iso).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" }) : "—";

interface AgentSummary {
  id: string;
  hostname: string;
}

type BackupType = "full" | "incremental";

export default function VMwarePage() {
  const tr = useT();
  const { token } = useAuth();
  const [instances, setInstances] = useState<VMwareInstanceView[]>([]);
  const [agents, setAgents] = useState<AgentSummary[]>([]);
  const [targets, setTargets] = useState<StorageTargetList["items"]>([]);
  const [vms, setVMs] = useState<VMwareVM[]>([]);
  const [plans, setPlans] = useState<VMwarePlanView[]>([]);
  const [invAt, setInvAt] = useState<string | null>(null);
  const [rps, setRps] = useState<RestorePoint[]>([]);
  const [selected, setSelected] = useState<string>("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  // Alta/edición de instancia.
  const [createOpen, setCreateOpen] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [fName, setFName] = useState("");
  const [fURL, setFURL] = useState("");
  const [fUser, setFUser] = useState("");
  const [fPass, setFPass] = useState("");
  const [fVerifyTLS, setFVerifyTLS] = useState(true);
  const [fCAPEM, setFCAPEM] = useState("");
  const [fAgent, setFAgent] = useState("");
  const [fNFC, setFNFC] = useState("2");
  const [deleteInstance_, setDeleteInstance_] = useState<VMwareInstanceView | null>(null);

  // Planes programados.
  const [planOpen, setPlanOpen] = useState(false);
  const [pMoref, setPMoref] = useState("");
  const [pName, setPName] = useState("");
  const [pTarget, setPTarget] = useState("");
  const [pType, setPType] = useState<BackupType>("full");
  const [pConsistency, setPConsistency] = useState("snapshot");
  const [pSchedule, setPSchedule] = useState("0 2 * * *");
  const [pRetention, setPRetention] = useState("0");
  const [pRPO, setPRPO] = useState("24");
  const [pCBT, setPCBT] = useState(true);

  // Backup manual.
  const [backupFor, setBackupFor] = useState<VMwareVM | null>(null);
  const [bTarget, setBTarget] = useState("");
  const [bType, setBType] = useState<BackupType>("full");
  const [bConsistency, setBConsistency] = useState("snapshot");
  const [bRetention, setBRetention] = useState("0");
  const [bCBT, setBCBT] = useState(true);

  // Asistente de restauración.
  const [restoreFor, setRestoreFor] = useState<VMwareVM | null>(null);
  const [rMode, setRMode] = useState<"new" | "in_place">("new");
  const [rDS, setRDS] = useState("");
  const [rName, setRName] = useState("");
  const [rPool, setRPool] = useState("");
  const [rHost, setRHost] = useState("");
  const [rDC, setRDC] = useState("");
  const [rTargetVM, setRTargetVM] = useState("");
  const [rConfirm, setRConfirm] = useState(false);
  const [rConnectNICs, setRConnectNICs] = useState(false);
  const [rVerify, setRVerify] = useState(true);
  const [rStart, setRStart] = useState(true);
  const [rRPKey, setRRPKey] = useState("");
  const [rDiskResize, setRDiskResize] = useState<DiskResizeValue>(defaultDiskResizeValue);

  // Migración directa VMware → Proxmox.
  const [migrateFor, setMigrateFor] = useState<VMwareVM | null>(null);
  const [pveInstances, setPveInstances] = useState<PVEInstanceSummary[]>([]);
  const [pveStorages, setPveStorages] = useState<PVEStorageItem[]>([]);
  const [mTargetPVE, setMTargetPVE] = useState("");
  const [mStorage, setMStorage] = useState("");
  const [mConsistency, setMConsistency] = useState<"shutdown" | "snapshot" | "quiesce" | "cold">("shutdown");
  const [mName, setMName] = useState("");
  const [mVMID, setMVMID] = useState("");
  const [mDiskBus, setMDiskBus] = useState<"sata" | "scsi" | "virtio">("sata");
  const [mNetBridge, setMNetBridge] = useState("vmbr0");
  const [mNetModel, setMNetModel] = useState<"e1000" | "virtio">("e1000");
  const [mFirmware, setMFirmware] = useState<"" | "uefi" | "bios">("");
  const [mStartAfter, setMStartAfter] = useState(false);

  useEffect(() => {
    if (!migrateFor || !mTargetPVE) {
      setPveStorages([]);
      return;
    }
    let cancelled = false;
    api<PVEStorageList>(`/api/v1/admin/proxmox/instances/${mTargetPVE}/storage`, token)
      .then((list) => {
        if (cancelled) return;
        const filtered = (list.items ?? []).filter((s) => s.content.includes("images"));
        setPveStorages(filtered);
        if (filtered.length) {
          setMStorage((prev) =>
            filtered.some((s) => s.storage === prev) ? prev : filtered[0].storage,
          );
        }
      })
      .catch(() => { if (!cancelled) setPveStorages([]); });
    return () => { cancelled = true; };
  }, [migrateFor, mTargetPVE, token]);

  const instance = instances.find((i) => i.id === selected) ?? null;
  const vmRPs = rps
    .filter((r) => r.kind === "vmware" && r.vmware?.instance_id === selected)
    .sort((a, b) => (a.created_at < b.created_at ? 1 : -1));

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [ag, tg, inst] = await Promise.all([
        api<AgentList>("/api/v1/admin/agents", token),
        api<StorageTargetList>("/api/v1/admin/storage/targets", token),
        api<VMwareInstanceList>("/api/v1/admin/vmware/instances", token),
      ]);
      setAgents((ag.items ?? []).map((a) => ({ id: a.id, hostname: a.hostname })));
      setTargets(tg.items ?? []);
      setInstances(inst.items ?? []);
      setSelected((prev) => prev || inst.items?.[0]?.id || "");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not load VMware information.", "No se pudo cargar la información de VMware."));
    } finally {
      setLoading(false);
    }
  }, [token, tr]);

  useEffect(() => {
    load();
  }, [load]);

  // Inventario cacheado + puntos de restauración de la instancia elegida.
  const loadDetail = useCallback(async () => {
    if (!selected) {
      setVMs([]);
      setInvAt(null);
      return;
    }
    const [snapRes, rpRes, plRes] = await Promise.allSettled([
      api<VMwareInventorySnapshot | null>(`/api/v1/admin/vmware/instances/${selected}/inventory`, token),
      api<RestorePointViewList>("/api/v1/admin/restore-points?kind=vmware", token),
      api<VMwarePlanList>("/api/v1/admin/vmware/plans", token),
    ]);
    if (snapRes.status === "fulfilled" && snapRes.value) {
      const snap = snapRes.value;
      const data = typeof snap.Data === "string" ? JSON.parse(snap.Data) : snap.Data;
      setVMs(data?.vms ?? []);
      setInvAt(snap.CollectedAt);
    } else {
      setVMs([]);
      setInvAt(null);
    }
    setRps(rpRes.status === "fulfilled" ? (rpRes.value.items ?? []) : []);
    setPlans(plRes.status === "fulfilled" ? (plRes.value.items ?? []) : []);
  }, [token, selected]);

  useEffect(() => {
    loadDetail();
  }, [loadDetail]);

  const act = async (key: string, fn: () => Promise<void>) => {
    setBusy(key);
    setError(null);
    setNotice(null);
    try {
      await fn();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Operation failed.", "La operación ha fallado."));
    } finally {
      setBusy(null);
    }
  };

  // Dispara un job (test/inventario/backup/restore) y espera su resultado
  // (polling cada 2 s hasta estado terminal). Devuelve el mensaje final.
  const runJob = useCallback(async (jobID: string, wait = false): Promise<{ ok: boolean; msg: string }> => {
    const jobURL = `/api/v1/admin/jobs/${jobID}`;
    if (!wait) {
      return { ok: true, msg: tr("Job queued.", "Trabajo en cola.") };
    }
    const maxAttempts = 180; // 6 minutos máximo
    for (let i = 0; i < maxAttempts; i++) {
      await new Promise((r) => setTimeout(r, 2000));
      const job = await api<{ state: string; error_message?: string }>(jobURL, token);
      if (JOB_TERMINAL.includes(job.state)) {
        if (job.state === "succeeded") {
          return { ok: true, msg: tr("Job completed.", "Trabajo completado.") };
        }
        return { ok: false, msg: job.error_message || tr("Job failed.", "El trabajo ha fallado.") };
      }
    }
    return { ok: false, msg: tr("Timed out waiting for job.", "Tiempo de espera agotado para el trabajo.") };
  }, [token, tr]);

  const pollJobBackground = (jobID: string, what: string) => {
    void (async () => {
      try {
        const res = await runJob(jobID, true);
        if (res.ok) setNotice(`${what}: ${res.msg}`);
        else setError(`${what}: ${res.msg}`);
        loadDetail();
      } catch (err) {
        setError(`${what}: ${err instanceof ApiError ? err.message : tr("Polling failed.", "Error consultando el trabajo.")}`);
      }
    })();
  };

  // --- Acciones ---

  const openCreate = () => {
    setEditingId(null);
    setFName(""); setFURL(""); setFUser(""); setFPass(""); setFCAPEM(""); setFAgent(""); setFNFC("2");
    setFVerifyTLS(true);
    setCreateOpen(true);
  };

  const openEdit = (i: VMwareInstanceView) => {
    setEditingId(i.id);
    setFName(i.name); setFURL(i.url); setFUser(i.username); setFPass("");
    setFVerifyTLS(i.verify_tls); setFCAPEM(""); setFAgent(i.agent_id || ""); setFNFC(String(i.max_concurrent_nfc ?? 2));
    setCreateOpen(true);
  };

  const saveInstance = () =>
    act("create", async () => {
      const body = {
        name: fName.trim(), url: fURL.trim(), username: fUser.trim(),
        password: fPass || undefined, verify_tls: fVerifyTLS,
        ca_pem: fCAPEM || undefined,
        agent_id: fAgent || undefined, max_concurrent_nfc: Number(fNFC) || 2,
      };
      if (editingId) {
        if (!fPass) delete (body as Record<string, unknown>).password; // vacío = conservar la sellada
        await api(`/api/v1/admin/vmware/instances/${editingId}`, token!, {
          method: "PATCH",
          body: JSON.stringify(body),
        });
        setNotice(tr("Instance updated.", "Instancia actualizada."));
      } else {
        await api<{ id: string }>("/api/v1/admin/vmware/instances", token!, {
          method: "POST",
          body: JSON.stringify(body),
        });
        setNotice(tr("Instance created.", "Instancia creada."));
      }
      setCreateOpen(false);
      setEditingId(null);
      setFName(""); setFURL(""); setFUser(""); setFPass(""); setFCAPEM(""); setFAgent("");
      await load();
    });

  const removeInstance = () =>
    act("del-instance", async () => {
      if (!deleteInstance_) return;
      await api(`/api/v1/admin/vmware/instances/${deleteInstance_.id}`, token!, { method: "DELETE" });
      if (selected === deleteInstance_.id) setSelected("");
      setNotice(tr("Instance deleted.", "Instancia eliminada."));
      setDeleteInstance_(null);
      await load();
      loadDetail();
    });

  const testInstance = (id: string) =>
    act(`test-${id}`, async () => {
      const res = await api<{ job_id: string }>(`/api/v1/admin/vmware/instances/${id}/test`, token!, { method: "POST" });
      pollJobBackground(res.job_id, tr("Connection test", "Prueba de conexión"));
      setNotice(tr("Connection test queued.", "Prueba de conexión en cola."));
    });

  const refreshInventory = (id: string) =>
    act(`inv-${id}`, async () => {
      const res = await api<{ job_id: string }>(`/api/v1/admin/vmware/instances/${id}/inventory`, token!, { method: "POST" });
      setNotice(tr("Inventory refresh queued.", "Refresco de inventario en cola."));
      pollJobBackground(res.job_id, tr("Inventory", "Inventario"));
    });

  const startBackup = () =>
    act("backup", async () => {
      if (!backupFor || !instance) return;
      const res = await api<{ job_id: string }>(
        `/api/v1/admin/vmware/instances/${instance.id}/vms/${encodeURIComponent(backupFor.moref_id)}/backup`,
        token!, {
          method: "POST",
          body: JSON.stringify({
            storage_target_id: bTarget,
            vm_instance_uuid: backupFor.instance_uuid || undefined,
            consistency_mode: bConsistency,
            retention_days: Number(bRetention) || undefined,
            backup_type: bType,
            enable_cbt: bCBT,
          }),
        });
      setBackupFor(null);
      setNotice(tr("Backup queued.", "Backup en cola."));
      pollJobBackground(res.job_id, tr("Backup", "Backup"));
    });

  const startRestore = () =>
    act("restore", async () => {
      if (!restoreFor || !instance || !rRPKey) return;
      const rp = vmRPs.find((r) => r.snapshot_id === rRPKey);
      const res = await api<{ job_id: string }>(
        `/api/v1/admin/vmware/instances/${instance.id}/restore`,
        token!, {
          method: "POST",
          body: JSON.stringify({
            manifest_key: rRPKey,
            storage_target_id: rp?.target_id || "",
            mode: rMode,
            target_datastore: rMode === "new" ? rDS.trim() : undefined,
            target_name: rMode === "new" ? (rName.trim() || undefined) : undefined,
            target_pool: rMode === "new" ? (rPool.trim() || undefined) : undefined,
            target_host: rMode === "new" ? (rHost.trim() || undefined) : undefined,
            target_datacenter: rMode === "new" ? (rDC.trim() || undefined) : undefined,
            target_vmid: rMode === "in_place" ? rTargetVM.trim() : undefined,
            confirm_destructive: rMode === "in_place" ? rConfirm : undefined,
            connect_nics_on_boot: rConnectNICs,
            verify_after_restore: rVerify,
            start_after_restore: rMode === "in_place" ? rStart : undefined,
            ...(rMode === "new" ? buildDiskResizePayload(rDiskResize) : {}),
          }),
        });
      setRestoreFor(null);
      setRDiskResize(defaultDiskResizeValue);
      setNotice(tr("Restore queued.", "Restauración en cola."));
      pollJobBackground(res.job_id, tr("Restore", "Restauración"));
    });

  const openMigrateToPVE = async (vm: VMwareVM) => {
    setMigrateFor(vm);
    setMName(`${vm.name}-pve`);
    setMVMID("");
    setMConsistency(vm.power_state === "poweredOff" ? "cold" : "shutdown");
    const isWin = (vm.guest_family || vm.guest_full_name || "").toLowerCase().includes("win");
    const diskCount = (vm.disks ?? []).length;
    setMDiskBus(isWin && diskCount <= 6 ? "sata" : "scsi");
    setMNetModel(isWin ? "e1000" : "virtio");
    setMNetBridge("vmbr0");
    setMFirmware("");
    setMStartAfter(false);
    try {
      const pve = await api<{ items: PVEInstanceSummary[] }>("/api/v1/admin/proxmox/instances", token);
      const list = pve.items ?? [];
      setPveInstances(list);
      if (list.length > 0 && !mTargetPVE) {
        setMTargetPVE(list[0].instance_id);
      }
    } catch {
      setPveInstances([]);
    }
  };

  const startMigrateToPVE = () =>
    act("migrate-pve", async () => {
      if (!migrateFor || !instance || !mTargetPVE || !mStorage.trim()) return;
      const body: VMwareMigrateToPVERequest = {
        target_instance_id: mTargetPVE,
        target_storage: mStorage.trim(),
        target_name: mName.trim() || undefined,
        target_vmid: mVMID.trim() ? Number(mVMID) : undefined,
        consistency_mode: mConsistency,
        disk_bus: mDiskBus,
        net_bridge: mNetBridge.trim() || "vmbr0",
        net_model: mNetModel,
        firmware: mFirmware || undefined,
        start_after: mStartAfter,
      };
      const res = await api<PVEMigrateResponse>(
        `/api/v1/admin/vmware/instances/${instance.id}/vms/${encodeURIComponent(migrateFor.moref_id)}/migrate`,
        token,
        { method: "POST", body: JSON.stringify(body) },
      );
      setMigrateFor(null);
      if (res.recv_job_id) {
        setNotice(tr(
          `Direct VMware→Proxmox migration queued (source job ${res.send_job_id}, target job ${res.recv_job_id}).`,
          `Migración directa VMware→Proxmox encolada (emisor ${res.send_job_id}, receptor ${res.recv_job_id}).`,
        ));
        pollJobBackground(res.recv_job_id, tr("Migration to Proxmox", "Migración a Proxmox"));
      } else {
        const jid = res.job_id || res.send_job_id;
        setNotice(tr(
          `Direct VMware→Proxmox migration queued (job ${jid}).`,
          `Migración directa VMware→Proxmox encolada (job ${jid}).`,
        ));
        if (jid) pollJobBackground(jid, tr("Migration to Proxmox", "Migración a Proxmox"));
      }
    });

  const deleteRP = (id: string) =>
    act(`delrp-${id}`, async () => {
      await api(`/api/v1/admin/restore-points/${id}`, token!, { method: "DELETE" });
      setNotice(tr("Restore point deleted.", "Punto de restauración eliminado."));
      loadDetail();
    });

  const createPlan = () =>
    act("plan", async () => {
      if (!instance) return;
      await api("/api/v1/admin/vmware/plans", token!, {
        method: "POST",
        body: JSON.stringify({
          instance_id: instance.id,
          vm_moref: pMoref.trim(),
          vm_name: pName.trim() || undefined,
          backup_type: pType,
          consistency_mode: pConsistency,
          enable_cbt: pCBT,
          schedule: pSchedule.trim(),
          storage_target_id: pTarget,
          retention_days: Number(pRetention) || undefined,
          rpo_hours: Number(pRPO) || undefined,
        }),
      });
      setPlanOpen(false);
      setNotice(tr("Plan created.", "Plan creado."));
      loadDetail();
    });

  const runPlan = (id: string) =>
    act(`planrun-${id}`, async () => {
      const res = await api<{ job_id: string }>(`/api/v1/admin/vmware/plans/${id}`, token!, { method: "POST" });
      setNotice(tr("Plan run queued.", "Ejecución del plan en cola."));
      pollJobBackground(res.job_id, tr("Plan run", "Ejecución de plan"));
    });

  const deletePlan = (id: string) =>
    act(`plandel-${id}`, async () => {
      await api(`/api/v1/admin/vmware/plans/${id}`, token!, { method: "DELETE" });
      setNotice(tr("Plan deleted.", "Plan eliminado."));
      loadDetail();
    });

  // --- Render ---

  const instanceCard = (
    <Card className="p-5">
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
        <h2 className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
          {tr("VMware instances", "Instancias VMware")}
        </h2>
        <Button onClick={() => openCreate()} disabled={busy !== null}>
          {tr("New instance", "Nueva instancia")}
        </Button>
      </div>
      {instances.length === 0 && !loading ? (
        <p className="text-sm opacity-70">
          {tr("No VMware instances registered. Add an ESXi or vCenter endpoint to start protecting VMs.",
              "No hay instancias VMware registradas. Añade un endpoint ESXi o vCenter para empezar a proteger VMs.")}
        </p>
      ) : (
        <div className="grid gap-2">
          {instances.map((i) => (
            <div
              key={i.id}
              onClick={() => setSelected(i.id)}
              role="button"
              tabIndex={0}
              onKeyDown={(e) => { if (e.key === "Enter") setSelected(i.id); }}
              className={cx(
                "flex cursor-pointer flex-wrap items-center gap-x-4 gap-y-1 rounded-lg border px-4 py-3 text-left transition",
                selected === i.id ? "border-signal bg-signal/5" : "border-line hover:border-signal/50",
              )}
            >
              <span className="font-medium">{i.name}</span>
              <Badge tone={i.type === "vcenter" ? "ice" : "neutral"}>{i.type || "?"}</Badge>
              <span className="text-xs opacity-70">{i.url}</span>
              {i.agent_hostname && <span className="text-xs opacity-70">{tr("agent", "agente")}: {i.agent_hostname}</span>}
              {i.last_check && (
                <StatusBadge status={i.last_check === "ok" ? "online" : "offline"} />
              )}
              {i.last_version && <span className="text-xs opacity-70">{i.last_type} {i.last_version}</span>}
              <div className="ml-auto flex gap-1" onClick={(e) => e.stopPropagation()}>
                <Button size="sm" variant="ghost" onClick={() => openEdit(i)} disabled={busy !== null}>
                  {tr("Edit", "Editar")}
                </Button>
                <Button size="sm" variant="danger" onClick={() => setDeleteInstance_(i)} disabled={busy !== null}>
                  {tr("Delete", "Eliminar")}
                </Button>
              </div>
            </div>
          ))}
        </div>
      )}
    </Card>
  );

  const vmCard = instance && (
    <Card className="p-5">
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
        <h2 className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
          {tr("Virtual machines", "Máquinas virtuales")}
        </h2>
        <div className="flex flex-wrap gap-2">
          <Button variant="ghost" onClick={() => refreshInventory(instance.id)} disabled={busy !== null}>
            {tr("Refresh inventory", "Refrescar inventario")}
          </Button>
          <Button variant="ghost" onClick={() => testInstance(instance.id)} disabled={busy !== null}>
            {tr("Test connection", "Probar conexión")}
          </Button>
          <Button variant="ghost" onClick={() => setDeleteInstance_(instance)} disabled={busy !== null}>
            {tr("Delete", "Eliminar")}
          </Button>
        </div>
      </div>
      <p className="mb-3 text-xs opacity-70">
        {invAt
          ? `${tr("Inventory from", "Inventario de")} ${fmtDate(invAt)} · ${vms.length} VMs`
          : tr("No inventory yet: refresh to populate the VM list.", "Sin inventario: refresca para rellenar la lista de VMs.")}
      </p>
      {vms.length > 0 && (
        <div className="scroll-thin overflow-x-auto">
          <table className="w-full text-sm">
            <thead>
              <tr className="text-left text-xs uppercase tracking-wide opacity-60">
                <th className="px-2 py-2">VM</th>
                <th className="px-2 py-2">{tr("State", "Estado")}</th>
                <th className="px-2 py-2">Guest</th>
                <th className="px-2 py-2">{tr("Disks", "Discos")}</th>
                <th className="px-2 py-2">CBT</th>
                <th className="px-2 py-2">{tr("Actions", "Acciones")}</th>
              </tr>
            </thead>
            <tbody>
              {vms.map((vm) => (
                <tr key={vm.moref_id} className="border-t border-line/60">
                  <td className="px-2 py-2">
                    <div className="font-medium">{vm.name}</div>
                    <div className="text-xs opacity-60">{vm.moref_id}{vm.host_name ? ` · ${vm.host_name}` : ""}</div>
                  </td>
                  <td className="px-2 py-2">
                    <StatusBadge status={vm.power_state === "poweredOn" ? "online" : vm.power_state === "suspended" ? "pending" : "offline"} />
                  </td>
                  <td className="px-2 py-2">
                    <div className="text-xs">{vm.guest_full_name || vm.guest_family || "—"}</div>
                    <div className="text-xs opacity-60">
                      {vm.num_cpu ?? 0} vCPU · {fmtGiB((vm.memory_mb ?? 0) * (1 << 20))}
                      {vm.snapshots?.length ? ` · ${vm.snapshots.length} ${tr("snapshots", "snapshots")}` : ""}
                      {vm.template ? ` · ${tr("template", "plantilla")}` : ""}
                    </div>
                  </td>
                  <td className="px-2 py-2 text-xs">
                    {vm.disks?.length ?? 0}
                    {(vm.disks ?? []).some((d) => !d.supported) && (
                      <span className="opacity-60"> ({(vm.disks ?? []).filter((d) => !d.supported).length} {tr("excluded", "excluidos")})</span>
                    )}
                  </td>
                  <td className="px-2 py-2">
                    <Badge tone={vm.cbt_enabled ? "signal" : "neutral"}>
                      {vm.cbt_enabled ? "CBT" : tr("no CBT", "sin CBT")}
                    </Badge>
                  </td>
                  <td className="px-2 py-2">
                    <div className="flex gap-1">
                      <Button variant="ghost" onClick={() => { setBackupFor(vm); setBType("full"); }} disabled={busy !== null}>
                        {tr("Backup", "Backup")}
                      </Button>
                      <Button variant="ghost" onClick={() => { setRestoreFor(vm); setRRPKey(vmRPs.find((r) => r.vmware?.vm_moref === vm.moref_id)?.snapshot_id ?? ""); }} disabled={busy !== null || vmRPs.length === 0}>
                        {tr("Restore", "Restaurar")}
                      </Button>
                      <Button variant="ghost" onClick={() => openMigrateToPVE(vm)} disabled={busy !== null}>
                        {tr("Migrate to Proxmox", "Migrar a Proxmox")}
                      </Button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );

  const rpCard = instance && (
    <Card className="p-5">
      <h2 className="mb-4 font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
        {tr("VMware restore points", "Puntos de restauración VMware")}
      </h2>
      {vmRPs.length === 0 ? (
        <p className="text-sm opacity-70">
          {tr("No VMware restore points for this instance yet.", "Todavía no hay puntos de restauración VMware de esta instancia.")}
        </p>
      ) : (
        <div className="scroll-thin overflow-x-auto">
          <table className="w-full text-sm">
            <thead>
              <tr className="text-left text-xs uppercase tracking-wide opacity-60">
                <th className="px-2 py-2">{tr("Point", "Punto")}</th>
                <th className="px-2 py-2">{tr("VM", "VM")}</th>
                <th className="px-2 py-2">{tr("Type", "Tipo")}</th>
                <th className="px-2 py-2">{tr("Consistency", "Consistencia")}</th>
                <th className="px-2 py-2">{tr("Size", "Tamaño")}</th>
                <th className="px-2 py-2">{tr("Created", "Creado")}</th>
                <th className="px-2 py-2">Verify</th>
                <th className="px-2 py-2"></th>
              </tr>
            </thead>
            <tbody>
              {vmRPs.map((r) => {
                const vmw = r.vmware;
                const isInc = vmw?.backup_type === "incremental";
                return (
                  <tr key={r.id} className="border-t border-line/60">
                    <td className="px-2 py-2 font-mono text-xs">
                      <Link href={`/jobs/${r.job_id}`} className="underline decoration-dotted underline-offset-2">
                        {r.id.slice(0, 8)}
                      </Link>
                    </td>
                    <td className="px-2 py-2">
                      {vmw?.name || r.source_path}
                      <div className="text-xs opacity-60">{vmw?.vm_moref}</div>
                    </td>
                    <td className="px-2 py-2">
                      <Badge tone={isInc ? "ice" : "neutral"}>
                        {isInc ? `${tr("incremental", "incremental")} #${vmw?.sequence ?? "?"}` : tr("full", "completo")}
                      </Badge>
                    </td>
                    <td className="px-2 py-2 text-xs">{vmw?.consistency || r.consistency}</td>
                    <td className="px-2 py-2 text-xs">{fmtGiB(r.size_bytes)}</td>
                    <td className="px-2 py-2 text-xs">{fmtDate(r.created_at)}</td>
                    <td className="px-2 py-2"><VerifyBadge state={r.verify_state} /></td>
                    <td className="px-2 py-2">
                      <div className="flex justify-end gap-1">
                        <Button variant="ghost" onClick={() => {
                          const vm = vms.find((v) => v.moref_id === vmw?.vm_moref);
                          setRestoreFor(vm ?? null);
                          setRRPKey(r.snapshot_id);
                        }} disabled={busy !== null}>
                          {tr("Restore", "Restaurar")}
                        </Button>
                        <Button variant="ghost" onClick={() => deleteRP(r.id)} disabled={busy !== null}>
                          {tr("Delete", "Borrar")}
                        </Button>
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );

  const plansCard = instance && (
    <Card className="p-5">
      <div className="mb-4 flex flex-wrap items-center justify-between gap-3">
        <h2 className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
          {tr("Scheduled backups", "Backups programados")}
        </h2>
        <Button onClick={() => setPlanOpen(true)} disabled={busy !== null}>
          {tr("New plan", "Nuevo plan")}
        </Button>
      </div>
      {plans.filter((p) => p.instance_id === selected).length === 0 ? (
        <p className="text-sm opacity-70">
          {tr("No scheduled VMware backups for this instance.", "No hay backups VMware programados de esta instancia.")}
        </p>
      ) : (
        <div className="scroll-thin overflow-x-auto">
          <table className="w-full text-sm">
            <thead>
              <tr className="text-left text-xs uppercase tracking-wide opacity-60">
                <th className="px-2 py-2">VM</th>
                <th className="px-2 py-2">{tr("Type", "Tipo")}</th>
                <th className="px-2 py-2">{tr("Schedule", "Programación")}</th>
                <th className="px-2 py-2">{tr("Next run", "Próxima")}</th>
                <th className="px-2 py-2">RPO</th>
                <th className="px-2 py-2"></th>
              </tr>
            </thead>
            <tbody>
              {plans.filter((p) => p.instance_id === selected).map((p) => (
                <tr key={p.id} className="border-t border-line/60">
                  <td className="px-2 py-2">
                    {p.vm_name || p.vm_moref}
                    <div className="text-xs opacity-60">
                      <Badge tone={p.enabled ? "signal" : "neutral"}>{p.enabled ? tr("enabled", "activo") : tr("paused", "pausado")}</Badge>
                    </div>
                  </td>
                  <td className="px-2 py-2 text-xs">
                    {p.backup_type === "incremental" ? tr("incremental", "incremental") : tr("full", "completo")}
                    <div className="opacity-60">{p.consistency_mode || "snapshot"}{p.enable_cbt ? " + CBT" : ""}</div>
                  </td>
                  <td className="px-2 py-2 font-mono text-xs">{p.schedule}</td>
                  <td className="px-2 py-2 text-xs">
                    {p.next_run_at ? fmtDate(p.next_run_at) : "—"}
                    {p.last_job_state && <div className="opacity-60">{tr("last", "último")}: {p.last_job_state}</div>}
                  </td>
                  <td className="px-2 py-2 text-xs">{p.rpo_hours ? `${p.rpo_hours} h` : "—"}</td>
                  <td className="px-2 py-2">
                    <div className="flex justify-end gap-1">
                      <Button variant="ghost" onClick={() => runPlan(p.id)} disabled={busy !== null || !p.enabled}>
                        {tr("Run now", "Ejecutar")}
                      </Button>
                      <Button variant="ghost" onClick={() => deletePlan(p.id)} disabled={busy !== null}>
                        {tr("Delete", "Borrar")}
                      </Button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </Card>
  );

  return (
    <div className="mx-auto max-w-6xl px-6 py-8">
      <PageHeader
        kicker={tr("Virtualization", "Virtualización")}
        title="VMware"
        description={tr(
          "ESXi and vCenter instances: inventory, crash/application-consistent backups (full and CBT incremental) and guided restore.",
          "Instancias ESXi y vCenter: inventario, backups consistentes (completos e incrementales CBT) y restauración guiada.",
        )}
      />
      {error && <ErrorBox message={error} onRetry={load} />}
      {notice && (
        <div className="rounded-lg border border-ok/40 bg-ok/10 px-4 py-3 text-sm">{notice}</div>
      )}
      {loading ? (
        <p className="text-sm opacity-70">{tr("Loading…", "Cargando…")}</p>
      ) : (
        <>
          {instanceCard}
          {instance && vmCard}
          {instance && plansCard}
          {instance && rpCard}
        </>
      )}

      {/* Alta/edición de instancia */}
      {createOpen && (
      <Modal
        kicker={tr("VMware", "VMware")}
        title={editingId ? tr("Edit instance", "Editar instancia") : tr("New instance", "Nueva instancia")}
        onClose={() => { setCreateOpen(false); setEditingId(null); }}
      >
        <div className="grid gap-3">
          <Field label={tr("Name", "Nombre")}><Input value={fName} onChange={(e) => setFName(e.target.value)} placeholder="esxi-lab" /></Field>
          <Field label="URL (SDK)">
            <Input value={fURL} onChange={(e) => setFURL(e.target.value)} placeholder="https://192.168.1.136/sdk" />
          </Field>
          <Field label={tr("User", "Usuario")}>
            <Input value={fUser} onChange={(e) => setFUser(e.target.value)} placeholder="root | bdr-backup@vsphere.local" />
          </Field>
          <Field label={tr("Password", "Contraseña")} hint={editingId ? tr("Empty = keep the stored password", "Vacío = conservar la guardada") : undefined}>
            <Input type="password" value={fPass} onChange={(e) => setFPass(e.target.value)} />
          </Field>
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={fVerifyTLS} onChange={(e) => setFVerifyTLS(e.target.checked)} />
            {tr("Verify TLS certificate", "Validar certificado TLS")}
          </label>
          {fVerifyTLS && (
            <Field label={tr("CA PEM (optional)", "CA PEM (opcional)")} hint={
              editingId && instances.find((i) => i.id === editingId)?.has_ca
                ? tr("A CA is already stored: leave empty to keep it.", "Ya hay una CA guardada: deja vacío para conservarla.")
                : undefined
            }>
              <textarea className="w-full rounded-lg border border-line bg-transparent px-3 py-2 text-sm" rows={4}
                value={fCAPEM} onChange={(e) => setFCAPEM(e.target.value)}
                placeholder={tr("Certificate of the CA that signs the ESXi/vCenter certificate", "Certificado de la CA que firma el certificado de ESXi/vCenter")} />
            </Field>
          )}
          {!fVerifyTLS && (
            <p className="text-xs opacity-70">
              {tr(
                "The connection will NOT verify the ESXi/vCenter certificate (valid for lab/testing; for production, verify the TLS and provide the CA).",
                "La conexión NO verificará el certificado de ESXi/vCenter (válido para laboratorio/pruebas; en producción valida el TLS y aporta la CA).",
              )}
            </p>
          )}
          <Field label={tr("Agent", "Agente")}>
            <Select value={fAgent} onChange={(e) => setFAgent(e.target.value)}>
              <option value="">{tr("— none (select later) —", "— ninguno (elige después) —")}</option>
              {agents.map((a) => <option key={a.id} value={a.id}>{a.hostname}</option>)}
            </Select>
          </Field>
          <Field label={tr("Concurrent NFC transfers", "Transferencias NFC simultáneas")}>
            <Input value={fNFC} onChange={(e) => setFNFC(e.target.value)} inputMode="numeric" />
          </Field>
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={() => { setCreateOpen(false); setEditingId(null); }}>{tr("Cancel", "Cancelar")}</Button>
            <Button
              onClick={saveInstance}
              disabled={busy !== null || !fName.trim() || !fURL.trim() || !fUser.trim() || (!editingId && !fPass)}
            >
              {editingId ? tr("Save", "Guardar") : tr("Create", "Crear")}
            </Button>
          </div>
        </div>
      </Modal>
      )}

      {/* Confirmación de borrado de instancia */}
      {deleteInstance_ && (
      <Modal kicker={tr("VMware", "VMware")} title={tr("Delete instance", "Eliminar instancia")} onClose={() => setDeleteInstance_(null)}>
        <div className="grid gap-3">
          <p className="text-sm opacity-80">
            {tr(
              "Remove the VMware instance from the panel? Its registered restore points stay in the catalog, but backups/restore/inventory can no longer run against it until re-registered.",
              "¿Quitar la instancia VMware del panel? Sus puntos de restauración registrados permanecen en el catálogo, pero no se podrán lanzar backups/restore/inventario contra ella hasta que se vuelva a registrar.",
            )}
          </p>
          <p className="font-medium">{deleteInstance_.name} · {deleteInstance_.url}</p>
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={() => setDeleteInstance_(null)}>{tr("Cancel", "Cancelar")}</Button>
            <Button variant="danger" onClick={removeInstance} disabled={busy !== null}>
              {tr("Delete", "Eliminar")}
            </Button>
          </div>
        </div>
      </Modal>
      )}

      {/* Backup manual */}
      {backupFor && (
      <Modal kicker={tr("Backup", "Backup")} title={backupFor.name} onClose={() => setBackupFor(null)}>
        {backupFor && (
          <div className="grid gap-3">
            <p className="text-sm opacity-80">
              {backupFor.name} · {backupFor.moref_id}
              {backupFor.power_state === "poweredOff" && ` · ${tr("powered off (cold)", "apagada (cold)")}`}
            </p>
            <Field label={tr("Storage target", "Destino de almacenamiento")}>
              <Select value={bTarget} onChange={(e) => setBTarget(e.target.value)}>
                <option value="">{tr("— select —", "— elige —")}</option>
                {targets.map((t) => <option key={t.id} value={t.id}>{t.name} ({t.kind})</option>)}
              </Select>
            </Field>
            <Field label={tr("Backup type", "Tipo de backup")}>
              <Select value={bType} onChange={(e) => setBType(e.target.value as BackupType)}>
                <option value="full">{tr("Full", "Completo")}</option>
                <option value="incremental">
                  {tr("Incremental (CBT: requires a previous full in the same target)", "Incremental (CBT: exige un completo previo en el mismo destino)")}
                </option>
              </Select>
            </Field>
            <Field label={tr("Consistency", "Consistencia")}>
              <Select value={bConsistency} onChange={(e) => setBConsistency(e.target.value)}>
                <option value="snapshot">{tr("Snapshot (crash-consistent)", "Snapshot (crash-consistent)")}</option>
                <option value="quiesce">{tr("Quiesce (VMware Tools)", "Quiesce (VMware Tools)")}</option>
                <option value="shutdown">{tr("Clean shutdown + power on", "Apagado limpio + arranque")}</option>
                <option value="cold">{tr("Cold (only if powered off)", "Cold (solo si está apagada)")}</option>
              </Select>
            </Field>
            <Field label={tr("Retention days (0 = target default)", "Días de retención (0 = por defecto del destino)")}>
              <Input value={bRetention} onChange={(e) => setBRetention(e.target.value)} inputMode="numeric" />
            </Field>
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={bCBT} onChange={(e) => setBCBT(e.target.checked)} />
              {tr("Enable CBT (brief stun like a snapshot)", "Habilitar CBT (stun breve, como un snapshot)")}
            </label>
            <p className="text-xs opacity-70">
              {tr(
                "An incremental that cannot use CBT falls back to a full backup and the result states it; it never produces a silently incomplete point.",
                "Un incremental que no pueda usar CBT degrada a backup completo y lo declara en el resultado; nunca produce un punto incompleto en silencio.",
              )}
            </p>
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => setBackupFor(null)}>{tr("Cancel", "Cancelar")}</Button>
              <Button onClick={startBackup} disabled={busy !== null || !bTarget}>
                {tr("Start backup", "Lanzar backup")}
              </Button>
            </div>
          </div>
        )}
      </Modal>
      )}

      {/* Migración directa a Proxmox */}
      {migrateFor && (() => {
        const migrateDiskCount = migrateFor.disks?.length ?? 0;
        const sataBlocked = migrateDiskCount > 6;
        return (
      <Modal kicker={tr("Direct migration", "Migración directa")} title={`${migrateFor.name} → Proxmox`} onClose={() => setMigrateFor(null)}>
        <div className="grid gap-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={tr("Target Proxmox instance", "Instancia Proxmox destino")}>
              <Select value={mTargetPVE} onChange={(e) => setMTargetPVE(e.target.value)}>
                <option value="">{tr("— select —", "— elige —")}</option>
                {pveInstances.map((p) => (
                  <option key={p.instance_id} value={p.instance_id}>{p.name}</option>
                ))}
              </Select>
            </Field>
            <Field label={tr("Target storage", "Storage destino")}>
              {pveStorages.length > 0 ? (
                <Select value={mStorage} onChange={(e) => setMStorage(e.target.value)}>
                  {pveStorages.map((s) => (
                    <option key={s.storage} value={s.storage}>
                      {s.storage} ({s.type}) · {Math.round(s.avail / (1 << 30))} GiB {tr("free", "libres")}
                    </option>
                  ))}
                </Select>
              ) : (
                <Input value={mStorage} onChange={(e) => setMStorage(e.target.value)} placeholder="local-lvm" />
              )}
            </Field>
            <Field label={tr("Consistency mode", "Modo de consistencia")}>
              <Select value={mConsistency} onChange={(e) => setMConsistency(e.target.value as "shutdown" | "snapshot" | "quiesce" | "cold")}>
                <option value="shutdown">{tr("Cold (shut down source VM)", "En frío (apagar VM origen)")}</option>
                <option value="snapshot">{tr("Snapshot (no downtime on source)", "Snapshot (sin corte en origen)")}</option>
                <option value="quiesce">{tr("Quiesced snapshot (VMware Tools)", "Snapshot quiesced (VMware Tools)")}</option>
                <option value="cold">{tr("Already powered off", "Ya apagada (cold)")}</option>
              </Select>
            </Field>
            <Field label={tr("Target VM name", "Nombre en Proxmox")}>
              <Input value={mName} onChange={(e) => setMName(e.target.value)} placeholder="vm-pve" />
            </Field>
            <Field label={tr("Disk bus", "Bus de disco")}>
              <Select value={mDiskBus} onChange={(e) => setMDiskBus(e.target.value as "sata" | "scsi" | "virtio")}>
                <option value="sata" disabled={sataBlocked}>
                  SATA ({sataBlocked
                    ? tr(`max 6 disks; VM has ${migrateDiskCount}`, `máx. 6 discos; la VM tiene ${migrateDiskCount}`)
                    : tr("Windows safe", "seguro Windows")})
                </option>
                <option value="scsi">VirtIO SCSI ({tr("Linux / VirtIO drivers", "Linux / drivers VirtIO")})</option>
                <option value="virtio">VirtIO Block</option>
              </Select>
            </Field>
            <Field label={tr("Network model & bridge", "Modelo de red y bridge")}>
              <div className="flex gap-2">
                <Select value={mNetModel} onChange={(e) => setMNetModel(e.target.value as "e1000" | "virtio")}>
                  <option value="e1000">e1000</option>
                  <option value="virtio">virtio</option>
                </Select>
                <Input value={mNetBridge} onChange={(e) => setMNetBridge(e.target.value)} placeholder="vmbr0" />
              </div>
            </Field>
            <Field label="Firmware">
              <Select value={mFirmware} onChange={(e) => setMFirmware(e.target.value as "" | "uefi" | "bios")}>
                <option value="">{tr("Auto (from VMware VM)", "Automático (según VM origen)")}</option>
                <option value="uefi">UEFI (OVMF)</option>
                <option value="bios">BIOS (SeaBIOS)</option>
              </Select>
            </Field>
            <Field label={tr("Target VMID (optional)", "VMID destino (opcional)")}>
              <Input value={mVMID} onChange={(e) => setMVMID(e.target.value)} placeholder={tr("Auto", "Automático")} inputMode="numeric" />
            </Field>
          </div>
          <label className="flex items-center gap-2 text-xs">
            <input type="checkbox" checked={mStartAfter} onChange={(e) => setMStartAfter(e.target.checked)} />
            {tr("Start VM on Proxmox after migration", "Arrancar VM en Proxmox al finalizar")}
          </label>
          {sataBlocked && mDiskBus === "sata" && (
            <p className="border border-red-500/30 bg-red-500/10 p-2 text-xs text-red-200">
              {tr(
                `SATA supports at most 6 disks and this VM has ${migrateDiskCount}. Select VirtIO SCSI or VirtIO Block.`,
                `SATA admite un máximo de 6 discos y esta VM tiene ${migrateDiskCount}. Selecciona VirtIO SCSI o VirtIO Block.`,
              )}
            </p>
          )}
          <p className="border border-amber-500/30 bg-amber-500/10 p-2 text-xs text-amber-200">
            {tr(
              "The source VMware VM is never deleted automatically. In cold/shutdown mode it remains powered off to avoid IP/MAC conflicts; in snapshot mode changes written after the snapshot are not replicated.",
              "La VM origen en VMware nunca se borra automáticamente. En modo frío/shutdown queda apagada para evitar conflictos de IP/MAC; en modo snapshot los cambios posteriores al snapshot no se replican.",
            )}
          </p>
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={() => setMigrateFor(null)}>{tr("Cancel", "Cancelar")}</Button>
            <Button onClick={startMigrateToPVE} disabled={busy !== null || !mTargetPVE || !mStorage.trim() || (sataBlocked && mDiskBus === "sata")}>
              {tr("Start migration", "Iniciar migración")}
            </Button>
          </div>
        </div>
      </Modal>
        );
      })()}

      {/* Asistente de restauración */}
      {restoreFor && (
      <Modal kicker={tr("Restore", "Restaurar")} title={restoreFor.name} onClose={() => setRestoreFor(null)}>
        {restoreFor && (
          <div className="grid gap-3">
            <Field label={tr("Restore point", "Punto de restauración")}>
              <Select value={rRPKey} onChange={(e) => setRRPKey(e.target.value)}>
                <option value="">{tr("— select —", "— elige —")}</option>
                {vmRPs.filter((r) => !restoreFor.moref_id || r.vmware?.vm_moref === restoreFor.moref_id).map((r) => (
                  <option key={r.id} value={r.snapshot_id}>
                    {fmtDate(r.created_at)} · {r.vmware?.backup_type === "incremental" ? `incr #${r.vmware?.sequence}` : "full"} · {fmtGiB(r.size_bytes)}
                  </option>
                ))}
              </Select>
            </Field>
            <Field label={tr("Mode", "Modo")}>
              <Select value={rMode} onChange={(e) => setRMode(e.target.value as "new" | "in_place")}>
                <option value="new">{tr("New VM (from manifest topology)", "VM nueva (desde la topología del manifiesto)")}</option>
                <option value="in_place">{tr("In place (replaces the disks of an existing VM)", "In situ (sustituye los discos de una VM existente)")}</option>
              </Select>
            </Field>
            {rMode === "new" ? (
              <>
                <Field label="Datastore"><Input value={rDS} onChange={(e) => setRDS(e.target.value)} placeholder="datastore" /></Field>
                <Field label={tr("VM name (optional)", "Nombre de la VM (opcional)")}>
                  <Input value={rName} onChange={(e) => setRName(e.target.value)} placeholder={`${restoreFor.name}-restored`} />
                </Field>
                <Field label={tr("Resource pool / host / datacenter (optional)", "Resource pool / host / datacenter (opcional)")}>
                  <div className="grid grid-cols-3 gap-2">
                    <Input value={rPool} onChange={(e) => setRPool(e.target.value)} placeholder="pool" />
                    <Input value={rHost} onChange={(e) => setRHost(e.target.value)} placeholder="host" />
                    <Input value={rDC} onChange={(e) => setRDC(e.target.value)} placeholder="datacenter" />
                  </div>
                </Field>
                <DiskResizeFields
                  value={rDiskResize}
                  onChange={setRDiskResize}
                  disks={restoreFor.disks?.map((d, i) => ({
                    index: i,
                    label: d.label || `${tr("Disk", "Disco")} ${i}`,
                    origBytes: d.capacity_bytes,
                  }))}
                  vmwareTarget
                />
              </>
            ) : (
              <>
                <Field label={tr("Target VM MoRef", "MoRef de la VM destino")}>
                  <Select value={rTargetVM} onChange={(e) => setRTargetVM(e.target.value)}>
                    <option value="">{tr("— select —", "— elige —")}</option>
                    {vms.filter((v) => !v.template).map((v) => (
                      <option key={v.moref_id} value={v.moref_id}>{v.name} ({v.moref_id})</option>
                    ))}
                  </Select>
                </Field>
                <label className="flex items-start gap-2 text-sm">
                  <input type="checkbox" checked={rConfirm} onChange={(e) => setRConfirm(e.target.checked)} className="mt-1" />
                  <span>
                    {tr("I understand the target VM disks will be DESTROYED and replaced by the backup disks.",
                        "Entiendo que los discos de la VM destino serán DESTRUIDOS y sustituidos por los del backup.")}
                  </span>
                </label>
                <label className="flex items-center gap-2 text-sm">
                  <input type="checkbox" checked={rStart} onChange={(e) => setRStart(e.target.checked)} />
                  {tr("Power on after restore", "Arrancar tras restaurar")}
                </label>
              </>
            )}
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={rConnectNICs} onChange={(e) => setRConnectNICs(e.target.checked)} />
              {tr("Connect NICs on boot", "Conectar NICs al arrancar")}
            </label>
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={rVerify} onChange={(e) => setRVerify(e.target.checked)} />
              {tr("Verify after restore (SHA-256)", "Verificar tras restaurar (SHA-256)")}
            </label>
            <p className="text-xs opacity-70">
              {tr(
                "The restore reads the manifest chain (full + incrementals) from the storage target; keep the whole chain until the restore is verified.",
                "La restauración lee la cadena de manifiestos (completo + incrementales) del destino de almacenamiento; conserva la cadena completa hasta verificar la restauración.",
              )}
            </p>
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => setRestoreFor(null)}>{tr("Cancel", "Cancelar")}</Button>
              <Button
                onClick={startRestore}
                disabled={busy !== null || !rRPKey || (rMode === "new" ? !rDS.trim() : (!rTargetVM || !rConfirm))}
              >
                {tr("Start restore", "Lanzar restauración")}
              </Button>
            </div>
          </div>
        )}
      </Modal>
      )}
      {/* Plan programado */}
      {planOpen && (
      <Modal kicker={tr("Scheduled backup", "Backup programado")} title={instance?.name ?? ""} onClose={() => setPlanOpen(false)}>
        <div className="grid gap-3">
          <Field label="VM">
            <Select value={pMoref} onChange={(e) => {
              setPMoref(e.target.value);
              const vm = vms.find((v) => v.moref_id === e.target.value);
              setPName(vm ? vm.name : "");
              setPTarget(bTarget || pTarget);
            }}>
              <option value="">{tr("— select —", "— elige —")}</option>
              {vms.filter((v) => !v.template).map((v) => (
                <option key={v.moref_id} value={v.moref_id}>{v.name} ({v.moref_id})</option>
              ))}
            </Select>
          </Field>
          <Field label={tr("Backup type", "Tipo de backup")}>
            <Select value={pType} onChange={(e) => setPType(e.target.value as BackupType)}>
              <option value="full">{tr("Full", "Completo")}</option>
              <option value="incremental">{tr("Incremental (CBT)", "Incremental (CBT)")}</option>
            </Select>
          </Field>
          <Field label={tr("Consistency", "Consistencia")}>
            <Select value={pConsistency} onChange={(e) => setPConsistency(e.target.value)}>
              <option value="snapshot">{tr("Snapshot (crash-consistent)", "Snapshot (crash-consistent)")}</option>
              <option value="quiesce">{tr("Quiesce (VMware Tools)", "Quiesce (VMware Tools)")}</option>
              <option value="shutdown">{tr("Clean shutdown + power on", "Apagado limpio + arranque")}</option>
              <option value="cold">{tr("Cold (only if powered off)", "Cold (solo si está apagada)")}</option>
            </Select>
          </Field>
          <Field label={tr("Cron schedule", "Programación (cron)")} hint="0 2 * * * = 02:00">
            <Input value={pSchedule} onChange={(e) => setPSchedule(e.target.value)} className="font-mono" />
          </Field>
          <Field label={tr("Storage target", "Destino de almacenamiento")}>
            <Select value={pTarget} onChange={(e) => setPTarget(e.target.value)}>
              <option value="">{tr("— select —", "— elige —")}</option>
              {targets.map((t2) => <option key={t2.id} value={t2.id}>{t2.name} ({t2.kind})</option>)}
            </Select>
          </Field>
          <div className="grid grid-cols-2 gap-2">
            <Field label={tr("Retention days (0 = default)", "Retención (0 = por defecto)")}>
              <Input value={pRetention} onChange={(e) => setPRetention(e.target.value)} inputMode="numeric" />
            </Field>
            <Field label={tr("RPO hours (0 = no alert)", "RPO horas (0 = sin alerta)")}>
              <Input value={pRPO} onChange={(e) => setPRPO(e.target.value)} inputMode="numeric" />
            </Field>
          </div>
          <label className="flex items-center gap-2 text-sm">
            <input type="checkbox" checked={pCBT} onChange={(e) => setPCBT(e.target.checked)} />
            {tr("Enable CBT", "Habilitar CBT")}
          </label>
          <p className="text-xs opacity-70">
            {tr(
              "An incremental plan chains with the latest point of the VM in the same target; the first run must be a full.",
              "Un plan incremental encadena con el último punto de la VM en el mismo destino; la primera ejecución debe ser completa.",
            )}
          </p>
          <div className="flex justify-end gap-2">
            <Button variant="ghost" onClick={() => setPlanOpen(false)}>{tr("Cancel", "Cancelar")}</Button>
            <Button onClick={createPlan} disabled={busy !== null || !pMoref || !pTarget || !pSchedule.trim()}>
              {tr("Create plan", "Crear plan")}
            </Button>
          </div>
        </div>
      </Modal>
      )}
    </div>
  );
}
