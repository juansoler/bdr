"use client";

import { useCallback, useEffect, useRef, useState, type ChangeEvent } from "react";
import Link from "next/link";
import { Button, ErrorBox, Field, Input, Select, cx } from "@/components/ui";
import { Modal } from "@/components/Modal";
import { ApiError, api, apiConfigBackup, type AgentList, type ConfigBackup, type RestorePointViewList, type StorageTargetList, type StorageTargetView } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useT } from "@/lib/language-context";

// Tipos alineados con contracts.SQLPlanView, contracts.RestorePointSQLView
// y los payloads de los endpoints /api/v1/admin/sql/*.
interface AgentSummary {
  id: string;
  hostname: string;
}

interface SQLPlanView {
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
  verify: boolean;
  verify_cron?: string;
  enabled: boolean;
  last_job_id?: string;
  next_run_at?: string | null;
  next_verify_at?: string | null;
}

interface SQLRPView {
  id: string;
  job_id: string;
  kind: string;
  snapshot_id: string; // URI del objeto en el destino
  created_at: string;
  size_bytes?: number;
  verify_state?: string;
  sql?: {
    instance: string;
    database: string;
    backup_type: string;
    database_lsn?: string;
    first_lsn?: string;
    last_lsn?: string;
    verified: boolean;
  };
}

// Base de datos del inventario (contracts.SQLDatabaseView).
interface SQLDBView {
  name: string;
  recovery_model: string;
  state: string;
  read_only?: boolean;
  is_system: boolean;
  protectable: boolean;
}

interface SQLDatabasesResp {
  items: SQLDBView[];
  updated_at?: string | null;
}

// Eslabón de la cadena calculada (contracts.SQLRestoreChainStep).
interface SQLChainStep {
  restore_point_id: string;
  backup_type: string;
  backup_finish: string;
  first_lsn?: string;
  last_lsn?: string;
  repo_uri: string;
  size_bytes?: number;
  target_id?: string;
}

interface SQLChainView {
  database: string;
  valid: boolean;
  error?: string;
  stop_at?: string | null;
  files?: string[];
  steps?: SQLChainStep[];
}

const JOB_TERMINAL = ["succeeded", "failed", "canceled", "expired"];

// Tamaño legible: MB por debajo de 1 GiB (los backups de lab son pequeños
// y "0 GiB" confundía, hallazgo del lab).
const fmtGiB = (b?: number) => {
  if (!b) return "—";
  if (b < 1 << 30) return `${(b / (1 << 20)).toFixed(1)} MB`;
  return `${Math.round(b / (1 << 30))} GiB`;
};

export default function SQLPage() {
  const tr = useT();
  const { token } = useAuth();
  const [agents, setAgents] = useState<AgentSummary[]>([]);
  const [targets, setTargets] = useState<StorageTargetView[]>([]);
  const [plans, setPlans] = useState<SQLPlanView[]>([]);
  const [rps, setRps] = useState<SQLRPView[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  // Formulario compartido por backup manual y creación de plan.
  const [agentId, setAgentId] = useState("");
  const [server, setServer] = useState("");
  const [instance, setInstance] = useState("");
  const [database, setDatabase] = useState("");
  const [type, setType] = useState("FULL");
  const [targetId, setTargetId] = useState("");
  const [retentionDays, setRetentionDays] = useState("0");
  const [verify, setVerify] = useState(true);
  const [schedule, setSchedule] = useState("");
  const [verifyCron, setVerifyCron] = useState("");
  const [timezone, setTimezone] = useState("UTC");

  // Inventario automático: al elegir agente+servidor, carga la caché y si
  // está vacía dispara un job SQL_INVENTORY y espera su resultado.
  const [dbList, setDbList] = useState<SQLDBView[]>([]);
  const [dbUpdatedAt, setDbUpdatedAt] = useState<string | null>(null);
  const [dbBusy, setDbBusy] = useState(false);
  const dbReqId = useRef(0);

  // Detección de instancias del agente (SQL_DISCOVER): al elegir agente,
  // rellena servidor/instancia automáticamente (solo Windows).
  const [instances, setInstances] = useState<string[]>([]);
  const discoverReqId = useRef(0);

  // Asistente de restauración (RF-42): cadena calculada desde el catálogo.
  // El destino puede ser OTRA instancia (p. ej. un motor limpio): agente,
  // servidor e instancia destino propios; la cadena se calcula siempre
  // sobre los puntos del origen.
  const [restoreFor, setRestoreFor] = useState<string | null>(null);
  const [destName, setDestName] = useState("");
  const [dstAgentId, setDstAgentId] = useState("");
  const [dstServer, setDstServer] = useState("");
  const [dstInstance, setDstInstance] = useState("");
  const [stopAt, setStopAt] = useState("");
  const [chain, setChain] = useState<SQLChainView | null>(null);
  const [chainBusy, setChainBusy] = useState(false);
  const [restoreConfirm, setRestoreConfirm] = useState(false);
  const chainReqId = useRef(0);

  // Copia de seguridad / restauración de configuración (migración): exportar
  // a fichero y restaurar desde fichero.
  const restoreFileRef = useRef<HTMLInputElement>(null);
  const [restoreOpen, setRestoreOpen] = useState(false);
  const [restoreSnapshot, setRestoreSnapshot] = useState<ConfigBackup | null>(null);

  // Edición de plan programado (PUT /api/v1/admin/sql/plans/{id}): el modal
  // rellena sus campos desde el plan seleccionado y guarda los cambios.
  const [editingPlan, setEditingPlan] = useState<SQLPlanView | null>(null);
  const [editType, setEditType] = useState("FULL");
  const [editSchedule, setEditSchedule] = useState("");
  const [editVerifyCron, setEditVerifyCron] = useState("");
  const [editRetentionDays, setEditRetentionDays] = useState("0");
  const [editVerify, setEditVerify] = useState(true);
  const [editTimezone, setEditTimezone] = useState("UTC");
  const [editTargetId, setEditTargetId] = useState("");

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [ag, tg, pl, rp] = await Promise.all([
        api<AgentList>("/api/v1/admin/agents", token),
        api<StorageTargetList>("/api/v1/admin/storage/targets", token),
        api<{ items: SQLPlanView[] }>("/api/v1/admin/sql/plans", token),
        api<RestorePointViewList>("/api/v1/admin/sql/restore-points", token),
      ]);
      setAgents(ag.items ?? []);
      setTargets(tg.items ?? []);
      setPlans(pl.items ?? []);
      setRps((rp.items ?? []).filter((r) => r.kind === "sql") as SQLRPView[]);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not load SQL information.", "No se pudo cargar la información de SQL."));
    } finally {
      setLoading(false);
    }
  }, [token, tr]);

  useEffect(() => {
    load();
  }, [load]);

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

  // Carga y auto-inventario de bases para el nodo elegido, con debounce:
  // solo se dispara 700 ms después de dejar de escribir (cada tecla
  // invalida la petición anterior y su timer). Sin debounce, escribir
  // "LOCALHOST" lanzaba un job SQL_INVENTORY por letra (hallazgo del lab).
  useEffect(() => {
    const reqId = ++dbReqId.current;
    const serverT = server.trim();
    if (!agentId || !serverT) {
      setDbList([]);
      setDbUpdatedAt(null);
      setDbBusy(false);
      return;
    }
    setDbBusy(true);
    const timer = setTimeout(async () => {
      try {
        const qs = new URLSearchParams({ agent_id: agentId, server: serverT });
        if (instance) qs.set("instance", instance);
        let r = await api<SQLDatabasesResp>(`/api/v1/admin/sql/databases?${qs}`, token);
        if (dbReqId.current !== reqId) return;
        if ((r.items ?? []).length === 0) {
          // Sin caché: disparar inventario y esperar el job.
          const res = await api<{ job_id: string }>("/api/v1/admin/sql/inventory", token, {
            method: "POST",
            body: JSON.stringify({ agent_id: agentId, server: serverT, instance }),
          });
          const jobURL = `/api/v1/admin/jobs/${res.job_id}`;
          for (let attempt = 0; attempt < 60; attempt++) {
            await new Promise((r2) => setTimeout(r2, 2500));
            if (dbReqId.current !== reqId) return;
            const job = await api<{ state: string; error_message?: string }>(jobURL, token);
            if (dbReqId.current !== reqId) return;
            if (JOB_TERMINAL.includes(job.state)) {
              if (job.state !== "succeeded") {
                setError(`${tr("Inventory failed on the node", "Error de inventario en el nodo")}: ${job.error_message ?? job.state}`);
              }
              break;
            }
          }
          if (dbReqId.current !== reqId) return;
          r = await api<SQLDatabasesResp>(`/api/v1/admin/sql/databases?${qs}`, token);
        }
        if (dbReqId.current !== reqId) return;
        setDbList(r.items ?? []);
        setDbUpdatedAt(r.updated_at ?? null);
      } catch (err) {
        if (dbReqId.current === reqId) {
          setError(err instanceof ApiError ? err.message : tr("Could not obtain the database inventory.", "No se pudo obtener el inventario de bases de datos."));
          setDbList([]);
        }
      } finally {
        if (dbReqId.current === reqId) setDbBusy(false);
      }
    }, 700);
    return () => {
      clearTimeout(timer);
      dbReqId.current++;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agentId, server, instance, token]);

  // Calcula la cadena de restauración para la base abierta en el asistente
  // (RF-42). stopAt vacío = último disponible.
  const loadChain = useCallback(
    async (database: string, cutoff: string, reqId: number) => {
      setChainBusy(true);
      setChain(null);
      try {
        const body: Record<string, unknown> = { database };
        if (agentId) body.agent_id = agentId;
        if (cutoff) body.stop_at = new Date(cutoff).toISOString();
        const v = await api<SQLChainView>("/api/v1/admin/sql/restore-chain", token, {
          method: "POST",
          body: JSON.stringify(body),
        });
        if (chainReqId.current === reqId) setChain(v);
      } catch (err) {
        if (chainReqId.current === reqId) {
          setError(err instanceof ApiError ? err.message : tr("Could not compute the restore chain.", "No se pudo calcular la cadena de restauración."));
        }
      } finally {
        if (chainReqId.current === reqId) setChainBusy(false);
      }
    },
    [agentId, token, tr]
  );

  const openRestore = (database: string) => {
    const reqId = ++chainReqId.current;
    setRestoreFor(database);
    setDestName(database);
    // Destino por defecto: la propia instancia de origen. Cambiando el
    // agente se restaura en otra máquina (p. ej. motor limpio).
    setDstAgentId(agentId);
    setDstServer(server);
    setDstInstance(instance);
    setStopAt("");
    setRestoreConfirm(false);
    setError(null);
    loadChain(database, "", reqId);
  };

  const changeStopAt = (value: string) => {
    const reqId = ++chainReqId.current;
    setStopAt(value);
    if (restoreFor) loadChain(restoreFor, value, reqId);
  };

  const launchRestore = () =>
    act("restore", async () => {
      if (!chain?.valid || !chain.files?.length) {
        setError(tr("The chain is invalid or empty.", "La cadena no es válida o está vacía."));
        return;
      }
      if (!dstAgentId || !dstServer) {
        setError(tr("Choose the destination agent and server.", "Elige el equipo y el servidor de destino."));
        return;
      }
      if (!restoreConfirm) {
        setError(tr("Confirm the restore: it is destructive on the destination database.", "Confirma la restauración: es destructiva en la base de datos de destino."));
        return;
      }
      // El destino de almacenamiento de la cadena: el agente lo necesita
      // para descargar los ficheros del repo.
      const targetID = (chain.steps ?? []).map((st) => st.target_id).find(Boolean) ?? "";
      const res = await api<{ job_id: string }>("/api/v1/admin/sql/restore", token, {
        method: "POST",
        body: JSON.stringify({
          agent_id: dstAgentId,
          server: dstServer,
          instance: dstInstance,
          database: destName,
          files: chain.files,
          confirm: true, // el checkbox del asistente YA ha recogido la confirmación
          storage_target_id: targetID,
          ...(stopAt ? { stop_at: new Date(stopAt).toISOString() } : {}),
        }),
      });
      setNotice(`${tr("Restore started: job", "Restauración iniciada: trabajo")} ${res.job_id}.`);
      setRestoreFor(null);
    });

  // Detección de instancias al elegir agente: job SQL_DISCOVER con polling
  // corto; rellena servidor/instancia solo si el operador no ha escrito nada.
  useEffect(() => {
    if (!agentId) {
      setInstances([]);
      return;
    }
    const reqId = ++discoverReqId.current;
    (async () => {
      try {
        const res = await api<{ job_id: string }>("/api/v1/admin/sql/discover", token, {
          method: "POST",
          body: JSON.stringify({ agent_id: agentId }),
        });
        const jobURL = `/api/v1/admin/jobs/${res.job_id}`;
        for (let attempt = 0; attempt < 30; attempt++) {
          await new Promise((r) => setTimeout(r, 2000));
          if (discoverReqId.current !== reqId) return;
          const job = await api<{ state: string; result?: string }>(jobURL, token);
          if (discoverReqId.current !== reqId) return;
          if (JOB_TERMINAL.includes(job.state)) {
            if (job.state === "succeeded" && job.result) {
              const parsed = JSON.parse(job.result) as { items?: { name: string; default: boolean }[] };
              const names = (parsed.items ?? []).map((i) => i.name);
              if (discoverReqId.current === reqId) {
                setInstances(names);
                if (names.length && !server) {
                  const def = (parsed.items ?? []).find((i) => i.default) ?? (parsed.items ?? [])[0];
                  if (def) {
                    if (def.name.toUpperCase() === "MSSQLSERVER") {
                      setServer("localhost");
                      if (!instance) setInstance("");
                    } else {
                      setServer("localhost");
                      if (!instance) setInstance(def.name);
                    }
                  }
                }
              }
            }
            break;
          }
        }
      } catch {
        /* discovery es best-effort: sin bloquear la operativa manual */
      }
    })();
    return () => { discoverReqId.current++; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agentId, token]);

  const requireSel = () => {    if (!agentId || !server || !database || !targetId) {
      setError(tr("Choose agent, target and type the server and database.", "Elige equipo y destino, y escribe el servidor y la base de datos."));
      return false;
    }
    return true;
  };

  const basePayload = () => ({
    agent_id: agentId,
    server,
    instance,
    storage_target_id: targetId,
  });

  const runBackup = () =>
    act("backup", async () => {
      if (!requireSel()) return;
      const res = await api<{ job_id: string }>("/api/v1/admin/sql/backup", token, {
        method: "POST",
        body: JSON.stringify({
          ...basePayload(),
          database,
          type,
          retention_days: Number(retentionDays) || 0,
          verify,
        }),
      });
      setNotice(`${tr("Backup started: job", "Copia de seguridad iniciada: trabajo")} ${res.job_id}. ${tr("Follow it in Jobs.", "Síguela en Trabajos.")}`);
    });

  const runInventory = () =>
    act("inventory", async () => {
      if (!agentId || !server) {
        setError(tr("Choose an agent and type the server.", "Elige un equipo y escribe el servidor."));
        return;
      }
      const res = await api<{ job_id: string }>("/api/v1/admin/sql/inventory", token, {
        method: "POST",
        body: JSON.stringify({ agent_id: agentId, server, instance }),
      });
      setNotice(`${tr("Inventory started: job", "Inventario iniciado: trabajo")} ${res.job_id}. ${tr("The result is in the job details.", "El resultado está en los detalles del trabajo.")}`);
    });

  const runVerify = (repoURI: string) =>
    act(`verify-${repoURI}`, async () => {
      if (!agentId || !server) {
        setError(tr("Choose agent and server above to verify.", "Elige equipo y servidor arriba para verificar."));
        return;
      }
      const res = await api<{ job_id: string }>("/api/v1/admin/sql/verify", token, {
        method: "POST",
        body: JSON.stringify({ ...basePayload(), repo_uri: repoURI }),
      });
      setNotice(`${tr("Verification started: job", "Verificación iniciada: trabajo")} ${res.job_id}.`);
    });

  const runCheckDB = () =>
    act("checkdb", async () => {
      if (!agentId || !server || !database) {
        setError(tr("Choose an agent and type the server and database.", "Elige un equipo y escribe el servidor y la base de datos."));
        return;
      }
      const res = await api<{ job_id: string }>("/api/v1/admin/sql/checkdb", token, {
        method: "POST",
        body: JSON.stringify({ agent_id: agentId, server, instance, database }),
      });
      setNotice(`${tr("DBCC CHECKDB started: job", "DBCC CHECKDB iniciado: trabajo")} ${res.job_id}. ${tr("If there is corruption, the job fails and raises an alert.", "Si hay corrupción, el trabajo falla y genera una alerta.")}`);
    });

  const createPlan = () =>
    act("plan", async () => {
      if (!requireSel()) return;
      if (!schedule) {
        setError(tr("The plan requires a schedule (cron).", "El plan requiere una programación (cron)."));
        return;
      }
      await api("/api/v1/admin/sql/plans", token, {
        method: "POST",
        body: JSON.stringify({
          ...basePayload(),
          database,
          type,
          schedule,
          timezone,
          verify_cron: verifyCron,
          retention_days: Number(retentionDays) || 0,
          verify,
        }),
      });
      setNotice(tr("Plan created.", "Plan creado."));
      load();
    });

  const togglePlan = (p: SQLPlanView) =>
    act(`toggle-${p.id}`, async () => {
      await api(`/api/v1/admin/sql/plans/${p.id}`, token, {
        method: "PUT",
        body: JSON.stringify({ enabled: !p.enabled }),
      });
      load();
    });

  const deletePlan = (p: SQLPlanView) =>
    act(`del-${p.id}`, async () => {
      await api(`/api/v1/admin/sql/plans/${p.id}`, token, { method: "DELETE" });
      load();
    });

  const openEditPlan = (p: SQLPlanView) => {
    setEditingPlan(p);
    setEditType(p.type || "FULL");
    setEditSchedule(p.schedule);
    setEditVerifyCron(p.verify_cron ?? "");
    setEditRetentionDays(String(p.retention_days ?? 0));
    setEditVerify(p.verify);
    setEditTimezone(p.timezone ?? "UTC");
    setEditTargetId(p.storage_target_id);
    setError(null);
  };

  const updatePlan = () =>
    act(`edit-${editingPlan?.id}`, async () => {
      if (!editingPlan) return;
      if (!editSchedule) {
        setError(tr("The plan requires a schedule (cron).", "El plan requiere una programación (cron)."));
        return;
      }
      await api(`/api/v1/admin/sql/plans/${editingPlan.id}`, token, {
        method: "PUT",
        body: JSON.stringify({
          agent_id: editingPlan.agent_id,
          server: editingPlan.server,
          instance: editingPlan.instance,
          database: editingPlan.database,
          type: editType,
          schedule: editSchedule,
          timezone: editTimezone,
          storage_target_id: editTargetId || editingPlan.storage_target_id,
          retention_days: Number(editRetentionDays) || 0,
          verify: editVerify,
          verify_cron: editVerifyCron,
        }),
      });
      setNotice(tr("Plan updated.", "Plan actualizado."));
      setEditingPlan(null);
      load();
    });

  const exportConfig = async () =>
    act("cfg-backup", async () => {
      const snap = await apiConfigBackup(token);
      const blob = new Blob([JSON.stringify(snap, null, 2)], { type: "application/json" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = `bdr-config-${new Date().toISOString().slice(0, 10)}.json`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      setNotice(tr("Configuration backup exported.", "Copia de seguridad de la configuración exportada."));
    });

  const onRestoreFile = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = "";
    if (!file) return;
    try {
      const text = await file.text();
      const snap = JSON.parse(text) as ConfigBackup;
      if (snap?.schema_version !== 1) {
        setError(tr("The backup has an unsupported format.", "La copia tiene un formato no soportado."));
        return;
      }
      setRestoreSnapshot(snap);
      setRestoreOpen(true);
    } catch {
      setError(tr("Could not read the file: it is not valid JSON.", "No se pudo leer el fichero: no es JSON válido."));
    }
  };

  const confirmRestore = () =>
    act("cfg-restore", async () => {
      if (!restoreSnapshot) return;
      const res = await api<{ restored: boolean }>("/api/v1/admin/config/restore", token, {
        method: "POST",
        body: JSON.stringify(restoreSnapshot),
      });
      if (!res.restored) {
        setError(tr("The restore was not applied.", "La restauración no se aplicó."));
        return;
      }
      setNotice(tr("Configuration backup restored.", "Copia de seguridad de la configuración restaurada."));
      setRestoreOpen(false);
      setRestoreSnapshot(null);
      load();
    });

  return (
    <div>
      <h1 className="font-display text-3xl uppercase tracking-wide text-slate-100">SQL Server</h1>
      <p className="mt-1 font-mono text-[10px] uppercase tracking-[0.28em] text-slate-500">
        {tr("Native backups · scheduled plans · PITR by LSN", "Copias nativas · planes programados · PITR por LSN")}
      </p>

      {notice ? (
        <div className="mt-4 border border-emerald-600/50 bg-emerald-950/40 px-3 py-2 font-mono text-xs text-emerald-300">
          {notice}
        </div>
      ) : null}
      {error ? (
        <div className="mt-4">
          <ErrorBox message={error} />
        </div>
      ) : null}

      {/* --- Backup manual / inventory --- */}
      <div className="panel mt-6 p-5">
        <h2 className="font-display text-lg uppercase tracking-wide text-slate-100">{tr("Operations", "Operaciones")}</h2>
        <div className="mt-4 grid gap-4 md:grid-cols-3">
          <Field label={tr("Agent (SQL host)", "Agente (host SQL)")}>
            <select
              value={agentId}
              onChange={(e) => setAgentId(e.target.value)}
              className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
            >
              <option value="">{tr("— choose agent —", "— elige agente —")}</option>
              {agents.map((a) => (
                <option key={a.id} value={a.id}>{a.hostname}</option>
              ))}
            </select>
          </Field>
          <Field label={tr("Server", "Servidor")} hint={instances.length
            ? tr(`detected instances: ${instances.join(", ")} · you can edit it manually`, `instancias detectadas: ${instances.join(", ")} · puedes editarlo manualmente`)
            : tr("host or host\\instance (choose agent to auto-detect)", "host o host\\instancia (elige un agente para autodetectar)")}>
            <Input value={server} onChange={(e) => setServer(e.target.value)} placeholder="SQLVM01\MSSQLSERVER" />
          </Field>
          <Field label={tr("Instance (optional)", "Instancia (opcional)")}>
            <Input value={instance} onChange={(e) => setInstance(e.target.value)} placeholder="SQLEXPRESS" />
          </Field>
          <Field
            label={tr("Database", "Base de datos")}
            hint={
              dbBusy
                ? tr("getting inventory from the node…", "obteniendo el inventario del nodo…")
                : dbList.length
                  ? tr(`${dbList.length} databases · inventory ${dbUpdatedAt?.slice(0, 16).replace("T", " ")}`, `${dbList.length} bases de datos · inventario ${dbUpdatedAt?.slice(0, 16).replace("T", " ")}`)
                  : tr("choose agent and server to list databases", "elige agente y servidor para listar las bases de datos")
            }
          >
            {dbList.length > 0 ? (
              <select
                value={database}
                onChange={(e) => setDatabase(e.target.value)}
                className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
              >
                <option value="">{tr("— choose database —", "— elige base de datos —")}</option>
                {dbList.map((d) => (
                  <option key={d.name} value={d.name}>
                    {d.name} · {d.recovery_model} · {d.state}
                    {d.is_system ? tr(" · system", " · sistema") : ""}
                  </option>
                ))}
              </select>
            ) : (
              <Input value={database} onChange={(e) => setDatabase(e.target.value)} placeholder="app" />
            )}
          </Field>
          <Field label={tr("Type", "Tipo")}>
            <select
              value={type}
              onChange={(e) => setType(e.target.value)}
              className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
            >
              <option value="FULL">FULL</option>
              <option value="DIFF">DIFFERENTIAL</option>
              <option value="LOG">LOG</option>
              <option value="COPY_ONLY">COPY_ONLY</option>
            </select>
          </Field>
          <Field label={tr("Target", "Destino")} hint={tr("S3 or filesystem/SMB", "S3 o filesystem/SMB")}>
            <select
              value={targetId}
              onChange={(e) => setTargetId(e.target.value)}
              className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
            >
              <option value="">{tr("— choose target —", "— elige destino —")}</option>
              {targets.map((t) => (
                <option key={t.id} value={t.id}>
                  {t.name} · {t.kind === "filesystem" ? t.path : `${t.endpoint}/${t.bucket}`}{t.prefix ? "/" + t.prefix : ""}
                </option>
              ))}
            </select>
          </Field>
          <Field label={tr("Retention (days)", "Retención (días)")} hint={tr("Object Lock GOVERNANCE on S3; 0 = the target's", "Object Lock GOVERNANCE en S3; 0 = el del destino")}>
            <Input value={retentionDays} onChange={(e) => setRetentionDays(e.target.value)} inputMode="numeric" />
          </Field>
          <Field label={tr("Schedule (cron)", "Programación (cron)")} hint={tr("only for the scheduled plan", "solo para el plan programado")}>
            <Input value={schedule} onChange={(e) => setSchedule(e.target.value)} placeholder="0 3 * * *" />
          </Field>
          <Field label={tr("Verify cron (optional)", "Cron de verificación (opcional)")} hint={tr("RF-44: periodic VERIFYONLY of the last backup", "RF-44: VERIFYONLY periódico de la última copia")}>
            <Input value={verifyCron} onChange={(e) => setVerifyCron(e.target.value)} placeholder="0 5 * * 6" />
          </Field>
          <Field label={tr("Timezone", "Zona horaria")}>
            <Input value={timezone} onChange={(e) => setTimezone(e.target.value)} placeholder="Europe/Madrid" />
          </Field>
        </div>
        <label className="mt-3 flex items-center gap-2 font-mono text-xs text-slate-400">
          <input type="checkbox" checked={verify} onChange={(e) => setVerify(e.target.checked)} />
          {tr("Verify the media after the backup (RESTORE VERIFYONLY)", "Verificar el medio tras la copia (RESTORE VERIFYONLY)")}
        </label>
        <div className="mt-4 flex flex-wrap gap-2">
          <Button loading={busy === "backup"} onClick={runBackup}>{tr("Backup now", "Hacer copia ahora")}</Button>
          <Button variant="secondary" loading={busy === "plan"} onClick={createPlan}>{tr("Create scheduled plan", "Crear plan programado")}</Button>
          <Button variant="secondary" loading={busy === "checkdb"} onClick={runCheckDB}>{tr("CheckDB", "CheckDB")}</Button>
          <Button variant="ghost" loading={busy === "inventory"} onClick={runInventory}>{tr("Inventory", "Inventario")}</Button>
        </div>
      </div>

      {/* --- Planes programados --- */}
      <div className="panel mt-6 p-5">
        <h2 className="font-display text-lg uppercase tracking-wide text-slate-100">{tr("Scheduled plans", "Planes programados")}</h2>
        {loading ? (
          <p className="mt-3 text-sm text-slate-500">{tr("Loading…", "Cargando…")}</p>
        ) : plans.length === 0 ? (
          <p className="mt-3 text-sm text-slate-500">{tr("No plans. Create one above with a cron schedule.", "No hay planes. Crea uno arriba con una programación cron.")}</p>
        ) : (
          <table className="mt-4 w-full border-collapse text-left">
            <thead>
              <tr className="border-b border-ink-700 font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                <th className="py-2 pr-4">{tr("Database", "Base de datos")}</th>
                <th className="py-2 pr-4">{tr("Type", "Tipo")}</th>
                <th className="py-2 pr-4">{tr("Schedule", "Programación")}</th>
                <th className="py-2 pr-4">{tr("Next", "Próxima")}</th>
                <th className="py-2 pr-4">{tr("Status", "Estado")}</th>
                <th className="py-2 pr-4">{tr("Actions", "Acciones")}</th>
              </tr>
            </thead>
            <tbody>
              {plans.map((p) => (
                <tr key={p.id} className="border-b border-ink-800/80 text-sm text-slate-300">
                  <td className="py-2 pr-4">
                    <span className="font-mono text-signal">{p.database}</span>
                    <span className="ml-2 font-mono text-[10px] text-slate-500">{p.server}{p.instance ? `\\${p.instance}` : ""}</span>
                  </td>
                  <td className="py-2 pr-4 font-mono text-xs">{p.type}</td>
                  <td className="py-2 pr-4 font-mono text-xs">
                    {p.schedule}
                    {p.timezone ? <span className="ml-1 text-slate-500">{p.timezone}</span> : null}
                  </td>
                  <td className="py-2 pr-4 font-mono text-xs">
                    {p.next_run_at ? p.next_run_at.slice(0, 16).replace("T", " ") : "—"}
                  </td>
                  <td className="py-2 pr-4">
                    <span className={cx("font-mono text-xs", p.enabled ? "text-emerald-400" : "text-slate-500")}>
                      {p.enabled ? tr("active", "activo") : tr("paused", "pausado")}
                    </span>
                  </td>
                  <td className="py-2 pr-4">
                    <div className="flex gap-1.5">
                      <Button size="sm" variant="secondary" loading={busy === `edit-${p.id}`} onClick={() => openEditPlan(p)}>
                        {tr("Edit", "Editar")}
                      </Button>
                      <Button size="sm" variant="ghost" loading={busy === `toggle-${p.id}`} onClick={() => togglePlan(p)}>
                        {p.enabled ? tr("Pause", "Pausar") : tr("Enable", "Activar")}
                      </Button>
                      <Button size="sm" variant="ghost" loading={busy === `del-${p.id}`} onClick={() => deletePlan(p)}>
                        {tr("Delete", "Eliminar")}
                      </Button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {/* --- Copia de seguridad de configuración (migración) --- */}
      <div className="panel mt-6 p-5">
        <h2 className="font-display text-lg uppercase tracking-wide text-slate-100">{tr("Configuration backup", "Copia de seguridad de la configuración")}</h2>
        <p className="mt-2 max-w-3xl text-sm text-slate-400">
          {tr(
            "Export the control plane configuration (enrolled agents, plans, groups, storage targets, settings and SQL plan state) to a JSON file to migrate to another server without reconfiguring anything. Runtime secrets (webhook, SMTP, encrypted passwords) are not included in the backup: they are reconfigured at the destination.",
            "Exporta la configuración del plano de control (agentes enrolados, planes, grupos, destinos de almacenamiento, ajustes y estado de planes SQL) a un fichero JSON para migrar a otro servidor sin reconfigurar nada. Los secretos en tiempo de ejecución (webhook, SMTP, contraseñas cifradas) no se incluyen en la copia: se reconfiguran en el destino.",
          )}
        </p>
        <div className="mt-4 flex flex-wrap gap-2">
          <Button loading={busy === "cfg-backup"} onClick={exportConfig}>{tr("Export configuration", "Exportar configuración")}</Button>
          <Button variant="secondary" onClick={() => restoreFileRef.current?.click()}>{tr("Restore from file", "Restaurar desde fichero")}</Button>
          <input
            ref={restoreFileRef}
            type="file"
            accept="application/json,.json"
            className="hidden"
            onChange={onRestoreFile}
          />
        </div>
      </div>

      {/* --- Puntos de restauración --- */}
      <div className="panel mt-6 p-5">
        <h2 className="font-display text-lg uppercase tracking-wide text-slate-100">{tr("Restore points", "Puntos de restauración")}</h2>
        {loading ? (
          <p className="mt-3 text-sm text-slate-500">{tr("Loading…", "Cargando…")}</p>
        ) : rps.length === 0 ? (
          <p className="mt-3 text-sm text-slate-500">
            {tr("No SQL backups yet. Start one above or wait for the scheduled plan.", "Aún no hay copias de SQL. Inicia una arriba o espera al plan programado.")}
          </p>
        ) : (
          <table className="mt-4 w-full border-collapse text-left">
            <thead>
              <tr className="border-b border-ink-700 font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                <th className="py-2 pr-4">{tr("Date", "Fecha")}</th>
                <th className="py-2 pr-4">{tr("Database", "Base de datos")}</th>
                <th className="py-2 pr-4">{tr("Type", "Tipo")}</th>
                <th className="py-2 pr-4">{tr("Size", "Tamaño")}</th>
                <th className="py-2 pr-4">{tr("Last LSN", "Último LSN")}</th>
                <th className="py-2 pr-4">{tr("Verify", "Verificar")}</th>
                <th className="py-2 pr-4">{tr("Actions", "Acciones")}</th>
              </tr>
            </thead>
            <tbody>
              {rps.map((rp) => (
                <tr key={rp.id} className="border-b border-ink-800/80 text-sm text-slate-300">
                  <td className="py-2 pr-4 font-mono text-xs">{rp.created_at?.slice(0, 16).replace("T", " ")}</td>
                  <td className="py-2 pr-4 font-mono text-signal">{rp.sql?.database ?? "—"}</td>
                  <td className="py-2 pr-4 font-mono text-xs">{rp.sql?.backup_type ?? "—"}</td>
                  <td className="py-2 pr-4 font-mono text-xs">{fmtGiB(rp.size_bytes)}</td>
                  <td className="py-2 pr-4 font-mono text-xs" title={rp.snapshot_id}>
                    {rp.sql?.last_lsn ?? "—"}
                  </td>
                  <td className="py-2 pr-4">
                    <span className={cx("font-mono text-xs",
                      rp.sql?.verified ? "text-emerald-400" : "text-slate-500")}>
                      {rp.sql?.verified ? tr("VERIFYONLY OK", "VERIFYONLY OK") : tr("not verified", "sin verificar")}
                    </span>
                  </td>
                  <td className="py-2 pr-4">
                    <div className="flex gap-1.5">
                      <Button size="sm" variant="secondary"
                        loading={busy === `verify-${rp.snapshot_id}`}
                        onClick={() => runVerify(rp.snapshot_id)}>
                        {tr("Verify", "Verificar")}
                      </Button>
                      <Button size="sm" variant="ghost"
                        onClick={() => rp.sql && openRestore(rp.sql.database)}>
                        {tr("Restore", "Restaurar")}
                      </Button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        <p className="mt-3 font-mono text-[10px] text-slate-600">
          {tr(
            "A database restore is started from the assistant (Restore button): the control computes the FULL→DIFF→LOG chain with LSN continuity and the operator confirms it before running.",
            "La restauración de una base de datos se inicia desde el asistente (botón Restaurar): el plano de control calcula la cadena FULL→DIFF→LOG con continuidad de LSN y el operador la confirma antes de ejecutarla.",
          )}
        </p>
      </div>

      {editingPlan ? (
        <Modal kicker="SQL Server" title={tr(`Edit plan · ${editingPlan.database}`, `Editar plan · ${editingPlan.database}`)} onClose={() => setEditingPlan(null)} wide>
          <div className="space-y-5">
            <div className="flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-[11px] text-slate-400">
              <span>
                {tr("agent:", "agente:")}{" "}
                <span className="text-signal">{editingPlan.agent_id}</span>
              </span>
              <span>
                {tr("server:", "servidor:")}{" "}
                <span className="text-signal">
                  {editingPlan.server}
                  {editingPlan.instance ? `\\${editingPlan.instance}` : ""}
                </span>
              </span>
              <span>
                {tr("database:", "base de datos:")}{" "}
                <span className="text-signal">{editingPlan.database}</span>
              </span>
            </div>

            <div className="grid gap-4 md:grid-cols-2">
              <Field label={tr("Type", "Tipo")}>
                <select
                  value={editType}
                  onChange={(e) => setEditType(e.target.value)}
                  className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                >
                  <option value="FULL">FULL</option>
                  <option value="DIFF">DIFFERENTIAL</option>
                  <option value="LOG">LOG</option>
                  <option value="COPY_ONLY">COPY_ONLY</option>
                </select>
              </Field>
              <Field label={tr("Schedule (cron)", "Programación (cron)")} hint={tr("minute hour day-of-month month-day · e.g. 0 3 * * *", "minuto hora día-del-mes mes · p. ej. 0 3 * * *")}>
                <Input value={editSchedule} onChange={(e) => setEditSchedule(e.target.value)} placeholder="0 3 * * *" />
              </Field>
              <Field label={tr("Verify cron (optional)", "Cron de verificación (opcional)")} hint={tr("RF-44: periodic VERIFYONLY of the last backup", "RF-44: VERIFYONLY periódico de la última copia")}>
                <Input value={editVerifyCron} onChange={(e) => setEditVerifyCron(e.target.value)} placeholder="0 5 * * 6" />
              </Field>
              <Field label={tr("Timezone", "Zona horaria")}>
                <Input value={editTimezone} onChange={(e) => setEditTimezone(e.target.value)} placeholder="Europe/Madrid" />
              </Field>
              <Field label={tr("Target", "Destino")} hint={tr("S3 or filesystem/SMB", "S3 o filesystem/SMB")}>
                <select
                  value={editTargetId}
                  onChange={(e) => setEditTargetId(e.target.value)}
                  className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                >
                  <option value="">{tr("— choose target —", "— elige destino —")}</option>
                  {targets.map((t) => (
                    <option key={t.id} value={t.id}>
                      {t.name} · {t.kind === "filesystem" ? t.path : `${t.endpoint}/${t.bucket}`}{t.prefix ? "/" + t.prefix : ""}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label={tr("Retention (days)", "Retención (días)")} hint={tr("Object Lock GOVERNANCE on S3; 0 = the target's", "Object Lock GOVERNANCE en S3; 0 = el del destino")}>
                <Input value={editRetentionDays} onChange={(e) => setEditRetentionDays(e.target.value)} inputMode="numeric" />
              </Field>
            </div>

            <label className="flex items-center gap-2 font-mono text-xs text-slate-400">
              <input type="checkbox" checked={editVerify} onChange={(e) => setEditVerify(e.target.checked)} />
              {tr("Verify the media after the backup (RESTORE VERIFYONLY)", "Verificar el medio tras la copia (RESTORE VERIFYONLY)")}
            </label>

            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => setEditingPlan(null)}>{tr("Cancel", "Cancelar")}</Button>
              <Button loading={busy === `edit-${editingPlan?.id}`} onClick={updatePlan}>{tr("Save changes", "Guardar cambios")}</Button>
            </div>
          </div>
        </Modal>
      ) : null}

      {restoreFor ? (
        <Modal kicker="SQL Server" title={tr(`Restore ${restoreFor}`, `Restaurar ${restoreFor}`)} onClose={() => setRestoreFor(null)} wide>
          <div className="space-y-5">
            <div className="border border-alert/50 bg-alert/10 px-3 py-2 font-mono text-xs text-alert">
              {tr("DESTRUCTIVE: the destination database contents are replaced. The agent runs it with the SQL host service account.", "DESTRUCTIVO: el contenido de la base de datos de destino se sustituye. El agente lo ejecuta con la cuenta de servicio del host SQL.")}
            </div>

            <div className="grid gap-4 md:grid-cols-2">
              <Field label={tr("Destination database", "Base de datos de destino")} hint={destName && destName.toLowerCase() !== restoreFor.toLowerCase()
                ? tr("another name on the same instance may require MOVE (free physical paths)", "otro nombre en la misma instancia puede requerir MOVE (rutas físicas libres)")
                : tr("by default, the same database (in-place restore)", "por defecto, la misma base de datos (restauración in situ)")}>
                <Input value={destName} onChange={(e) => setDestName(e.target.value)} />
              </Field>
              <Field label={tr("Point in time (optional)", "Punto en el tiempo (opcional)")} hint={tr("empty = the most recent in the catalog", "vacío = el más reciente del catálogo")}>
                <Input type="datetime-local" value={stopAt} onChange={(e) => changeStopAt(e.target.value)} />
              </Field>
              <Field label={tr("Destination agent", "Agente de destino")} hint={tr("change it to restore on another machine (clean engine: the name may match)", "cámbialo para restaurar en otra máquina (motor limpio: el nombre puede coincidir)")}>
                <select
                  value={dstAgentId}
                  onChange={(e) => setDstAgentId(e.target.value)}
                  className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none"
                >
                  <option value="">{tr("— choose agent —", "— elige agente —")}</option>
                  {agents.map((a) => (
                    <option key={a.id} value={a.id}>{a.hostname}</option>
                  ))}
                </select>
              </Field>
              <Field label={tr("Destination server", "Servidor de destino")} hint={tr("host or host\\instance of the engine to restore into", "host o host\\instancia del motor donde restaurar")}>
                <Input value={dstServer} onChange={(e) => setDstServer(e.target.value)} />
              </Field>
              <Field label={tr("Destination instance (optional)", "Instancia de destino (opcional)")}>
                <Input value={dstInstance} onChange={(e) => setDstInstance(e.target.value)} />
              </Field>
            </div>
            {dstAgentId && dstAgentId !== agentId ? (
              <p className="font-mono text-[10px] text-ice">
                {tr("Cross restore: the chain comes from the source catalog and is applied on", "Restauración cruzada: la cadena viene del catálogo de origen y se aplica en")} {dstServer || tr("the destination", "el destino")}.
                {tr("On a clean engine MOVE is not needed; if the destination already has the database, it is replaced (WITH REPLACE).", "En un motor limpio no hace falta MOVE; si el destino ya tiene la base de datos, se sustituye (WITH REPLACE).")}
              </p>
            ) : null}

            <div>
              <p className="font-mono text-[10px] uppercase tracking-[0.28em] text-slate-500">
                {tr("Computed chain (FULL → DIFF → LOG)", "Cadena calculada (FULL → DIFF → LOG)")}
              </p>
              {chainBusy ? (
                <p className="mt-2 text-sm text-slate-500">{tr("Computing chain…", "Calculando la cadena…")}</p>
              ) : chain && !chain.valid ? (
                <div className="mt-2"><ErrorBox message={chain.error ?? tr("The chain is invalid.", "La cadena no es válida.")} /></div>
              ) : chain?.steps?.length ? (
                <table className="mt-2 w-full border-collapse text-left">
                  <thead>
                    <tr className="border-b border-ink-700 font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                      <th className="py-1.5 pr-3">{tr("Type", "Tipo")}</th>
                      <th className="py-1.5 pr-3">{tr("End", "Fin")}</th>
                      <th className="py-1.5 pr-3">{tr("Last LSN", "Último LSN")}</th>
                      <th className="py-1.5 pr-3">{tr("Size", "Tamaño")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {chain.steps.map((st, i) => (
                      <tr key={st.restore_point_id} className="border-b border-ink-800/80 text-sm text-slate-300">
                        <td className="py-1.5 pr-3">
                          <span className="font-mono text-signal">{i + 1}. {st.backup_type}</span>
                        </td>
                        <td className="py-1.5 pr-3 font-mono text-xs">
                          {st.backup_finish?.slice(0, 16).replace("T", " ")}
                        </td>
                        <td className="py-1.5 pr-3 font-mono text-xs">{st.last_lsn || "—"}</td>
                        <td className="py-1.5 pr-3 font-mono text-xs">{fmtGiB(st.size_bytes)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              ) : null}
            </div>

            <label className="flex items-center gap-2 font-mono text-xs text-slate-300">
              <input type="checkbox" checked={restoreConfirm} onChange={(e) => setRestoreConfirm(e.target.checked)} />
              {tr("I confirm the restore of", "Confirmo la restauración de")} {restoreFor} → {destName || "—"}
            </label>

            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => setRestoreFor(null)}>{tr("Cancel", "Cancelar")}</Button>
              <Button variant="danger" loading={busy === "restore"} onClick={launchRestore}>{tr("Restore", "Restaurar")}</Button>
            </div>
          </div>
        </Modal>
      ) : null}

      {restoreOpen && restoreSnapshot ? (
        <Modal kicker={tr("Migration", "Migración")} title={tr("Restore configuration backup", "Restaurar copia de seguridad de configuración")} onClose={() => { setRestoreOpen(false); setRestoreSnapshot(null); }}>
          <div className="space-y-5">
            <div className="border border-alert/50 bg-alert/10 px-3 py-2 font-mono text-xs text-alert">
              {tr("DESTRUCTIVE: this operation replaces the current configuration (settings, agents, plans, groups, storage targets and SQL plan state) with the one from the backup.", "DESTRUCTIVO: esta operación sustituye la configuración actual (ajustes, agentes, planes, grupos, destinos de almacenamiento y estado de planes SQL) por la del backup.")}
            </div>
            <p className="text-sm text-slate-400">
              {tr("In a typical migration it is restored on the newly installed destination server; the data backups (Kopia) are managed separately from the storage targets.", "En una migración típica se restaura en el servidor de destino recién instalado; las copias de datos (Kopia) se gestionan aparte de los destinos de almacenamiento.")}
            </p>
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => { setRestoreOpen(false); setRestoreSnapshot(null); }}>{tr("Cancel", "Cancelar")}</Button>
              <Button variant="danger" loading={busy === "cfg-restore"} onClick={confirmRestore}>{tr("Restore", "Restaurar")}</Button>
            </div>
          </div>
        </Modal>
      ) : null}
    </div>
  );
}
