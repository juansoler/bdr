"use client";

import { useCallback, useEffect, useState } from "react";
import { Button, ErrorBox, Field, Input, cx } from "@/components/ui";
import { Modal } from "@/components/Modal";
import { ApiError, api, type AgentList, type RestorePointViewList, type StorageTargetList, type StorageTargetView } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useT } from "@/lib/language-context";

interface AgentSummary {
  id: string;
  hostname: string;
}

// Base del inventario (contracts.PGDatabaseView).
interface PGDBView {
  name: string;
  owner?: string;
  is_system: boolean;
  connect: boolean;
  dumpable: boolean;
}

interface PGPoint {
  id: string;
  kind: string;
  snapshot_id: string;
  created_at: string;
  size_bytes?: number;
  verify_state?: string;
  pg?: {
    host: string;
    port?: string;
    database: string;
    repo_uri?: string;
    verified: boolean;
    size_bytes?: number;
  };
}

const fmtSize = (b?: number) => {
  if (!b) return "—";
  if (b < 1 << 30) return `${(b / (1 << 20)).toFixed(1)} MB`;
  return `${Math.round(b / (1 << 30))} GiB`;
};

export default function PGPage() {
  const tr = useT();
  const { token } = useAuth();
  const [agents, setAgents] = useState<AgentSummary[]>([]);
  const [targets, setTargets] = useState<StorageTargetView[]>([]);
  const [points, setPoints] = useState<PGPoint[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);

  // Conexión e inventario (el selector de bases se puebla del inventario).
  const [agentId, setAgentId] = useState("");
  const [host, setHost] = useState("");
  const [port, setPort] = useState("");
  const [user, setUser] = useState("");
  const [database, setDatabase] = useState("");
  const [targetId, setTargetId] = useState("");
  const [retentionDays, setRetentionDays] = useState("0");
  const [dbList, setDbList] = useState<PGDBView[]>([]);
  const [dbBusy, setDbBusy] = useState(false);

  // Detección de instancias PG del agente (PG_DISCOVER): rellena el puerto.
  const [pgInstances, setPgInstances] = useState<{ port?: string; service?: string }[]>([]);

  // Asistente de restauración.
  const [restoreFor, setRestoreFor] = useState<PGPoint | null>(null);
  const [dstAgentId, setDstAgentId] = useState("");
  const [dstHost, setDstHost] = useState("");
  const [dstPort, setDstPort] = useState("");
  const [dstUser, setDstUser] = useState("");
  const [dstDB, setDstDB] = useState("");
  const [dstCreate, setDstCreate] = useState(true);
  const [dstDrop, setDstDrop] = useState(false);
  const [restoreConfirm, setRestoreConfirm] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [ag, tg, rp] = await Promise.all([
        api<AgentList>("/api/v1/admin/agents", token),
        api<StorageTargetList>("/api/v1/admin/storage/targets", token),
        api<RestorePointViewList>("/api/v1/admin/pg/restore-points", token),
      ]);
      setAgents(ag.items ?? []);
      setTargets(tg.items ?? []);
      setPoints((rp.items ?? []).filter((r) => r.kind === "pg") as PGPoint[]);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not load PostgreSQL information.", "No se pudo cargar la información de PostgreSQL."));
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

  // Al elegir agente: PG_DISCOVER con polling corto; rellena el puerto si
  // el operador no lo ha tocado.
  useEffect(() => {
    if (!agentId) {
      setPgInstances([]);
      return;
    }
    let cancelled = false;
    (async () => {
      try {
        const res = await api<{ job_id: string }>("/api/v1/admin/pg/discover", token, {
          method: "POST",
          body: JSON.stringify({ agent_id: agentId }),
        });
        const jobURL = `/api/v1/admin/jobs/${res.job_id}`;
        for (let attempt = 0; attempt < 30 && !cancelled; attempt++) {
          await new Promise((r) => setTimeout(r, 2000));
          if (cancelled) return;
          const job = await api<{ state: string; result?: string }>(jobURL, token);
          if (cancelled) return;
          if (["succeeded", "failed", "canceled", "expired"].includes(job.state)) {
            if (job.state === "succeeded" && job.result) {
              const parsed = JSON.parse(job.result) as { items?: { port?: string; service?: string }[] };
              setPgInstances(parsed.items ?? []);
              if ((parsed.items ?? []).length) {
                const first = (parsed.items ?? [])[0];
                if (first?.port) setPort((prev) => prev || first.port || "");
              }
            }
            break;
          }
        }
      } catch {
        /* best-effort */
      }
    })();
    return () => { cancelled = true; };
  }, [agentId, token]);

  const runDump = () =>
    act("dump", async () => {
      if (!agentId || !database || !targetId) {
        setError(tr("Choose an agent, target and database.", "Elige un equipo, destino y base de datos."));
        return;
      }
      const res = await api<{ job_id: string }>("/api/v1/admin/pg/dump", token, {
        method: "POST",
        body: JSON.stringify({
          agent_id: agentId, host, port, user, database,
          storage_target_id: targetId, retention_days: Number(retentionDays) || 0,
        }),
      });
      setNotice(tr(`Dump started: job ${res.job_id}.`, `Volcado iniciado: trabajo ${res.job_id}.`));
      setTimeout(load, 4000);
    });

  const runInventory = () =>
    act("inventory", async () => {
      if (!agentId) {
        setError(tr("Choose an agent.", "Elige un equipo."));
        return;
      }
      setDbBusy(true);
      const res = await api<{ job_id: string }>("/api/v1/admin/pg/inventory", token, {
        method: "POST",
        body: JSON.stringify({ agent_id: agentId, host, port, user }),
      });
      setNotice(tr(`Inventory started: job ${res.job_id}.`, `Inventario iniciado: trabajo ${res.job_id}.`));
      // El resultado queda en el detalle del job; el operador puede abrirlo.
      setTimeout(() => setDbBusy(false), 1000);
    });

  const openRestore = (p: PGPoint) => {
    setRestoreFor(p);
    setDstAgentId(agentId);
    setDstHost(host);
    setDstPort(port);
    setDstUser(user);
    setDstDB(p.pg?.database ?? "");
    setDstCreate(true);
    setDstDrop(false);
    setRestoreConfirm(false);
    setError(null);
  };

  const launchRestore = () =>
    act("restore", async () => {
      if (!restoreFor?.pg?.repo_uri) return;
      if (!dstAgentId || !dstDB) {
        setError(tr("Choose the destination agent and database.", "Elige el equipo y la base de datos de destino."));
        return;
      }
      if (!restoreConfirm) {
        setError(tr("Confirm the restore.", "Confirma la restauración."));
        return;
      }
      const res = await api<{ job_id: string }>("/api/v1/admin/pg/restore", token, {
        method: "POST",
        body: JSON.stringify({
          agent_id: dstAgentId, host: dstHost, port: dstPort, user: dstUser,
          database: dstDB, create_db: dstCreate, drop_existing: dstDrop,
          repo_uri: restoreFor.pg.repo_uri,
        }),
      });
      setNotice(tr(`Restore started: job ${res.job_id}.`, `Restauración iniciada: trabajo ${res.job_id}.`));
      setRestoreFor(null);
    });

  return (
    <div>
      <h1 className="font-display text-3xl uppercase tracking-wide text-slate-100">{tr("PostgreSQL", "PostgreSQL")}</h1>
      <p className="mt-1 font-mono text-[10px] uppercase tracking-[0.28em] text-slate-500">
        {tr("pg_dump custom · pg_restore --list verification · createdb restore", "pg_dump personalizado · pg_restore --list verificación · createdb restauración")}
      </p>

      {notice ? (
        <div className="mt-4 border border-emerald-600/50 bg-emerald-950/40 px-3 py-2 font-mono text-xs text-emerald-300">
          {notice}
        </div>
      ) : null}
      {error ? (
        <div className="mt-4"><ErrorBox message={error} /></div>
      ) : null}

      <div className="panel mt-6 p-5">
        <h2 className="font-display text-lg uppercase tracking-wide text-slate-100">{tr("Operations", "Operaciones")}</h2>
        <p className="mt-1 font-mono text-[10px] text-slate-600">
          {tr("The password goes in the BDR_PG_PASSWORD environment variable of the agent service (it never travels over the API).", "La contraseña se pone en la variable de entorno BDR_PG_PASSWORD del servicio del agente (nunca viaja por la API).")}
        </p>
        <div className="mt-4 grid gap-4 md:grid-cols-3">
          <Field label={tr("Agent (PG host)", "Equipo (host PG)")}>
            <select value={agentId} onChange={(e) => setAgentId(e.target.value)}
              className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none">
              <option value="">{tr("— choose agent —", "— elegir equipo —")}</option>
              {agents.map((a) => <option key={a.id} value={a.id}>{a.hostname}</option>)}
            </select>
          </Field>
          <Field label={tr("Host", "Host")} hint={tr("empty = local socket", "vacío = socket local")}>
            <Input value={host} onChange={(e) => setHost(e.target.value)} placeholder="localhost" />
          </Field>
          <Field label={tr("Port", "Puerto")} hint={pgInstances.length
            ? tr(`detected instances: ${pgInstances.map((i) => `${i.service ?? "?"}${i.port ? ":" + i.port : ""}`).join(", ")}`, `instancias detectadas: ${pgInstances.map((i) => `${i.service ?? "?"}${i.port ? ":" + i.port : ""}`).join(", ")}`)
            : tr("choose an agent to auto-detect", "elige un equipo para auto-detectar")}>
            <Input value={port} onChange={(e) => setPort(e.target.value)} placeholder="5432" />
          </Field>
          <Field label={tr("User", "Usuario")}>
            <Input value={user} onChange={(e) => setUser(e.target.value)} placeholder="postgres" />
          </Field>
          <Field label={tr("Database", "Base de datos")} hint={dbBusy ? tr("inventory running…", "inventario en curso…") : tr("type the name or use Inventory", "escribe el nombre o usa Inventario")}>
            {dbList.length > 0 ? (
              <select value={database} onChange={(e) => setDatabase(e.target.value)}
                className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none">
                <option value="">— choose database —</option>
                {dbList.map((d) => (
                  <option key={d.name} value={d.name} disabled={!d.dumpable}>
                    {d.name}{d.is_system ? " · system" : ""}
                  </option>
                ))}
              </select>
            ) : (
              <Input value={database} onChange={(e) => setDatabase(e.target.value)} placeholder="app" />
            )}
          </Field>
          <Field label={tr("Target", "Destino")} hint={tr("S3 or filesystem/SMB", "S3 o sistema de archivos/SMB")}>
            <select value={targetId} onChange={(e) => setTargetId(e.target.value)}
              className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none">
              <option value="">— choose target —</option>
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
        </div>
        <div className="mt-4 flex flex-wrap gap-2">
          <Button loading={busy === "dump"} onClick={runDump}>{tr("Dump now", "Volcar ahora")}</Button>
          <Button variant="ghost" loading={busy === "inventory"} onClick={runInventory}>{tr("Inventory", "Inventario")}</Button>
        </div>
      </div>

      <div className="panel mt-6 p-5">
        <h2 className="font-display text-lg uppercase tracking-wide text-slate-100">{tr("Restore points", "Puntos de recuperación")}</h2>
        {loading ? (
          <p className="mt-3 text-sm text-slate-500">{tr("Loading…", "Cargando…")}</p>
        ) : points.length === 0 ? (
          <p className="mt-3 text-sm text-slate-500">{tr("No dumps yet. Start one above.", "Sin volcados todavía. Inicia uno arriba.")}</p>
        ) : (
          <table className="mt-4 w-full border-collapse text-left">
            <thead>
              <tr className="border-b border-ink-700 font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                <th className="py-2 pr-4">{tr("Date", "Fecha")}</th>
                <th className="py-2 pr-4">{tr("Database", "Base de datos")}</th>
                <th className="py-2 pr-4">{tr("Size", "Tamaño")}</th>
                <th className="py-2 pr-4">{tr("Verify", "Verificar")}</th>
                <th className="py-2 pr-4">{tr("Actions", "Acciones")}</th>
              </tr>
            </thead>
            <tbody>
              {points.map((rp) => (
                <tr key={rp.id} className="border-b border-ink-800/80 text-sm text-slate-300">
                  <td className="py-2 pr-4 font-mono text-xs">{rp.created_at?.slice(0, 16).replace("T", " ")}</td>
                  <td className="py-2 pr-4 font-mono text-signal">{rp.pg?.database ?? "—"}</td>
                  <td className="py-2 pr-4 font-mono text-xs">{fmtSize(rp.size_bytes)}</td>
                  <td className="py-2 pr-4">
                    <span className={cx("font-mono text-xs", rp.pg?.verified ? "text-emerald-400" : "text-slate-500")}>
                      {rp.pg?.verified ? tr("index OK", "índice OK") : tr("not verified", "sin verificar")}
                    </span>
                  </td>
                  <td className="py-2 pr-4">
                    <div className="flex gap-1.5">
                      <Button size="sm" variant="secondary"
                        loading={busy === `verify-${rp.snapshot_id}`}
                        onClick={() => act(`verify-${rp.snapshot_id}`, async () => {
                          const res = await api<{ job_id: string }>("/api/v1/admin/pg/verify", token, {
                            method: "POST", body: JSON.stringify({ repo_uri: rp.snapshot_id }),
                          });
                          setNotice(tr(`Verification started: job ${res.job_id}.`, `Verificación iniciada: trabajo ${res.job_id}.`));
                        })}>
                        {tr("Verify", "Verificar")}
                      </Button>
                      <Button size="sm" variant="ghost" onClick={() => openRestore(rp)}>{tr("Restore", "Restaurar")}</Button>
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {restoreFor ? (
        <Modal kicker={tr("PostgreSQL", "PostgreSQL")} title={tr(`Restore ${restoreFor.pg?.database}`, `Restaurar ${restoreFor.pg?.database}`)} onClose={() => setRestoreFor(null)} wide>
          <div className="space-y-5">
            <div className="border border-alert/50 bg-alert/10 px-3 py-2 font-mono text-xs text-alert">
              {tr("The restore creates or replaces the destination database on the chosen engine (createdb + pg_restore).", "La restauración crea o reemplaza la base de datos de destino en el motor elegido (createdb + pg_restore).")}
            </div>
            <div className="grid gap-4 md:grid-cols-2">
              <Field label={tr("Destination agent", "Equipo de destino")}>
                <select value={dstAgentId} onChange={(e) => setDstAgentId(e.target.value)}
                  className="w-full border border-ink-600 bg-ink-900 px-3 py-2 text-sm text-slate-200 focus:border-signal focus:outline-none">
                  <option value="">{tr("— choose agent —", "— elegir equipo —")}</option>
                  {agents.map((a) => <option key={a.id} value={a.id}>{a.hostname}</option>)}
                </select>
              </Field>
              <Field label={tr("Destination host", "Host de destino")} hint={tr("empty = agent local socket", "vacío = socket local del agente")}>
                <Input value={dstHost} onChange={(e) => setDstHost(e.target.value)} />
              </Field>
              <Field label={tr("Destination port", "Puerto de destino")}>
                <Input value={dstPort} onChange={(e) => setDstPort(e.target.value)} />
              </Field>
              <Field label={tr("Destination user", "Usuario de destino")}>
                <Input value={dstUser} onChange={(e) => setDstUser(e.target.value)} />
              </Field>
              <Field label={tr("Destination database", "Base de datos de destino")}>
                <Input value={dstDB} onChange={(e) => setDstDB(e.target.value)} />
              </Field>
            </div>
            <div className="flex flex-wrap gap-6 font-mono text-xs text-slate-300">
              <label className="flex items-center gap-2">
                <input type="checkbox" checked={dstCreate} onChange={(e) => setDstCreate(e.target.checked)} />
                {tr("createdb (clean engine)", "createdb (motor limpio)")}
              </label>
              <label className="flex items-center gap-2">
                <input type="checkbox" checked={dstDrop} onChange={(e) => setDstDrop(e.target.checked)} />
                {tr("--clean --if-exists (replace contents)", "--clean --if-exists (reemplazar contenidos)")}
              </label>
            </div>
            <label className="flex items-center gap-2 font-mono text-xs text-slate-300">
              <input type="checkbox" checked={restoreConfirm} onChange={(e) => setRestoreConfirm(e.target.checked)} />
              {tr("I confirm the restore into", "Confirmo la restauración en")} {dstDB || "—"}
            </label>
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => setRestoreFor(null)}>{tr("Cancel", "Cancelar")}</Button>
              <Button variant="danger" loading={busy === "restore"} onClick={launchRestore}>{tr("Restore", "Restaurar")}</Button>
            </div>
          </div>
        </Modal>
      ) : null}
    </div>
  );
}
