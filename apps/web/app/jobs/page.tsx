"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import { JobDetailModal } from "@/components/JobDetailModal";
import { JobTable } from "@/components/JobTable";
import { Badge, Button, Card, EmptyState, ErrorBox, PageHeader, cx } from "@/components/ui";
import { useAuth } from "@/lib/auth";
import { ApiError, api, type AgentList, type Job, type JobList } from "@/lib/api";
import { shortId } from "@/lib/format";
import { useT } from "@/lib/language-context";
import { usePolling } from "@/lib/usePolling";

type Filter = "all" | "active" | "succeeded" | "failed";

const FILTERS: Array<{ id: Filter; label: string }> = [
  { id: "all", label: "All" },
  { id: "active", label: "Running" },
  { id: "succeeded", label: "Succeeded" },
  { id: "failed", label: "Failed" },
];

const PAGE_SIZE = 25;

export default function JobsPage() {
  const t = useT();
  const { token } = useAuth();
  const [jobs, setJobs] = useState<Job[]>([]);
  const [agents, setAgents] = useState<AgentList["items"]>([]);
  const [filter, setFilter] = useState<Filter>("all");
  const [limit, setLimit] = useState(PAGE_SIZE);
  const [loading, setLoading] = useState(true);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [detailJob, setDetailJob] = useState<string | null>(null);

  const load = useCallback(
    async (currentLimit: number) => {
      try {
        const [j, a] = await Promise.all([
          api<JobList>(`/api/v1/admin/jobs?limit=${currentLimit}`, token),
          api<AgentList>("/api/v1/admin/agents", token),
        ]);
        setJobs(j.items ?? []);
        setAgents(a.items ?? []);
        setError(null);
      } catch (err) {
        setError(err instanceof Error ? err.message : t("Could not load jobs.", "No se pudieron cargar los trabajos."));
      } finally {
        setLoading(false);
      }
    },
    [token, t],
  );

  const pollLoad = useCallback(() => load(limit), [load, limit]);
  useEffect(() => {
    pollLoad();
  }, [pollLoad]);
  usePolling(pollLoad, 5000);

  function loadMore() {
    setLimit((prev) => prev + PAGE_SIZE);
  }

  async function cancel(job: Job) {
    setBusyId(job.id);
    setError(null);
    setNotice(null);
    try {
      await api(`/api/v1/admin/jobs/${job.id}/cancel`, token, { method: "POST" });
      setNotice(t(`Cancellation requested for ${shortId(job.id)}.`, `Cancelación solicitada para ${shortId(job.id)}.`));
      await load(limit);
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setError(t(`Could not cancel ${shortId(job.id)}: the job already finished.`, `No se pudo cancelar ${shortId(job.id)}: el trabajo ya finalizó.`));
      } else {
        setError(err instanceof Error ? err.message : t("Could not cancel the job.", "No se pudo cancelar el trabajo."));
      }
    } finally {
      setBusyId(null);
    }
  }

  async function retry(job: Job) {
    setBusyId(job.id);
    setError(null);
    setNotice(null);
    try {
      await api(`/api/v1/admin/jobs/${job.id}/retry`, token, { method: "POST" });
      setNotice(t(`Retry queued (new job from ${shortId(job.id)}).`, `Reintento en cola (nuevo trabajo desde ${shortId(job.id)}).`));
      await load(limit);
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        setError(
          t(
            `Cannot retry ${shortId(job.id)}: ${err.message || "the job is not retryable right now."}`,
            `No se puede reintentar ${shortId(job.id)}: ${err.message || "el trabajo no admite reintento ahora mismo."}`,
          ),
        );
      } else {
        setError(err instanceof Error ? err.message : t("Could not retry the job.", "No se pudo reintentar el trabajo."));
      }
    } finally {
      setBusyId(null);
    }
  }

  const visible = useMemo(() => {
    if (filter === "all") return jobs;
    if (filter === "active")
      return jobs.filter((j) => j.state === "running" || j.state === "leased");
    return jobs.filter((j) => j.state === filter);
  }, [jobs, filter]);

  const counts = {
    active: jobs.filter((j) => j.state === "running" || j.state === "leased").length,
    succeeded: jobs.filter((j) => j.state === "succeeded").length,
    failed: jobs.filter((j) => j.state === "failed").length,
  };

  return (
    <div className="space-y-6">
      <PageHeader
        kicker={t("04 / Operations", "04 / Operaciones")}
        title={t("Jobs", "Trabajos")}
        description={t("Execution queue, progress and errors. Jobs are leased to the agent; if the lease expires, they return to the queue.", "Cola de ejecución, progreso y errores. Los trabajos se asignan al agente; si la asignación expira, vuelven a la cola.")}
        actions={
          <Button variant="secondary" onClick={() => load(limit)} loading={loading}>
            {t("Refresh", "Actualizar")}
          </Button>
        }
      />

      {error ? <ErrorBox message={error} onRetry={() => load(limit)} /> : null}
      {notice ? (
        <div className="border border-signal/30 bg-signal/5 px-4 py-3 font-mono text-xs text-signal">
          {notice}
        </div>
      ) : null}

      <div className="grid gap-3 sm:grid-cols-3">
        <Card cut className="p-4">
          <p className="font-mono text-[9px] uppercase tracking-widest2 text-slate-500">{t("Running", "En ejecución")}</p>
          <p className="mt-2 font-display text-3xl text-ice">{counts.active}</p>
        </Card>
        <Card cut className="p-4">
          <p className="font-mono text-[9px] uppercase tracking-widest2 text-slate-500">{t("Succeeded", "Correctos")}</p>
          <p className="mt-2 font-display text-3xl text-signal">{counts.succeeded}</p>
        </Card>
        <Card cut className="p-4">
          <p className="font-mono text-[9px] uppercase tracking-widest2 text-slate-500">{t("Failed", "Fallidos")}</p>
          <p className="mt-2 font-display text-3xl text-danger">{counts.failed}</p>
        </Card>
      </div>

      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-3 border-b border-ink-700 px-4 py-3">
          <div className="flex flex-wrap gap-1">
            {FILTERS.map((item) => (
              <button
                key={item.id}
                onClick={() => setFilter(item.id)}
                className={cx(
                  "border px-3 py-1.5 font-mono text-[10px] uppercase tracking-[0.14em] transition",
                  filter === item.id
                    ? "border-signal/40 bg-signal/10 text-signal"
                    : "border-transparent text-slate-500 hover:text-slate-200",
                )}
              >
                {t(item.label, { all: "Todos", active: "En ejecución", succeeded: "Correctos", failed: "Fallidos" }[item.id])}
              </button>
            ))}
          </div>
          <span className="font-mono text-[9px] uppercase tracking-widest2 text-slate-600">
            {t(`${visible.length} records · refresh 5 s`, `${visible.length} registros · actualización 5 s`)}
          </span>
        </div>
        <div className="p-2 sm:p-3">
          {visible.length === 0 ? (
            <EmptyState
              index="00 / QUEUE"
              title={jobs.length === 0 ? t("Queue empty", "Cola vacía") : t("No matches", "Sin coincidencias")}
              description={
                jobs.length === 0
                  ? t("Start a backup from Agents or wait for the schedule. Jobs will appear here with their progress.", "Inicia una copia desde Equipos o espera la programación. Los trabajos aparecerán aquí con su progreso.")
                  : t("Change the filter to see other states.", "Cambia el filtro para ver otros estados.")
              }
            />
          ) : (
            <JobTable
              jobs={visible}
              agents={agents}
              onView={(job) => setDetailJob(job.id)}
              onCancel={cancel}
              onRetry={retry}
              busyId={busyId}
            />
          )}
        </div>
        {jobs.length >= limit ? (
          <div className="flex items-center justify-center border-t border-ink-700 px-4 py-3">
            <Button variant="quiet" size="sm" onClick={loadMore}>
              {t("Load more", "Cargar más")}
            </Button>
          </div>
        ) : null}
      </Card>

      <div className="flex flex-wrap items-center gap-2 border-t border-ink-800 pt-4">
        <Badge tone="ice">{t("lease 10 min", "asignación 10 min")}</Badge>
        <Badge tone="signal">{t("progress renewal", "renovación de progreso")}</Badge>
        <Badge tone="neutral">{t("one job per agent", "un trabajo por equipo")}</Badge>
      </div>

      {detailJob ? (
        <JobDetailModal token={token} jobId={detailJob} onClose={() => setDetailJob(null)} />
      ) : null}
    </div>
  );
}
