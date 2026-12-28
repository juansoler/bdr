"use client";

import Link from "next/link";
import { Suspense, useCallback, useEffect, useMemo, useState } from "react";
import { useSearchParams } from "next/navigation";
import { AgentDetailView } from "./AgentDetailView";
import { EnrollmentModal } from "@/components/EnrollmentModal";
import { RescueMediaModal } from "@/components/RescueMediaModal";
import { JobDetailModal } from "@/components/JobDetailModal";
import { RevokeModal } from "@/components/RevokeModal";
import { DeleteAgentModal } from "@/components/DeleteAgentModal";
import {
  Badge,
  Button,
  Card,
  EmptyState,
  ErrorBox,
  Field,
  Input,
  PageHeader,
  Select,
  StatusBadge,
  cx,
} from "@/components/ui";
import { useAuth } from "@/lib/auth";
import { usePolling } from "@/lib/usePolling";
import { useT } from "@/lib/language-context";
import {
  ApiError,
  api,
  type Agent,
  type AgentList,
  type AgentMigrateRequest,
  type Job,
  type JobList,
  type PlanList,
  type PVEInstanceSummary,
  type PVEMigrateResponse,
  type PVEStorageItem,
  type PVEStorageList,
  type VMwareInstanceList,
  type VMwareInstanceView,
  type VMwareInventorySnapshot,
} from "@/lib/api";
import { formatDateTime, interfaceSummary, networkSummary, primaryIP, shortId, timeAgo } from "@/lib/format";

function AgentsList() {
  const t = useT();
  const { token } = useAuth();
  const [agents, setAgents] = useState<Agent[]>([]);
  const [jobs, setJobs] = useState<Job[]>([]);
  const [plans, setPlans] = useState<PlanList["items"]>([]);
  const [query, setQuery] = useState("");
  const [loading, setLoading] = useState(true);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  // Migración P2V directa desde equipo físico hacia Proxmox o VMware.
  const [migrateAgent, setMigrateAgent] = useState<Agent | null>(null);
  const [mKind, setMKind] = useState<"proxmox" | "vmware">("proxmox");
  const [pveInstances, setPveInstances] = useState<PVEInstanceSummary[]>([]);
  const [vmwInstances, setVmwInstances] = useState<VMwareInstanceView[]>([]);
  const [mTargetInst, setMTargetInst] = useState("");
  const [mTargetName, setMTargetName] = useState("");
  const [pveStorages, setPveStorages] = useState<PVEStorageItem[]>([]);
  const [mPveStorage, setMPveStorage] = useState("");
  const [mPveVMID, setMPveVMID] = useState("");
  const [mDiskBus, setMDiskBus] = useState<"sata" | "scsi">("sata");
  const [mNetBridge, setMNetBridge] = useState("vmbr0");
  const [mNetModel, setMNetModel] = useState<"e1000" | "virtio">("e1000");
  const [mStartAfter, setMStartAfter] = useState(false);
  const [vmwInv, setVmwInv] = useState<Exclude<VMwareInventorySnapshot["Data"], string> | null>(null);
  const [mVmwDS, setMVmwDS] = useState("");
  const [mVmwCtl, setMVmwCtl] = useState<"lsilogicsas" | "pvscsi" | "sata">("lsilogicsas");
  const [mVmwNet, setMVmwNet] = useState("VM Network");
  const [mVmwConnectNICs, setMVmwConnectNICs] = useState(false);
  const [mVmwPowerOn, setMVmwPowerOn] = useState(false);
  const [mFirmware, setMFirmware] = useState<"" | "uefi" | "bios">("");
  const [mBusy, setMBusy] = useState(false);

  useEffect(() => {
    if (!migrateAgent || mKind !== "proxmox" || !mTargetInst) {
      setPveStorages([]);
      return;
    }
    let cancelled = false;
    api<PVEStorageList>(`/api/v1/admin/proxmox/instances/${mTargetInst}/storage`, token)
      .then((list) => {
        if (cancelled) return;
        const filtered = (list.items ?? []).filter((s) => s.content.includes("images"));
        setPveStorages(filtered);
        if (filtered.length) {
          setMPveStorage((prev) =>
            filtered.some((s) => s.storage === prev) ? prev : filtered[0].storage,
          );
        }
      })
      .catch(() => { if (!cancelled) setPveStorages([]); });
    return () => { cancelled = true; };
  }, [migrateAgent, mKind, mTargetInst, token]);

  useEffect(() => {
    if (!migrateAgent || mKind !== "vmware" || !mTargetInst) {
      setVmwInv(null);
      return;
    }
    let cancelled = false;
    api<VMwareInventorySnapshot>(`/api/v1/admin/vmware/instances/${mTargetInst}/inventory`, token)
      .then((inv) => {
        if (cancelled) return;
        const data = typeof inv.Data === "string"
          ? (JSON.parse(inv.Data) as Exclude<VMwareInventorySnapshot["Data"], string>)
          : inv.Data;
        setVmwInv(data ?? null);
        if (data?.datastores?.length) {
          setMVmwDS((prev) =>
            data.datastores!.some((d) => d.moref_id === prev) ? prev : data.datastores![0].moref_id,
          );
        }
        if (data?.networks?.length) {
          setMVmwNet((prev) =>
            data.networks!.some((n) => n.name === prev) ? prev : (data.networks![0].name ?? "VM Network"),
          );
        }
      })
      .catch(() => { if (!cancelled) setVmwInv(null); });
    return () => { cancelled = true; };
  }, [migrateAgent, mKind, mTargetInst, token]);
  const [notice, setNotice] = useState<string | null>(null);
  const [showEnroll, setShowEnroll] = useState(false);
  const [showRescueISO, setShowRescueISO] = useState(false);
  const [revokeTarget, setRevokeTarget] = useState<Agent | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<Agent | null>(null);
  const [detailJob, setDetailJob] = useState<Job | null>(null);

  const load = useCallback(async () => {
    try {
      const [a, j, p] = await Promise.all([
        api<AgentList>("/api/v1/admin/agents", token),
        api<JobList>("/api/v1/admin/jobs", token),
        api<PlanList>("/api/v1/admin/backup-plans", token),
      ]);
      setAgents(a.items ?? []);
      setJobs(j.items ?? []);
      setPlans(p.items ?? []);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : t("Could not load the inventory.", "No se pudo cargar el inventario."));
    } finally {
      setLoading(false);
    }
  }, [token, t]);

  useEffect(() => {
    load();
  }, [load]);
  usePolling(load, 5000);

  const visible = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return agents;
    return agents.filter(
      (a) =>
        a.hostname.toLowerCase().includes(q) ||
        a.os_version.toLowerCase().includes(q) ||
        a.id.toLowerCase().includes(q) ||
        networkSummary(a.inventory).toLowerCase().includes(q) ||
        (a.groups ?? []).some((g) => g.name.toLowerCase().includes(q)),
    );
  }, [agents, query]);

  async function backup(agent: Agent) {
    setBusyId(agent.id);
    setError(null);
    setNotice(null);
    try {
      const out = await api<{ job_id: string; state: string }>(
        `/api/v1/admin/agents/${agent.id}/backup`,
        token,
        { method: "POST", body: "{}" },
      );
      setNotice(t(`Job ${shortId(out.job_id)} queued for ${agent.hostname}.`, `Trabajo ${shortId(out.job_id)} en cola para ${agent.hostname}.`));
      await load();
    } catch (err) {
      if (err instanceof ApiError && err.code === "E_PLAN_REQUIRED") {
        setError(t(`${agent.hostname} has no plan assigned. Create or assign a plan first.`, `${agent.hostname} no tiene un plan asignado. Crea o asigna un plan primero.`));
      } else {
        setError(err instanceof Error ? err.message : t("Could not start the backup.", "No se pudo iniciar la copia."));
      }
    } finally {
      setBusyId(null);
    }
  }

  async function openMigrateP2V(agent: Agent) {
    setError(null);
    setNotice(null);
    setMigrateAgent(agent);
    const isWin = agent.os_family === "windows";
    setMTargetName(`${agent.hostname}-vm`);
    setMDiskBus(isWin ? "sata" : "scsi");
    setMNetModel(isWin ? "e1000" : "virtio");
    setMNetBridge("vmbr0");
    setMPveVMID("");
    setMStartAfter(false);
    setMVmwCtl("lsilogicsas");
    setMVmwConnectNICs(false);
    setMVmwPowerOn(false);
    setMFirmware("");

    try {
      const [pveRes, vmwRes] = await Promise.all([
        api<{ items: PVEInstanceSummary[] }>("/api/v1/admin/proxmox/instances", token).catch(() => ({ items: [] })),
        api<VMwareInstanceList>("/api/v1/admin/vmware/instances", token).catch(() => ({ items: [] })),
      ]);
      const pList = pveRes.items ?? [];
      const vList = vmwRes.items ?? [];
      setPveInstances(pList);
      setVmwInstances(vList);
      if (pList.length > 0) {
        setMKind("proxmox");
        setMTargetInst(pList[0].instance_id);
      } else if (vList.length > 0) {
        setMKind("vmware");
        setMTargetInst(vList[0].id);
      } else {
        setMTargetInst("");
      }
    } catch {
      setPveInstances([]);
      setVmwInstances([]);
    }
  }

  async function submitMigrateP2V() {
    if (!migrateAgent || !mTargetInst) return;
    setMBusy(true);
    setError(null);
    setNotice(null);
    try {
      const body: AgentMigrateRequest = {
        target_kind: mKind,
        target_instance_id: mTargetInst,
        target_name: mTargetName.trim() || undefined,
        firmware: mFirmware || undefined,
      };
      if (mKind === "proxmox") {
        body.target_storage = mPveStorage.trim();
        if (mPveVMID.trim()) body.target_vmid = Number(mPveVMID);
        body.disk_bus = mDiskBus;
        body.net_bridge = mNetBridge.trim() || "vmbr0";
        body.net_model = mNetModel;
        body.start_after = mStartAfter;
      } else {
        body.target_datastore = mVmwDS.trim();
        body.disk_controller = mVmwCtl;
        body.network = mVmwNet.trim() || undefined;
        body.connect_nics = mVmwConnectNICs;
        body.power_on = mVmwPowerOn;
      }
      const res = await api<PVEMigrateResponse>(
        `/api/v1/admin/agents/${migrateAgent.id}/migrate`,
        token,
        { method: "POST", body: JSON.stringify(body) },
      );
      if (res.target_kind === "vmware") {
        setNotice(t(
          `Direct P2V to VMware queued (job ${res.job_id}).`,
          `Migración P2V directa a VMware encolada (job ${res.job_id}).`,
        ));
      } else {
        setNotice(t(
          `Direct P2V to Proxmox queued (source ${res.send_job_id}, target ${res.recv_job_id}).`,
          `Migración P2V directa a Proxmox encolada (emisor ${res.send_job_id}, receptor ${res.recv_job_id}).`,
        ));
      }
      setMigrateAgent(null);
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : t("Could not start P2V migration.", "No se pudo iniciar la migración P2V."));
    } finally {
      setMBusy(false);
    }
  }

  return (
    <div className="space-y-6">
      <PageHeader
        kicker={t("02 / Inventory", "02 / Inventario")}
        title={t("Agents", "Equipos")}
        description={t("Enrolled machines, their contact status and the last known run. Start a backup, open details or revoke access.", "Máquinas registradas, su estado de contacto y la última ejecución conocida. Inicia una copia, abre los detalles o revoca el acceso.")}
        actions={
          <>
            <Button variant="secondary" onClick={load} loading={loading}>
              {t("Refresh", "Actualizar")}
            </Button>
            <Button variant="secondary" onClick={() => setShowRescueISO(true)}>
              {t("Rescue media (ISO)", "Medios de rescate (ISO)")}
            </Button>
            <Button onClick={() => setShowEnroll(true)}>{t("Install agent", "Instalar equipo")}</Button>
          </>
        }
      />

      {error ? <ErrorBox message={error} onRetry={load} /> : null}
      {notice ? (
        <div className="border border-signal/30 bg-signal/5 px-4 py-3 font-mono text-xs text-signal">
          {notice}
        </div>
      ) : null}

      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-ink-700 px-4 py-3">
          <div className="flex items-center gap-3">
            <span className="font-mono text-[9px] uppercase tracking-widest2 text-slate-500">
              {visible.length} of {agents.length}
            </span>
            <span className="hidden font-mono text-[9px] uppercase tracking-widest2 text-slate-600 sm:inline">
              refresh 5 s
            </span>
          </div>
          <div className="w-full sm:w-72">
            <Input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Search by hostname, IP, group, OS or ID…"
              className="py-2 text-xs"
            />
          </div>
        </div>

        {visible.length === 0 ? (
          <div className="p-5">
            <EmptyState
              index="00 / FLEET"
              title={agents.length === 0 ? t("No agents", "Sin equipos") : t("No matches", "Sin coincidencias")}
              description={
                agents.length === 0
                  ? t("Generate a one-time token and run enrollment on the machine. It will appear here after its first heartbeat.", "Genera un token de un solo uso y ejecuta el registro en la máquina. Aparecerá aquí tras su primer latido.")
                  : t("Try another hostname, group, operating system or identifier.", "Prueba otro nombre, grupo, sistema operativo o identificador.")
              }
              action={
                agents.length === 0 ? (
                  <Button onClick={() => setShowEnroll(true)}>{t("Generate token", "Generar token")}</Button>
                ) : null
              }
            />
          </div>
        ) : (
          <div className="scroll-thin overflow-x-auto">
            <table className="w-full min-w-[1200px] border-collapse text-left">
              <thead>
                <tr className="border-b border-ink-700 font-mono text-[9px] uppercase tracking-[0.16em] text-slate-500">
                  <th className="px-4 py-3 font-normal">{t("Agent", "Equipo")}</th>
                  <th className="px-4 py-3 font-normal">{t("Status", "Estado")}</th>
                  <th className="px-4 py-3 font-normal">{t("System", "Sistema")}</th>
                  <th className="px-4 py-3 font-normal">{t("Hardware", "Hardware")}</th>
                  <th className="px-4 py-3 font-normal">{t("Network", "Red")}</th>
                  <th className="px-4 py-3 font-normal">{t("Groups", "Grupos")}</th>
                  <th className="px-4 py-3 font-normal">{t("Backups", "Copias")}</th>
                  <th className="px-4 py-3 font-normal">{t("Last job", "Último trabajo")}</th>
                  <th className="px-4 py-3 text-right font-normal">{t("Actions", "Acciones")}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((agent) => {
                  const lastJob = jobs.find((j) => j.agent_id === agent.id);
                  const inv = agent.inventory;
                  const online = agent.status === "online";
                  const groups = agent.groups ?? [];
                  return (
                    <tr
                      key={agent.id}
                      className="border-b border-ink-800/80 align-top text-sm transition hover:bg-white/[0.025]"
                    >
                      <td className="px-4 py-4">
                        <div className="flex items-start gap-3">
                          <span
                            className={cx(
                              "mt-1 h-2 w-2 shrink-0",
                              online
                                ? "bg-signal dot-live"
                                : agent.status === "offline"
                                  ? "bg-danger"
                                  : "bg-alert",
                            )}
                          />
                          <div>
                            <Link
                              href={`/agents?id=${agent.id}`}
                              className="font-display text-lg uppercase leading-none tracking-[0.1em] text-slate-100 transition hover:text-signal"
                            >
                              {agent.hostname}
                            </Link>
                            <p className="mt-1 font-mono text-[10px] text-slate-600" title={agent.id}>
                              {shortId(agent.id)} · seen {timeAgo(agent.last_seen_at)}
                            </p>
                          </div>
                        </div>
                      </td>
                      <td className="px-4 py-4">
                        <StatusBadge status={agent.status} />
                      </td>
                      <td className="px-4 py-4">
                        <p className="text-xs text-slate-300">{agent.os_version || agent.os_family}</p>
                        <p className="mt-0.5 font-mono text-[10px] text-slate-600">{agent.arch}</p>
                      </td>
                       <td className="px-4 py-4 font-mono text-[11px] text-slate-400">
                         <p>{inv ? `${inv.cpu_cores} vCPU` : "—"}</p>
                         <p className="mt-0.5 text-slate-600">
                           {inv?.ram_mb ? `${Math.round(inv.ram_mb / 1024)} GB RAM` : t("no inventory", "sin inventario")}
                         </p>
                       </td>
                       <td className="px-4 py-4 font-mono text-[11px]">
                         {inv?.network?.length ? (
                           <>
                             <p className="text-slate-200" title={networkSummary(inv)}>
                               {primaryIP(inv)}
                             </p>
                             <p className="mt-0.5 text-slate-600">
                               {interfaceSummary(inv)} {t("active interfaces", "interfaces activas")}
                             </p>
                           </>
                         ) : (
                           <span className="text-slate-600">{t("no inventory", "sin inventario")}</span>
                         )}
                       </td>
                      <td className="max-w-[160px] px-4 py-4">
                        {groups.length > 0 ? (
                          <div className="flex flex-wrap gap-1">
                            {groups.slice(0, 3).map((g) => (
                              <Badge key={g.id} tone="ice">
                                {g.name}
                              </Badge>
                            ))}
                            {groups.length > 3 ? (
                              <Badge tone="neutral">+{groups.length - 3}</Badge>
                            ) : null}
                          </div>
                        ) : (
                          <span className="font-mono text-[10px] text-slate-600">no group</span>
                        )}
                      </td>
                      <td className="whitespace-nowrap px-4 py-4 font-mono text-[10px]">
                        <p className="text-slate-400">
                          <span className="text-slate-600">next</span>{" "}
                          {formatDateTime(agent.next_backup_at)}
                        </p>
                        <p className="mt-1 text-slate-400">
                          <span className="text-slate-600">last</span>{" "}
                          {formatDateTime(agent.last_backup_at)}
                          {agent.last_backup_state === "failed" ? (
                            <span className="text-danger"> · failed</span>
                          ) : null}
                        </p>
                      </td>
                      <td className="px-4 py-4">
                        {lastJob ? (
                          <button
                            onClick={() => setDetailJob(lastJob)}
                            className="flex flex-col items-start gap-1 text-left"
                            title="View job details"
                          >
                            <StatusBadge status={lastJob.state} />
                            <span className="font-mono text-[9px] text-slate-600 underline decoration-dotted underline-offset-2">
                              {shortId(lastJob.id)}
                            </span>
                          </button>
                        ) : (
                          <span className="font-mono text-[10px] text-slate-600">no jobs</span>
                        )}
                      </td>
                      <td className="px-4 py-4 text-right">
                        <div className="flex flex-col items-end gap-1.5">
                          <Button
                            size="sm"
                            variant={online ? "primary" : "secondary"}
                            loading={busyId === agent.id}
                            onClick={() => backup(agent)}
                          >
                            Backup now
                          </Button>
                          <div className="flex gap-1.5">
                            <Link href={`/agents?id=${agent.id}`}>
                              <Button size="sm" variant="secondary">
                                Details
                              </Button>
                            </Link>
                            {agent.status !== "revoked" && online ? (
                              <Button size="sm" variant="secondary" onClick={() => openMigrateP2V(agent)}>
                                {t("Migrate (P2V)", "Migrar (P2V)")}
                              </Button>
                            ) : null}
                            {agent.status !== "revoked" ? (
                              <Button size="sm" variant="danger" onClick={() => setRevokeTarget(agent)}>
                                Revoke
                              </Button>
                            ) : (
                              <Button size="sm" variant="danger" onClick={() => setDeleteTarget(agent)}>
                                Delete
                              </Button>
                            )}
                          </div>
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

      <div className="flex flex-wrap items-center justify-between gap-2 font-mono text-[9px] uppercase tracking-[0.18em] text-slate-600">
        <span>{t(`${plans.length} plan(s) available`, `${plans.length} plan(es) disponible(s)`)}</span>
        <span>{t("Agents without a plan cannot run backups", "Los equipos sin plan no pueden ejecutar copias")}</span>
      </div>

      {showEnroll ? (
        <EnrollmentModal token={token} onClose={() => setShowEnroll(false)} />
      ) : null}
      {migrateAgent ? (
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-ink-950/80 p-4">
          <Card className="w-full max-w-2xl p-6">
            <div className="flex items-center justify-between border-b border-ink-700 pb-3">
              <div>
                <p className="font-mono text-[10px] uppercase tracking-[0.2em] text-ice">
                  {t("Direct P2V migration (without backup storage)", "Migración P2V directa (sin pasar por storage)")}
                </p>
                <h2 className="mt-1 font-display text-xl text-slate-100">{migrateAgent.hostname}</h2>
              </div>
              <Button size="sm" variant="ghost" onClick={() => setMigrateAgent(null)}>
                {t("Close", "Cerrar")}
              </Button>
            </div>
            <div className="mt-4 grid gap-3 sm:grid-cols-2">
              <Field label={t("Target hypervisor", "Hipervisor destino")}>
                <Select
                  value={mKind}
                  onChange={(e) => {
                    const k = e.target.value as "proxmox" | "vmware";
                    setMKind(k);
                    if (k === "proxmox") {
                      setMTargetInst(pveInstances[0]?.instance_id ?? "");
                    } else {
                      setMTargetInst(vmwInstances[0]?.id ?? "");
                    }
                  }}
                >
                  <option value="proxmox">Proxmox VE</option>
                  <option value="vmware">VMware (ESXi / vCenter)</option>
                </Select>
              </Field>
              <Field label={t("Target instance", "Instancia destino")}>
                <Select value={mTargetInst} onChange={(e) => setMTargetInst(e.target.value)}>
                  <option value="">{t("— select —", "— elige —")}</option>
                  {mKind === "proxmox"
                    ? pveInstances.map((p) => (
                        <option key={p.instance_id} value={p.instance_id}>{p.name}</option>
                      ))
                    : vmwInstances.map((v) => (
                        <option key={v.id} value={v.id}>{v.name} ({v.type || "vmware"})</option>
                      ))}
                </Select>
              </Field>
              <Field label={t("Target VM name", "Nombre de la VM")}>
                <Input value={mTargetName} onChange={(e) => setMTargetName(e.target.value)} placeholder="server-vm" />
              </Field>
              <Field label="Firmware">
                <Select value={mFirmware} onChange={(e) => setMFirmware(e.target.value as "" | "uefi" | "bios")}>
                  <option value="">{t("Auto (from host)", "Automático (según equipo)")}</option>
                  <option value="uefi">UEFI</option>
                  <option value="bios">BIOS</option>
                </Select>
              </Field>

              {mKind === "proxmox" ? (
                <>
                  <Field label={t("Target storage", "Storage destino")}>
                    {pveStorages.length > 0 ? (
                      <Select value={mPveStorage} onChange={(e) => setMPveStorage(e.target.value)}>
                        {pveStorages.map((s) => (
                          <option key={s.storage} value={s.storage}>
                            {s.storage} ({s.type}) · {Math.round(s.avail / (1 << 30))} GiB {t("free", "libres")}
                          </option>
                        ))}
                      </Select>
                    ) : (
                      <Input value={mPveStorage} onChange={(e) => setMPveStorage(e.target.value)} placeholder="local-lvm" />
                    )}
                  </Field>
                  <Field label={t("Target VMID (optional)", "VMID destino (opcional)")}>
                    <Input value={mPveVMID} onChange={(e) => setMPveVMID(e.target.value)} placeholder={t("Auto", "Automático")} inputMode="numeric" />
                  </Field>
                  <Field label={t("Disk bus", "Bus de disco")}>
                    <Select value={mDiskBus} onChange={(e) => setMDiskBus(e.target.value as "sata" | "scsi")}>
                      <option value="sata">SATA ({t("Windows safe", "seguro Windows")})</option>
                      <option value="scsi">VirtIO SCSI ({t("Linux / VirtIO drivers", "Linux / drivers VirtIO")})</option>
                    </Select>
                  </Field>
                  <Field label={t("Network model & bridge", "Modelo de red y bridge")}>
                    <div className="flex gap-2">
                      <Select value={mNetModel} onChange={(e) => setMNetModel(e.target.value as "e1000" | "virtio")}>
                        <option value="e1000">e1000</option>
                        <option value="virtio">virtio</option>
                      </Select>
                      <Input value={mNetBridge} onChange={(e) => setMNetBridge(e.target.value)} placeholder="vmbr0" />
                    </div>
                  </Field>
                </>
              ) : (
                <>
                  <Field label={t("Target datastore", "Datastore destino")}>
                    {vmwInv?.datastores?.length ? (
                      <Select value={mVmwDS} onChange={(e) => setMVmwDS(e.target.value)}>
                        {vmwInv.datastores.map((ds) => (
                          <option key={ds.moref_id} value={ds.moref_id}>
                            {ds.name} ({ds.type ?? "VMFS"}) · {Math.round((ds.free_bytes ?? 0) / (1 << 30))} GiB {t("free", "libres")}
                          </option>
                        ))}
                      </Select>
                    ) : (
                      <Input value={mVmwDS} onChange={(e) => setMVmwDS(e.target.value)} placeholder="datastore1" />
                    )}
                  </Field>
                  <Field label={t("Disk controller", "Controladora de disco")}>
                    <Select value={mVmwCtl} onChange={(e) => setMVmwCtl(e.target.value as "lsilogicsas" | "pvscsi" | "sata")}>
                      <option value="lsilogicsas">LSI Logic SAS ({t("recommended", "recomendado")})</option>
                      <option value="sata">SATA / AHCI ({t("Windows fallback", "salvavidas Windows")})</option>
                      <option value="pvscsi">VMware Paravirtual (PVSCSI)</option>
                    </Select>
                  </Field>
                  <Field label={t("Target network", "Red destino")}>
                    {vmwInv?.networks?.length ? (
                      <Select value={mVmwNet} onChange={(e) => setMVmwNet(e.target.value)}>
                        {vmwInv.networks.filter((n) => Boolean(n.name)).map((n) => (
                          <option key={n.moref_id || n.name} value={n.name!}>{n.name}</option>
                        ))}
                      </Select>
                    ) : (
                      <Input value={mVmwNet} onChange={(e) => setMVmwNet(e.target.value)} placeholder="VM Network" />
                    )}
                  </Field>
                </>
              )}
            </div>

            {mKind === "proxmox" ? (
              <label className="mt-3 flex items-center gap-2 text-xs text-slate-300">
                <input type="checkbox" checked={mStartAfter} onChange={(e) => setMStartAfter(e.target.checked)} className="accent-signal" />
                {t("Start VM on Proxmox after migration", "Arrancar VM en Proxmox al finalizar")}
              </label>
            ) : (
              <div className="mt-3 flex flex-wrap gap-4 text-xs text-slate-300">
                <label className="flex items-center gap-2">
                  <input type="checkbox" checked={mVmwConnectNICs} onChange={(e) => setMVmwConnectNICs(e.target.checked)} className="accent-signal" />
                  {t("Connect NICs on target", "Conectar tarjetas de red en destino")}
                </label>
                <label className="flex items-center gap-2">
                  <input type="checkbox" checked={mVmwPowerOn} onChange={(e) => setMVmwPowerOn(e.target.checked)} className="accent-signal" />
                  {t("Power on VM after migration", "Arrancar VM al finalizar")}
                </label>
              </div>
            )}

            <p className="mt-3 border border-amber-500/30 bg-amber-500/10 p-2.5 text-xs text-amber-200">
              {t(
                "The physical machine stays online and unmodified (Windows uses VSS + NTFS bitmap; Linux reads the live block device). NICs are disconnected by default on the target VM to avoid IP conflicts.",
                "El equipo físico sigue encendido y sin modificar (Windows usa VSS + bitmap NTFS; Linux lee el bloque en vivo). Las NICs se crean desconectadas por defecto en la VM destino para evitar conflictos de IP.",
              )}
            </p>

            <div className="mt-4 flex justify-end gap-2">
              <Button variant="ghost" onClick={() => setMigrateAgent(null)}>{t("Cancel", "Cancelar")}</Button>
              <Button
                loading={mBusy}
                disabled={!mTargetInst || (mKind === "proxmox" ? !mPveStorage.trim() : !mVmwDS.trim())}
                onClick={submitMigrateP2V}
              >
                {t("Start P2V migration", "Iniciar migración P2V")}
              </Button>
            </div>
          </Card>
        </div>
      ) : null}
      {revokeTarget ? (
        <RevokeModal
          token={token}
          agent={revokeTarget}
          onClose={() => setRevokeTarget(null)}
          onDone={() => {
            setNotice(t(`Access revoked for ${revokeTarget.hostname}.`, `Acceso revocado para ${revokeTarget.hostname}.`));
            return load();
          }}
        />
      ) : null}
      {deleteTarget ? (
        <DeleteAgentModal
          token={token}
          agent={deleteTarget}
          onClose={() => setDeleteTarget(null)}
          onDone={() => {
            setNotice(t(`Agent ${deleteTarget.hostname} removed from the inventory.`, `Equipo ${deleteTarget.hostname} eliminado del inventario.`));
            return load();
          }}
        />
      ) : null}
      {detailJob ? (
        <JobDetailModal token={token} jobId={detailJob.id} onClose={() => setDetailJob(null)} />
      ) : null}
      {showRescueISO ? (
        <RescueMediaModal token={token} onClose={() => setShowRescueISO(false)} />
      ) : null}
    </div>
  );
}

// Página con export estático: el detalle se resuelve por query param
// (useSearchParams exige límite de Suspense en prerender).
export default function AgentsPage() {
  return (
    <Suspense
      fallback={
        <div className="flex min-h-[40vh] items-center justify-center">
          <span className="h-8 w-8 animate-spin border border-signal border-t-transparent" />
        </div>
      }
    >
      <AgentsRouter />
    </Suspense>
  );
}

function AgentsRouter() {
  const sp = useSearchParams();
  const id = sp.get("id");
  if (id) return <AgentDetailView id={id} />;
  return <AgentsList />;
}
