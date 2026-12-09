"use client";

import { useCallback, useEffect, useState } from "react";
import { Button, ErrorBox, Field, Input, cx } from "@/components/ui";
import {
  ApiError,
  api,
  type AgentList,
  type PVEInstanceSummary,
  type PVEStorageItem,
  type PVEStorageList,
  type PVEVMList,
  type RestorePoint,
  type RestorePointList,
  type RestorePointViewList,
  type StorageTargetList,
  type StorageTargetView,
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
  // Puntos de restauración por VM/LXC (clave instanceId/vmid).
  const [rps, setRps] = useState<Record<string, RestorePointViewList | null>>({});
  const [restoreFor, setRestoreFor] = useState<{ rp: string; vmid: number; kind: string } | null>(null);
  const [restoreMode, setRestoreMode] = useState<"in_place" | "new">("in_place");
  const [restoreTargetInstance, setRestoreTargetInstance] = useState("");
  const [restoreVerify, setRestoreVerify] = useState(true);
  const [restoreName, setRestoreName] = useState("");
  const [restoreVMID, setRestoreVMID] = useState("");
  const [backupPrompt, setBackupPrompt] = useState<{ instanceId: string; vmid: number; name: string } | null>(null);
  const [backupConsistency, setBackupConsistency] = useState<"snapshot" | "shutdown">("snapshot");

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
      const [inst, ag, tg] = await Promise.all([
        api<{ items: PVEInstanceSummary[] }>("/api/v1/admin/proxmox/instances", token),
        api<AgentList>("/api/v1/admin/agents", token),
        api<StorageTargetList>("/api/v1/admin/storage/targets", token),
      ]);
      setInstances(inst.items);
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
      setNotice(`P2V restore in progress (job ${out.job_id.slice(0, 8)}). Follow its progress in Jobs.`);
      setP2vInstanceId(null);
      setP2vVMID("");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Could not start the P2V restore.");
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
      setError(err instanceof ApiError ? err.message : "Could not query Proxmox.");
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
      setNotice("Instance saved.");
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Could not save the instance.");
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
      setError("Choose a storage target for VM and LXC backups.");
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
      const what = type === "lxc" ? `of LXC ${name || vmid}` : `of VM ${name || vmid}`;
      setNotice(`Backup ${what} in progress (job ${out.job_id.slice(0, 8)}). Follow its progress in Jobs.`);
      setBackupPrompt(null);
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Could not start the backup.");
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
      setError(err instanceof ApiError ? err.message : "Could not load restore points.");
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
          verify: restoreVerify,
        }),
      });
      setNotice(`Restore in progress (job ${out.job_id.slice(0, 8)}). Follow its progress in Jobs.`);
      setRestoreFor(null);
      setRestoreName("");
      setRestoreVMID("");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Could not start the restore.");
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
      setError(err instanceof ApiError ? err.message : "Could not delete.");
    } finally {
      setBusy(null);
    }
  }

  return (
    <div className="mx-auto max-w-6xl px-6 py-8">
      <div className="flex items-start justify-between gap-4">
        <div>
          <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
            Virtualization
          </p>
          <h1 className="mt-1 font-display text-4xl uppercase tracking-wide text-slate-100">
            Proxmox
          </h1>
          <p className="mt-2 max-w-2xl text-sm text-slate-400">
            Instances connected via API token. Backup and restore of
            VMs through the agent installed on the PVE node: link an agent to the
            instance, choose a storage target (S3 or physical path) and start backups or restore in place
            or as a new instance.
          </p>
        </div>
        <Button onClick={() => { setShowAdd((v) => !v); setEditingId(null); }}>
          {showAdd ? "Close" : "Add instance"}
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
            {editingId ? "Edit instance" : "New instance"}
          </p>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Name" hint="Label in the panel">
              <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="pve-home" required />
            </Field>
            <Field label="API URL" hint="https://host:8006">
              <Input value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://203.0.113.10:8006" required />
            </Field>
            <Field label="Token user" hint="e.g. root@pam">
              <Input value={tokenUser} onChange={(e) => setTokenUser(e.target.value)} required />
            </Field>
            <Field label="Token ID" hint="e.g. bdr">
              <Input value={tokenId} onChange={(e) => setTokenId(e.target.value)} required />
            </Field>
            <Field label="Token secret" hint={editingId ? "Empty = keep the current one" : "Stored encrypted (AES-256-GCM)"}>
              <Input
                type="password"
                value={tokenSecret}
                onChange={(e) => setTokenSecret(e.target.value)}
                required={!editingId}
              />
            </Field>
            <Field label="PVE node agent" hint="Install bdr-agent on the Proxmox node and select it here">
              <select
                value={agentId}
                onChange={(e) => setAgentId(e.target.value)}
                className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
              >
                <option value="">— no agent (inventory only) —</option>
                {agents.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.hostname} ({a.agent_version ?? "?"})
                  </option>
                ))}
              </select>
            </Field>
            <Field label="Verify TLS" hint="Disabled by default (PVE self-signed certificates)">
              <select
                value={verifyTLS ? "on" : "off"}
                onChange={(e) => setVerifyTLS(e.target.value === "on")}
                className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
              >
                <option value="off">Do not verify (self-signed)</option>
                <option value="on">Verify (installed CA)</option>
              </select>
            </Field>
          </div>
          {error ? <ErrorBox message={error} /> : null}
          <div className="flex justify-end gap-2">
            {editingId ? (
              <Button type="button" variant="ghost" onClick={() => { setShowAdd(false); setEditingId(null); }}>
                Cancel
              </Button>
            ) : null}
            <Button type="submit" loading={busy === "save"}>
              {editingId ? "Save changes" : "Register instance"}
            </Button>
          </div>
        </form>
      ) : null}

      {error && !showAdd ? <div className="mt-4"><ErrorBox message={error} /></div> : null}

      <div className="mt-8 space-y-6">
        {loading ? (
          <p className="text-sm text-slate-500">Loading…</p>
        ) : instances.length === 0 ? (
          <p className="text-sm text-slate-500">
            No instances registered. Add a Proxmox instance with an API token.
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
                    {inst.url} · {inst.last_check ?? "not verified"} ·{" "}
                    {boundAgent ? (
                      <span className="text-emerald-400">agent: {boundAgent.hostname}</span>
                    ) : (
                      <span className="text-alert">no agent on the node</span>
                    )}
                  </p>
                </div>
                <div className="flex flex-wrap gap-2">
                  <Button size="sm" variant="ghost" onClick={() => startEdit(inst.instance_id)}>Edit</Button>
                  <Button size="sm" variant="secondary"
                    disabled={!boundAgent}
                    loading={busy === `p2v-load-${inst.instance_id}`}
                    onClick={() => openP2VWizard(inst.instance_id)}>
                    Create VM from image (P2V)
                  </Button>
                  <Button size="sm" variant="ghost" loading={busy === inst.instance_id}
                    onClick={() => loadVMs(inst.instance_id)}>View VMs</Button>
                  <Button size="sm" variant="ghost" loading={busy === inst.instance_id}
                    onClick={() => remove(inst.instance_id)}>Delete</Button>
                </div>
              </div>

              <div className="mt-3">
                <Field label="VM backup target" hint="S3 or physical path target where segments and manifests are uploaded">
                  <select
                    value={targetSel[inst.instance_id] ?? ""}
                    onChange={(e) => setTargetSel((prev) => ({ ...prev, [inst.instance_id]: e.target.value }))}
                    className="w-full max-w-md border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                  >
                    <option value="">— choose target —</option>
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
                      <th className="py-2 pr-4">VMID</th>
                      <th className="py-2 pr-4">Name</th>
                      <th className="py-2 pr-4">Node</th>
                      <th className="py-2 pr-4">Status</th>
                      <th className="py-2 pr-4">RAM</th>
                      <th className="py-2 pr-4">Actions</th>
                    </tr>
                  </thead>
                  <tbody>
                    {vms[inst.instance_id]!.items.map((v) => {
                      const key = `${inst.instance_id}/${v.vmid}`;
                      const list = rps[key];
                      const isLXC = v.type === "lxc";
                      return (
                        <tr key={v.vmid} className="border-b border-ink-800/80 align-top text-sm text-slate-300">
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
                                Backup
                              </Button>
                              <Button size="sm" variant="ghost"
                                loading={busy === `rps-${key}`}
                                onClick={() => loadRPs(inst.instance_id, v.vmid)}>
                                Points
                              </Button>
                            </div>
                            {list ? (
                              <div className="mt-2 space-y-1.5">
                                {list.items.length === 0 ? (
                                  <p className="font-mono text-[10px] text-slate-600">no backups yet</p>
                                ) : (
                                  list.items.map((rp) => (
                                    <div key={rp.id} className="flex flex-wrap items-center gap-2 border border-ink-700 px-2 py-1">
                                      <span className="font-mono text-[10px] text-slate-400">
                                        {rp.created_at?.slice(0, 16).replace("T", " ")} · {Math.round((rp.size_bytes ?? 0) / (1 << 30))} GiB
                                      </span>
                                      <Button size="sm" variant="ghost"
                                        onClick={() => { setRestoreFor({ rp: rp.id, vmid: v.vmid, kind: rp.kind }); setRestoreMode("in_place"); setRestoreTargetInstance(inst.instance_id); }}>
                                        Restore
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
                  Press «View VMs» to query the inventory.
                </p>
              )}

              {p2vInstanceId === inst.instance_id ? (
                <form onSubmit={launchP2VRestore} className="mt-4 border border-ice/40 bg-ink-900/60 p-4">
                  <div className="flex items-start justify-between gap-3">
                    <div>
                      <p className="font-mono text-[10px] uppercase tracking-widest2 text-ice">
                        P2V · Create a new VM from an image / VSS backup
                      </p>
                      <p className="mt-1 text-xs text-slate-400">
                        Create a virtual machine on <strong className="text-slate-200">{inst.name}</strong> and write the disks
                        of the chosen restore point (including Windows images with VSS and folder exclusions).
                      </p>
                    </div>
                    <Button type="button" size="sm" variant="ghost" onClick={() => setP2vInstanceId(null)}>Close</Button>
                  </div>

                  {imageRPs.length === 0 ? (
                    <p className="mt-3 font-mono text-xs text-alert">
                      No full-machine image restore points (kind=image) available yet.
                    </p>
                  ) : (
                    <>
                      <div className="mt-4 grid gap-3 sm:grid-cols-2">
                        <Field label="Machine image to restore">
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
                        <Field label="Destination storage in Proxmox" hint="Only storages that support disks (images)">
                          <select
                            value={p2vStorage}
                            onChange={(e) => setP2vStorage(e.target.value)}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                            required
                          >
                            {(pveStorages[inst.instance_id] ?? []).length === 0 ? (
                              <option value="">No image storages detected</option>
                            ) : (
                              (pveStorages[inst.instance_id] ?? []).map((st) => (
                                <option key={st.storage} value={st.storage}>
                                  {st.storage} ({st.type}) · {Math.round((st.avail ?? 0) / (1 << 30))} GiB free
                                </option>
                              ))
                            )}
                          </select>
                        </Field>
                        <Field label="New VM name">
                          <Input value={p2vName} onChange={(e) => setP2vName(e.target.value)} placeholder="win11-pve" required />
                        </Field>
                        <Field label="VMID (optional)" hint="Empty = next free ID on the node">
                          <Input value={p2vVMID} onChange={(e) => setP2vVMID(e.target.value)} placeholder="120" inputMode="numeric" />
                        </Field>
                        <Field label="CPU (cores)">
                          <Input type="number" min={1} max={64} value={p2vCores} onChange={(e) => setP2vCores(e.target.value)} />
                        </Field>
                        <Field label="RAM (MiB)">
                          <Input type="number" min={512} step={512} value={p2vMemoryMiB} onChange={(e) => setP2vMemoryMiB(e.target.value)} />
                        </Field>
                        <Field label="Disk bus" hint="SATA boots Windows without prior VirtIO drivers">
                          <select
                            value={p2vDiskBus}
                            onChange={(e) => setP2vDiskBus(e.target.value as "sata" | "scsi")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="sata">SATA (recommended for physical Windows → VM)</option>
                            <option value="scsi">VirtIO SCSI (Linux or Windows with VirtIO installed)</option>
                          </select>
                        </Field>
                        <Field label="Network bridge">
                          <Input value={p2vNetBridge} onChange={(e) => setP2vNetBridge(e.target.value)} placeholder="vmbr0" />
                        </Field>
                        <Field label="Firmware">
                          <select
                            value={p2vFirmware}
                            onChange={(e) => setP2vFirmware(e.target.value as "auto" | "uefi" | "bios")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="auto">{tr("Automatic (detect from image)", "Automático (detectar desde la imagen)")}</option>
                            <option value="uefi">UEFI (OVMF + ESP)</option>
                            <option value="bios">Legacy BIOS (SeaBIOS)</option>
                          </select>
                        </Field>
                      </div>

                      <div className="mt-4 grid gap-2 sm:grid-cols-2">
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vNetLinkDown} onChange={(e) => setP2vNetLinkDown(e.target.checked)} className="accent-signal" />
                          Start with network disconnected (avoids IP/AD conflict)
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vTPM} onChange={(e) => setP2vTPM(e.target.checked)} className="accent-signal" />
                          Add vTPM 2.0 (recommended on Windows 11/Server)
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vSecureBoot} onChange={(e) => setP2vSecureBoot(e.target.checked)} disabled={p2vFirmware === "bios"} className="accent-signal" />
                          Secure Boot (preinstalled Microsoft keys)
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vVerify} onChange={(e) => setP2vVerify(e.target.checked)} className="accent-signal" />
                          Verify disks bit-for-bit (SHA-256) before booting
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vStart} onChange={(e) => setP2vStart(e.target.checked)} className="accent-signal" />
                          Start the VM automatically when finished
                        </label>
                      </div>

                      <div className="mt-4 flex justify-end gap-2">
                        <Button type="button" variant="ghost" onClick={() => setP2vInstanceId(null)}>Cancel</Button>
                        <Button type="submit" loading={busy === `p2v-go-${inst.instance_id}`} disabled={!p2vStorage || !p2vRpId}>
                          Create VM and restore
                        </Button>
                      </div>
                    </>
                  )}
                </form>
              ) : null}

              {backupPrompt && backupPrompt.instanceId === inst.instance_id ? (
                <div className="mt-4 border border-signal/50 bg-ink-900/70 p-4">
                  <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal">
                    Running VM backup · VM {backupPrompt.vmid} ({backupPrompt.name || "unnamed"})
                  </p>
                  <p className="mt-1 text-xs text-slate-400">
                    The VM is currently running. Choose how to capture a consistent disk image:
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
                        <strong className="text-slate-100">Hot snapshot (fsfreeze + qm snapshot)</strong>
                        <span className="mt-0.5 block text-slate-400">
                          Keeps the VM running. Checks storage free space first; if the storage does not support snapshots (no thin-provisioning) or lacks headroom, continues with an explicit <code className="text-signal">live_unquiesced</code> warning.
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
                        <strong className="text-slate-100">Shut down VM for cold backup</strong>
                        <span className="mt-0.5 block text-slate-400">
                          Cleanly shuts down the VM (<code className="text-signal">qm shutdown</code>), captures the disks completely at rest (0 extra snapshot space), and starts the VM again when finished.
                        </span>
                      </span>
                    </label>
                  </div>
                  <div className="mt-3 flex justify-end gap-2">
                    <Button variant="ghost" onClick={() => setBackupPrompt(null)}>Cancel</Button>
                    <Button
                      loading={busy === `bk-${backupPrompt.instanceId}-${backupPrompt.vmid}`}
                      onClick={() => backupGuest(backupPrompt.instanceId, backupPrompt.vmid, backupPrompt.name, "qemu", "running", backupConsistency)}
                    >
                      Start backup
                    </Button>
                  </div>
                </div>
              ) : null}

              {restoreFor ? (
                <div className="mt-4 border border-ink-600 bg-ink-900/50 p-4">
                  <p className="font-mono text-[10px] uppercase tracking-widest2 text-slate-400">
                    Restore {restoreFor.kind === "lxc" ? "LXC container" : "VM"} {restoreFor.vmid}
                  </p>
                  <div className="mt-3 grid gap-3 sm:grid-cols-2">
                    <Field label="Mode">
                      <select
                        value={restoreMode}
                        onChange={(e) => setRestoreMode(e.target.value as "in_place" | "new")}
                        className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                      >
                        {restoreFor.kind === "lxc" ? (
                          <>
                            <option value="in_place">In place (destroys and restores the container)</option>
                            <option value="new">New container (creates a CT with the same configuration)</option>
                          </>
                        ) : (
                          <>
                            <option value="in_place">In place (overwrites the VM disks)</option>
                            <option value="new">New instance (creates the VM with the same configuration)</option>
                          </>
                        )}
                      </select>
                    </Field>
                    <Field label="Destination instance">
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
                      <Field label={restoreFor.kind === "lxc" ? "New CT hostname" : "New VM name"}>
                        <Input value={restoreName} onChange={(e) => setRestoreName(e.target.value)}
                          placeholder={restoreFor.kind === "lxc" ? "web-restored" : "win11-restored"} />
                      </Field>
                      <Field label="VMID (optional)" hint="Empty = the node picks the next free one">
                        <Input value={restoreVMID} onChange={(e) => setRestoreVMID(e.target.value)}
                          placeholder="110" inputMode="numeric" />
                      </Field>
                      </>
                    ) : null}
                  </div>
                  <p className="mt-2 text-xs text-slate-500">
                    {restoreFor.kind === "lxc" ? (
                      <>The restore downloads the vzdump file verifying SHA-256 per segment and
                      restores it with <code className="text-signal">pct restore</code>. In place it stops, destroys and
                      restores the container with the backup config; in new mode it creates a CT with the hostname,
                      memory, network and rootfs from the manifest.</>
                    ) : (
                      <>The restore stops the VM (in place), rewrites the disks verifying
                      SHA-256 and boots it. In new mode, it creates the VM with cores, RAM, BIOS, network and
                      disks from the manifest.</>
                    )}
                  </p>
                  <label className="mt-3 flex items-center gap-2 text-xs text-slate-300">
                    <input
                      type="checkbox"
                      checked={restoreVerify}
                      onChange={(e) => setRestoreVerify(e.target.checked)}
                      className="accent-signal"
                    />
                    Verify disks bit-for-bit before booting (SHA-256 on the destination disk)
                  </label>
                  <div className="mt-3 flex justify-end gap-2">
                    <Button variant="ghost" onClick={() => setRestoreFor(null)}>Close</Button>
                    <Button loading={busy === `rs-${restoreFor.rp}`}
                      onClick={() => restoreVM(restoreTargetInstance, restoreFor.vmid, restoreFor.rp, restoreMode)}>
                      Restore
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
