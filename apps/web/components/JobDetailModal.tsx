"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { api, type Job, type JobEvent, type JobState } from "@/lib/api";
import { formatBytes, formatDateTime, shortId } from "@/lib/format";
import { Badge, Button, EmptyState, ErrorBox, Progress, StatusBadge, triggerLabel, cx } from "./ui";
import { Modal } from "./Modal";

const FINAL_STATES: JobState[] = ["succeeded", "failed", "canceled", "expired"];

// Detalle de un job con registro de eventos (estado / progreso / log).
// Mientras el job no esté terminado, refresca cada 2 segundos.
export function JobDetailModal({
  token,
  jobId,
  onClose,
}: {
  token: string;
  jobId: string;
  onClose: () => void;
}) {
  const [job, setJob] = useState<Job | null>(null);
  const [events, setEvents] = useState<JobEvent[]>([]);
  const [error, setError] = useState<string | null>(null);
  const lastSeq = useRef(0);

  const load = useCallback(
    async (quiet = false) => {
      if (!quiet) setError(null);
      try {
        const j = await api<Job>(`/api/v1/admin/jobs/${jobId}`, token);
        setJob(j);
        const after = lastSeq.current;
        const out = await api<{ items: JobEvent[] }>(
          `/api/v1/admin/jobs/${jobId}/events${after > 0 ? `?after=${after}` : ""}`,
          token,
        );
        const incoming = out?.items ?? [];
        if (incoming.length > 0) {
          lastSeq.current = incoming[incoming.length - 1].seq;
          setEvents((prev) => [...prev, ...incoming]);
        }
      } catch (err) {
        if (!quiet) setError(err instanceof Error ? err.message : "Could not load the job.");
      }
    },
    [jobId, token],
  );

  useEffect(() => {
    load();
  }, [load]);

  useEffect(() => {
    if (job && FINAL_STATES.includes(job.state)) return;
    const id = window.setInterval(() => load(true), 2000);
    return () => window.clearInterval(id);
  }, [job, load]);

  const finished = job ? FINAL_STATES.includes(job.state) : false;

  return (
    <Modal kicker={`Job ${shortId(jobId)}`} title={job ? job.type.replace("_", " ") : "Detail"} onClose={onClose} wide>
      <div className="mt-6 space-y-6">
        {error ? <ErrorBox message={error} onRetry={() => load()} /> : null}

        {!job && !error ? (
          <div className="flex items-center justify-center py-10">
            <span className="h-6 w-6 animate-spin border border-signal border-t-transparent" />
          </div>
        ) : null}

        {job ? (
          <>
            <div className="flex flex-wrap items-center gap-2">
              <StatusBadge status={job.state} />
              <Badge tone="neutral">trigger: {triggerLabel(job.trigger)}</Badge>
              <Badge tone="neutral">
                attempt {job.attempts}/{job.max_attempts || "—"}
              </Badge>
              {job.retry_of ? <Badge tone="alert">reattempt de {shortId(job.retry_of)}</Badge> : null}
            </div>

            <div className="grid gap-x-6 gap-y-3 border border-ink-700 p-4 font-mono text-[11px] sm:grid-cols-2">
              <InfoRow label="Job" value={job.id} />
              <InfoRow label="Agent" value={shortId(job.agent_id)} />
              {job.plan_id ? <InfoRow label="Plan" value={shortId(job.plan_id)} /> : null}
              {job.restore_point_id ? (
                <InfoRow label="Restore point" value={shortId(job.restore_point_id)} />
              ) : null}
              <InfoRow label="Created" value={formatDateTime(job.created_at)} />
              <InfoRow label="Started" value={formatDateTime(job.started_at)} />
              <InfoRow label="Finished" value={formatDateTime(job.finished_at)} />
              <InfoRow label="Updated" value={formatDateTime(job.updated_at)} />
            </div>

            <div>
              <div className="mb-2 flex items-center justify-between font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                <span>Progress</span>
                <span className="text-slate-300">
                  {job.bytes_total ? (
                    <>
                      {formatBytes(job.bytes_done)} / {formatBytes(job.bytes_total)} · {job.progress}%
                    </>
                  ) : (
                    `${job.progress}%`
                  )}
                </span>
              </div>
              <Progress
                value={job.progress}
                tone={job.state === "failed" ? "danger" : job.state === "succeeded" ? "signal" : "ice"}
                animated={job.state === "running" || job.state === "leased"}
              />
              {job.message ? (
                <p className="mt-2 font-mono text-[11px] text-slate-400">{job.message}</p>
              ) : null}
              {job.error_code ? (
                <p className="mt-2 font-mono text-[11px] text-danger">
                  {job.error_code}: {job.error_message ?? "no detail"}
                </p>
              ) : null}
              <IncompleteCleanup token={token} jobId={jobId} job={job} onDone={() => load(true)} />
              {job.result?.snapshots && job.result.snapshots.length > 0 ? (
                <div className="mt-3 space-y-1 border border-ink-700 bg-ink-950/60 p-3">
                  {job.result.snapshots.map((s) => (
                    <p key={s.id} className="font-mono text-[10px] text-slate-400">
                      <span className="text-signal">{s.path}</span> · {formatBytes(s.size_bytes)} ·{" "}
                      {s.files} files · {s.dirs} dirs
                      {s.error_count > 0 ? (
                        <span className="text-alert"> · {s.error_count} errors</span>
                      ) : null}
                    </p>
                  ))}
                </div>
              ) : null}
              {job.result?.restored && job.result.restored.length > 0 ? (
                <div className="mt-3 space-y-1 border border-ink-700 bg-ink-950/60 p-3">
                  {job.result.restored.map((r) => (
                    <p key={`${r.item}-${r.destination}`} className="font-mono text-[10px] text-slate-400">
                      <span className="text-ice">{r.item || "/"}</span> → {r.destination} ·{" "}
                      {formatBytes(r.bytes)} · {r.files} files
                      {r.verified ? (
                        <span className="text-signal">
                          {" "}· SHA-256 bit-for-bit OK ({r.verified_files ?? r.files} files)
                        </span>
                      ) : null}
                    </p>
                  ))}
                </div>
              ) : null}
              {job.result?.verified && (!job.result.restored || job.result.restored.length === 0) ? (
                <p className="mt-2 font-mono text-[10px] text-signal">
                  Physical bit-for-bit verification (SHA-256) completed before boot.
                </p>
              ) : null}
            </div>

            <div>
              <p className="mb-2 font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                Event log {finished ? "" : "· refresh 2 s"}
              </p>
              {events.length === 0 ? (
                <EmptyState
                  index="00 / LOG"
                  title="No events"
                  description="The agent has not published events for this job yet."
                />
              ) : (
                <div className="scroll-thin max-h-72 space-y-0.5 overflow-y-auto border border-ink-700 bg-ink-950/70 p-3">
                  {events.map((ev) => (
                    <p
                      key={ev.seq}
                      className={cx(
                        "font-mono text-[10px] leading-relaxed",
                        ev.level === "error" ? "text-danger" : ev.level === "warn" ? "text-alert" : "text-slate-400",
                      )}
                    >
                      <span className="text-slate-600">{formatDateTime(ev.at)}</span>{" "}
                      <span className="text-slate-600">[{ev.kind}]</span>{" "}
                      {ev.kind === "state" && ev.state ? <span className="text-ice">{ev.state} </span> : null}
                      {ev.kind === "progress" && typeof ev.percent === "number" ? (
                        <span className="text-ice">{ev.percent}% </span>
                      ) : null}
                      {ev.message ?? ""}
                    </p>
                  ))}
                </div>
              )}
            </div>

            <div className="flex justify-end border-t border-ink-700 pt-5">
              <Button variant="secondary" size="sm" onClick={() => load()}>
                Refresh now
              </Button>
            </div>
          </>
        ) : null}
      </div>
    </Modal>
  );
}

function InfoRow({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex items-baseline justify-between gap-3">
      <span className="text-slate-600">{label}</span>
      <span className="truncate text-slate-300" title={value}>
        {value}
      </span>
    </div>
  );
}

// Tarjeta de limpieza para jobs de backup fallidos/cancelados que dejaron
// objetos a medias en el destino (result.dest_prefix). Dos pasos: consulta
// el tamaño y pide confirmación antes de borrar.
function IncompleteCleanup({
  token,
  jobId,
  job,
  onDone,
}: {
  token: string;
  jobId: string;
  job: Job;
  onDone: () => void;
}) {
  const prefix = job.result?.dest_prefix;
  const cleaned = job.result?.cleaned;
  const [preview, setPreview] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const showCard =
    (job.state === "failed" || job.state === "canceled") && !!prefix && !cleaned;
  if (!showCard) {
    return cleaned ? (
      <p className="font-mono text-[10px] text-slate-500">
        Incomplete objects cleaned from the destination.
      </p>
    ) : null;
  }

  const previewCleanup = async () => {
    setBusy(true);
    setError(null);
    try {
      const out = await api<{ objects: number; bytes: number }>(
        `/api/v1/admin/jobs/${jobId}/cleanup-incomplete`,
        token,
      );
      setPreview(
        out.objects > 0
          ? `${out.objects} unreferenced objects · ${formatBytes(out.bytes)}`
          : "the destination no longer has objects under that prefix",
      );
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not query the destination.");
    } finally {
      setBusy(false);
    }
  };

  const runCleanup = async () => {
    setBusy(true);
    setError(null);
    try {
      await api(`/api/v1/admin/jobs/${jobId}/cleanup-incomplete`, token, { method: "POST" });
      onDone();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not clean the destination.");
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="mt-3 space-y-2 border border-alert/40 bg-alert/5 p-3">
      <p className="font-mono text-[11px] text-alert">
        The backup was left half-done and left unreferenced objects in the destination:
      </p>
      <p className="truncate font-mono text-[10px] text-slate-400" title={prefix}>
        {prefix}
      </p>
      {preview ? (
        <p className="font-mono text-[11px] text-slate-300">{preview}</p>
      ) : null}
      {error ? <ErrorBox message={error} onRetry={() => setError(null)} /> : null}
      <div className="flex flex-wrap items-center gap-2">
        {!preview ? (
          <Button variant="secondary" size="sm" disabled={busy} onClick={previewCleanup}>
            {busy ? "Querying…" : "Check how much it uses"}
          </Button>
        ) : (
          <>
            <Button variant="danger" size="sm" disabled={busy} onClick={runCleanup}>
              {busy ? "Cleaning…" : "Confirm cleanup"}
            </Button>
            <Button variant="secondary" size="sm" disabled={busy} onClick={() => setPreview(null)}>
              Cancel
            </Button>
          </>
        )}
        <span className="font-mono text-[10px] text-slate-500">
          Si vas a reintentar el backup, no limpies: el reattempt reutiliza estos objetos.
        </span>
      </div>
    </div>
  );
}
