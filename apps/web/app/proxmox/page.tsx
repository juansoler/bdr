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
  const [p2vFirmware, setP2vFirmware] = useState<"uefi" | "bios">("uefi");
  const [p2vTPM, setP2vTPM] = useState(true);
  const [p2vSecureBoot, setP2vSecureBoot] = useState(true);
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
      setError(err instanceof ApiError ? err.message : "No se pudieron cargar las instancias.");
    } finally {
      setLoading(false);
    }
  }, [token]);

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

    const inv = srcAgent?.inventory;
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
    const fw = inv?.firmware?.mode === "bios" ? "bios" : "uefi";
    setP2vFirmware(fw);
    setP2vTPM(isWin && fw === "uefi");
    setP2vSecureBoot(inv?.firmware?.secure_boot ?? isWin);
  }, [agents]);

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
      setError(err instanceof ApiError ? err.message : "No se pudieron cargar las imágenes o storages de Proxmox.");
    } finally {
      setBusy(null);
    }
  }, [token, applyP2VDefaultsForRP]);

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
      setError("Selecciona una imagen de equipo para restaurar.");
      return;
    }
    if (!p2vStorage) {
      setError("Selecciona el storage destino en Proxmox.");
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
          firmware: p2vFirmware,
          tpm: p2vTPM,
          secure_boot: p2vSecureBoot,
          verify: p2vVerify,
          start_after_restore: p2vStart,
        }),
      });
      setNotice(`Restauración P2V en marcha (job ${out.job_id.slice(0, 8)}). Consulta su progreso en Jobs.`);
      setP2vInstanceId(null);
      setP2vVMID("");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "No se pudo lanzar la restauración P2V.");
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
      setError(err instanceof ApiError ? err.message : "No se pudo consultar Proxmox.");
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
      setNotice("Instancia guardada.");
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "No se pudo guardar la instancia.");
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

  async function backupGuest(instanceId: string, vmid: number, name: string, type: string) {
    const storage = targetSel[instanceId];
    if (!storage) {
      setError("Elige un destino de almacenamiento para los backups de VMs y LXC.");
      return;
    }
    setBusy(`bk-${instanceId}-${vmid}`);
    setError(null);
    const base = type === "lxc"
      ? `/api/v1/admin/proxmox/instances/${instanceId}/lxc/${vmid}/backup`
      : `/api/v1/admin/proxmox/instances/${instanceId}/vms/${vmid}/backup`;
    try {
      const out = await api<{ job_id: string }>(base, token,
        { method: "POST", body: JSON.stringify({ storage_target_id: storage }) });
      const what = type === "lxc" ? `del LXC ${name || vmid}` : `de la VM ${name || vmid}`;
      setNotice(`Backup ${what} en marcha (job ${out.job_id.slice(0, 8)}). Consulta su progreso en Jobs.`);
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "No se pudo lanzar el backup.");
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
      setError(err instanceof ApiError ? err.message : "No se pudieron cargar los puntos de restauración.");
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
      setNotice(`Restauración en marcha (job ${out.job_id.slice(0, 8)}). Consulta su progreso en Jobs.`);
      setRestoreFor(null);
      setRestoreName("");
      setRestoreVMID("");
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "No se pudo lanzar la restauración.");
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
      setError(err instanceof ApiError ? err.message : "No se pudo eliminar.");
    } finally {
      setBusy(null);
    }
  }

  return (
    <div className="mx-auto max-w-6xl px-6 py-8">
      <div className="flex items-start justify-between gap-4">
        <div>
          <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
            Virtualización
          </p>
          <h1 className="mt-1 font-display text-4xl uppercase tracking-wide text-slate-100">
            Proxmox
          </h1>
          <p className="mt-2 max-w-2xl text-sm text-slate-400">
            Instancias conectadas por token de API. Backup y restauración de
            VMs vía el agente instalado en el nodo PVE: vincula un agente a la
            instancia, elige un destino de almacenamiento (S3 o ruta física) y lanza backups o restaura en sitio
            o como instancia nueva.
          </p>
        </div>
        <Button onClick={() => { setShowAdd((v) => !v); setEditingId(null); }}>
          {showAdd ? "Cerrar" : "Añadir instancia"}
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
            {editingId ? "Editar instancia" : "Nueva instancia"}
          </p>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label="Nombre" hint="Etiqueta en el panel">
              <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="pve-casa" required />
            </Field>
            <Field label="URL de la API" hint="https://host:8006">
              <Input value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://203.0.113.10:8006" required />
            </Field>
            <Field label="Usuario del token" hint="p. ej. root@pam">
              <Input value={tokenUser} onChange={(e) => setTokenUser(e.target.value)} required />
            </Field>
            <Field label="ID del token" hint="p. ej. bdr">
              <Input value={tokenId} onChange={(e) => setTokenId(e.target.value)} required />
            </Field>
            <Field label="Secreto del token" hint={editingId ? "Vacío = conserva el actual" : "Se guarda cifrado (AES-256-GCM)"}>
              <Input
                type="password"
                value={tokenSecret}
                onChange={(e) => setTokenSecret(e.target.value)}
                required={!editingId}
              />
            </Field>
            <Field label="Agente del nodo PVE" hint="Instala bdr-agent en el nodo Proxmox y selecciónalo aquí">
              <select
                value={agentId}
                onChange={(e) => setAgentId(e.target.value)}
                className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
              >
                <option value="">— sin agente (solo inventario) —</option>
                {agents.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.hostname} ({a.agent_version ?? "?"})
                  </option>
                ))}
              </select>
            </Field>
            <Field label="Verificar TLS" hint="Desactivado por defecto (certificados autofirmados de PVE)">
              <select
                value={verifyTLS ? "on" : "off"}
                onChange={(e) => setVerifyTLS(e.target.value === "on")}
                className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
              >
                <option value="off">No verificar (autofirmado)</option>
                <option value="on">Verificar (CA instalada)</option>
              </select>
            </Field>
          </div>
          {error ? <ErrorBox message={error} /> : null}
          <div className="flex justify-end gap-2">
            {editingId ? (
              <Button type="button" variant="ghost" onClick={() => { setShowAdd(false); setEditingId(null); }}>
                Cancelar
              </Button>
            ) : null}
            <Button type="submit" loading={busy === "save"}>
              {editingId ? "Guardar cambios" : "Registrar instancia"}
            </Button>
          </div>
        </form>
      ) : null}

      {error && !showAdd ? <div className="mt-4"><ErrorBox message={error} /></div> : null}

      <div className="mt-8 space-y-6">
        {loading ? (
          <p className="text-sm text-slate-500">Cargando…</p>
        ) : instances.length === 0 ? (
          <p className="text-sm text-slate-500">
            Sin instancias registradas. Añade una instancia de Proxmox con un token de API.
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
                    {inst.url} · {inst.last_check ?? "sin verificar"} ·{" "}
                    {boundAgent ? (
                      <span className="text-emerald-400">agente: {boundAgent.hostname}</span>
                    ) : (
                      <span className="text-alert">sin agente en el nodo</span>
                    )}
                  </p>
                </div>
                <div className="flex flex-wrap gap-2">
                  <Button size="sm" variant="ghost" onClick={() => startEdit(inst.instance_id)}>Editar</Button>
                  <Button size="sm" variant="secondary"
                    disabled={!boundAgent}
                    loading={busy === `p2v-load-${inst.instance_id}`}
                    onClick={() => openP2VWizard(inst.instance_id)}>
                    Crear VM desde imagen (P2V)
                  </Button>
                  <Button size="sm" variant="ghost" loading={busy === inst.instance_id}
                    onClick={() => loadVMs(inst.instance_id)}>Ver VMs</Button>
                  <Button size="sm" variant="ghost" loading={busy === inst.instance_id}
                    onClick={() => remove(inst.instance_id)}>Eliminar</Button>
                </div>
              </div>

              <div className="mt-3">
                <Field label="Destino de backups de VM" hint="Destino S3 o ruta física donde se suben los segmentos y manifiestos">
                  <select
                    value={targetSel[inst.instance_id] ?? ""}
                    onChange={(e) => setTargetSel((prev) => ({ ...prev, [inst.instance_id]: e.target.value }))}
                    className="w-full max-w-md border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                  >
                    <option value="">— elige destino —</option>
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
                      <th className="py-2 pr-4">Nombre</th>
                      <th className="py-2 pr-4">Nodo</th>
                      <th className="py-2 pr-4">Estado</th>
                      <th className="py-2 pr-4">RAM</th>
                      <th className="py-2 pr-4">Acciones</th>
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
                                onClick={() => backupGuest(inst.instance_id, v.vmid, v.name, v.type)}>
                                Backup
                              </Button>
                              <Button size="sm" variant="ghost"
                                loading={busy === `rps-${key}`}
                                onClick={() => loadRPs(inst.instance_id, v.vmid)}>
                                Puntos
                              </Button>
                            </div>
                            {list ? (
                              <div className="mt-2 space-y-1.5">
                                {list.items.length === 0 ? (
                                  <p className="font-mono text-[10px] text-slate-600">sin backups aún</p>
                                ) : (
                                  list.items.map((rp) => (
                                    <div key={rp.id} className="flex flex-wrap items-center gap-2 border border-ink-700 px-2 py-1">
                                      <span className="font-mono text-[10px] text-slate-400">
                                        {rp.created_at?.slice(0, 16).replace("T", " ")} · {Math.round((rp.size_bytes ?? 0) / (1 << 30))} GiB
                                      </span>
                                      <Button size="sm" variant="ghost"
                                        onClick={() => { setRestoreFor({ rp: rp.id, vmid: v.vmid, kind: rp.kind }); setRestoreMode("in_place"); setRestoreTargetInstance(inst.instance_id); }}>
                                        Restaurar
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
                  Pulsa «Ver VMs» para consultar el inventario.
                </p>
              )}

              {p2vInstanceId === inst.instance_id ? (
                <form onSubmit={launchP2VRestore} className="mt-4 border border-ice/40 bg-ink-900/60 p-4">
                  <div className="flex items-start justify-between gap-3">
                    <div>
                      <p className="font-mono text-[10px] uppercase tracking-widest2 text-ice">
                        P2V · Crear VM nueva desde backup de imagen / VSS
                      </p>
                      <p className="mt-1 text-xs text-slate-400">
                        Crea una máquina virtual en <strong className="text-slate-200">{inst.name}</strong> y vuelca los discos
                        del punto de recuperación elegido (incluidas imágenes Windows con VSS y exclusiones de carpetas).
                      </p>
                    </div>
                    <Button type="button" size="sm" variant="ghost" onClick={() => setP2vInstanceId(null)}>Cerrar</Button>
                  </div>

                  {imageRPs.length === 0 ? (
                    <p className="mt-3 font-mono text-xs text-alert">
                      No hay puntos de recuperación de imagen completa (kind=image) disponibles todavía.
                    </p>
                  ) : (
                    <>
                      <div className="mt-4 grid gap-3 sm:grid-cols-2">
                        <Field label="Imagen de equipo a restaurar">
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
                        <Field label="Storage destino en Proxmox" hint="Solo storages que admiten discos (images)">
                          <select
                            value={p2vStorage}
                            onChange={(e) => setP2vStorage(e.target.value)}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                            required
                          >
                            {(pveStorages[inst.instance_id] ?? []).length === 0 ? (
                              <option value="">Sin storages de imágenes detectados</option>
                            ) : (
                              (pveStorages[inst.instance_id] ?? []).map((st) => (
                                <option key={st.storage} value={st.storage}>
                                  {st.storage} ({st.type}) · {Math.round((st.avail ?? 0) / (1 << 30))} GiB libres
                                </option>
                              ))
                            )}
                          </select>
                        </Field>
                        <Field label="Nombre de la nueva VM">
                          <Input value={p2vName} onChange={(e) => setP2vName(e.target.value)} placeholder="win11-pve" required />
                        </Field>
                        <Field label="VMID (opcional)" hint="Vacío = siguiente ID libre en el nodo">
                          <Input value={p2vVMID} onChange={(e) => setP2vVMID(e.target.value)} placeholder="120" inputMode="numeric" />
                        </Field>
                        <Field label="CPU (cores)">
                          <Input type="number" min={1} max={64} value={p2vCores} onChange={(e) => setP2vCores(e.target.value)} />
                        </Field>
                        <Field label="Memoria RAM (MiB)">
                          <Input type="number" min={512} step={512} value={p2vMemoryMiB} onChange={(e) => setP2vMemoryMiB(e.target.value)} />
                        </Field>
                        <Field label="Bus de disco" hint="SATA arranca Windows sin drivers VirtIO previos">
                          <select
                            value={p2vDiskBus}
                            onChange={(e) => setP2vDiskBus(e.target.value as "sata" | "scsi")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="sata">SATA (recomendado para Windows físico → VM)</option>
                            <option value="scsi">VirtIO SCSI (Linux o Windows con VirtIO instalado)</option>
                          </select>
                        </Field>
                        <Field label="Bridge de red">
                          <Input value={p2vNetBridge} onChange={(e) => setP2vNetBridge(e.target.value)} placeholder="vmbr0" />
                        </Field>
                        <Field label="Firmware">
                          <select
                            value={p2vFirmware}
                            onChange={(e) => setP2vFirmware(e.target.value as "uefi" | "bios")}
                            className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                          >
                            <option value="uefi">UEFI (OVMF + ESP)</option>
                            <option value="bios">Legacy BIOS (SeaBIOS)</option>
                          </select>
                        </Field>
                      </div>

                      <div className="mt-4 grid gap-2 sm:grid-cols-2">
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vNetLinkDown} onChange={(e) => setP2vNetLinkDown(e.target.checked)} className="accent-signal" />
                          Iniciar con red desconectada (evita conflicto de IP/AD)
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vTPM} onChange={(e) => setP2vTPM(e.target.checked)} className="accent-signal" />
                          Añadir vTPM 2.0 (recomendado en Windows 11/Server)
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vSecureBoot} onChange={(e) => setP2vSecureBoot(e.target.checked)} disabled={p2vFirmware !== "uefi"} className="accent-signal" />
                          Secure Boot (claves Microsoft preinstaladas)
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vVerify} onChange={(e) => setP2vVerify(e.target.checked)} className="accent-signal" />
                          Verificar discos bit a bit (SHA-256) antes de arrancar
                        </label>
                        <label className="flex items-center gap-2 text-xs text-slate-300">
                          <input type="checkbox" checked={p2vStart} onChange={(e) => setP2vStart(e.target.checked)} className="accent-signal" />
                          Arrancar la VM automáticamente al finalizar
                        </label>
                      </div>

                      <div className="mt-4 flex justify-end gap-2">
                        <Button type="button" variant="ghost" onClick={() => setP2vInstanceId(null)}>Cancelar</Button>
                        <Button type="submit" loading={busy === `p2v-go-${inst.instance_id}`} disabled={!p2vStorage || !p2vRpId}>
                          Crear VM y restaurar
                        </Button>
                      </div>
                    </>
                  )}
                </form>
              ) : null}

              {restoreFor ? (
                <div className="mt-4 border border-ink-600 bg-ink-900/50 p-4">
                  <p className="font-mono text-[10px] uppercase tracking-widest2 text-slate-400">
                    Restaurar {restoreFor.kind === "lxc" ? "contenedor LXC" : "VM"} {restoreFor.vmid}
                  </p>
                  <div className="mt-3 grid gap-3 sm:grid-cols-2">
                    <Field label="Modo">
                      <select
                        value={restoreMode}
                        onChange={(e) => setRestoreMode(e.target.value as "in_place" | "new")}
                        className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                      >
                        {restoreFor.kind === "lxc" ? (
                          <>
                            <option value="in_place">En sitio (destruye y restaura el contenedor)</option>
                            <option value="new">Contenedor nuevo (crea un CT con la misma configuración)</option>
                          </>
                        ) : (
                          <>
                            <option value="in_place">En sitio (sobrescribe los discos de la VM)</option>
                            <option value="new">Instancia nueva (crea la VM con la misma configuración)</option>
                          </>
                        )}
                      </select>
                    </Field>
                    <Field label="Instancia destino">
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
                      <Field label={restoreFor.kind === "lxc" ? "Hostname del nuevo CT" : "Nombre de la nueva VM"}>
                        <Input value={restoreName} onChange={(e) => setRestoreName(e.target.value)}
                          placeholder={restoreFor.kind === "lxc" ? "web-restaurada" : "win11-restaurada"} />
                      </Field>
                      <Field label="VMID (opcional)" hint="Vacío = el nodo elige el siguiente libre">
                        <Input value={restoreVMID} onChange={(e) => setRestoreVMID(e.target.value)}
                          placeholder="110" inputMode="numeric" />
                      </Field>
                      </>
                    ) : null}
                  </div>
                  <p className="mt-2 text-xs text-slate-500">
                    {restoreFor.kind === "lxc" ? (
                      <>La restauración descarga el archivo vzdump verificando SHA-256 por segmento y lo
                      repone con <code className="text-signal">pct restore</code>. En sitio detiene, destruye y
                      restaura el contenedor con la config del backup; en modo nuevo crea un CT con hostname,
                      memoria, red y rootfs del manifiesto.</>
                    ) : (
                      <>La restauración detiene la VM (en sitio), reescribe los discos verificando
                      SHA-256 y la arranca. En modo nueva, crea la VM con cores, RAM, BIOS, red y
                      discos del manifiesto.</>
                    )}
                  </p>
                  <label className="mt-3 flex items-center gap-2 text-xs text-slate-300">
                    <input
                      type="checkbox"
                      checked={restoreVerify}
                      onChange={(e) => setRestoreVerify(e.target.checked)}
                      className="accent-signal"
                    />
                    Verificar discos bit a bit antes de arrancar (SHA-256 en disco destino)
                  </label>
                  <div className="mt-3 flex justify-end gap-2">
                    <Button variant="ghost" onClick={() => setRestoreFor(null)}>Cerrar</Button>
                    <Button loading={busy === `rs-${restoreFor.rp}`}
                      onClick={() => restoreVM(restoreTargetInstance, restoreFor.vmid, restoreFor.rp, restoreMode)}>
                      Restaurar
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
