"use client";

import Link from "next/link";
import { useCallback, useEffect, useState } from "react";
import { JobDetailModal } from "@/components/JobDetailModal";
import { JobTable } from "@/components/JobTable";
import {
  Badge,
  Button,
  Card,
  EmptyState,
  ErrorBox,
  PageHeader,
  Stat,
  repoStatusLabel,
  repoStatusTone,
  severityLabel,
  severityTone,
} from "@/components/ui";
import { useAuth } from "@/lib/auth";
import { api, type AgentList, type Job, type JobList, type Summary } from "@/lib/api";
import { formatBytes, formatDateTime, timeAgo } from "@/lib/format";
import { useT } from "@/lib/language-context";

const SEVERITIES = ["critical", "high", "medium", "low"] as const;

export default function DashboardPage() {
  const t = useT();
  const { token } = useAuth();
  const [summary, setSummary] = useState<Summary | null>(null);
  const [jobs, setJobs] = useState<JobList["items"]>([]);
  const [agents, setAgents] = useState<AgentList["items"]>([]);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [lastLoaded, setLastLoaded] = useState<string | null>(null);
  const [detailJob, setDetailJob] = useState<Job | null>(null);

  const load = useCallback(async () => {
    try {
      const [s, j, a] = await Promise.all([
        api<Summary>("/api/v1/admin/summary", token),
        api<JobList>("/api/v1/admin/jobs?limit=8", token),
        api<AgentList>("/api/v1/admin/agents", token),
      ]);
      setSummary(s);
      setJobs(j.items ?? []);
      setAgents(a.items ?? []);
      setLastLoaded(new Date().toISOString());
      setError(null);
    } catch (err) {
      setError(
        err instanceof Error
          ? err.message
          : t("Could not load the summary.", "No se pudo cargar el resumen."),
      );
    } finally {
      setLoading(false);
    }
  }, [token, t]);

  useEffect(() => {
    load();
    const id = window.setInterval(load, 5000);
    return () => window.clearInterval(id);
  }, [load]);

  const protectedCount = summary?.agents_protected ?? 0;
  const total = summary?.agents_total ?? 0;
  const ratio = summary?.success_24h;
  const successPct = ratio && ratio.percent >= 0 ? Math.round(ratio.percent) : -1;
  const upcoming = summary?.upcoming ?? [];
  const alertsOpen = summary?.alerts_open ?? {};
  const alertsTotal = Object.values(alertsOpen).reduce((acc, n) => acc + n, 0);

  return (
    <div className="space-y-8">
      <PageHeader
        kicker={t("01 / Overview", "01 / Resumen")}
        title={t("Protection summary", "Resumen de protección")}
        description={t(
          "Protected machines, backup effectiveness, activity and repository status. Data refreshes every five seconds.",
          "Equipos protegidos, eficacia de las copias de seguridad, actividad y estado del repositorio. Los datos se actualizan cada cinco segundos.",
        )}
        actions={
          <Button variant="secondary" onClick={load} loading={loading}>
            {t("Refresh", "Actualizar")}
          </Button>
        }
      />

      {error ? <ErrorBox message={error} onRetry={load} /> : null}

      <div className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
        <div className="rise" style={{ animationDelay: "0ms" }}>
          <Stat
            index="A1"
            label={t("Protected agents", "Equipos protegidos")}
            value={t(`${protectedCount} of ${total}`, `${protectedCount} de ${total}`)}
            hint={t(
              `${summary?.agents_online ?? 0} online · ${summary?.agents_revoked ?? 0} revoked`,
              `${summary?.agents_online ?? 0} en línea · ${summary?.agents_revoked ?? 0} revocados`,
            )}
            tone={total > 0 && protectedCount >= total ? "signal" : total > 0 ? "alert" : "neutral"}
          />
        </div>
        <div className="rise" style={{ animationDelay: "60ms" }}>
          <Stat
            index="A2"
            label={t("24-hour success", "Éxito en 24 horas")}
            value={successPct >= 0 ? `${successPct}%` : "—"}
            hint={t(
              `${ratio?.succeeded ?? 0} succeeded · ${ratio?.failed ?? 0} failed`,
              `${ratio?.succeeded ?? 0} correctos · ${ratio?.failed ?? 0} fallidos`,
            )}
            tone={
              successPct < 0
                ? "neutral"
                : successPct >= 90
                  ? "signal"
                  : successPct >= 70
                    ? "alert"
                    : "danger"
            }
          />
        </div>
        <div className="rise" style={{ animationDelay: "120ms" }}>
          <Stat
            index="A3"
            label={t("Active jobs", "Trabajos activos")}
            value={summary?.jobs_active ?? 0}
            hint={t("in queue or running", "en cola o en ejecución")}
            tone="ice"
          />
        </div>
        <div className="rise" style={{ animationDelay: "180ms" }}>
          <Stat
            index="A4"
            label={t("Recovery points", "Puntos de recuperación")}
            value={summary?.restore_points ?? 0}
            hint={t(
              `${formatBytes(summary?.logical_bytes)} logical bytes in repository`,
              `${formatBytes(summary?.logical_bytes)} bytes lógicos en el repositorio`,
            )}
            tone="signal"
          />
        </div>
      </div>

      {total === 0 && !loading ? (
        <EmptyState
          index={t("00 / ONBOARDING", "00 / PRIMEROS PASOS")}
          title={t("Not yet any teams", "Aún no hay equipos")}
          description={t(
            "Generate a one-time token and install the agent on the first machine. When you send your first heartbeat it will appear here.",
            "Genera un token de un solo uso e instala el agente en el primer equipo. Cuando envíe su primer latido aparecerá aquí.",
          )}
          action={
            <Link href="/agents">
              <Button>{t("Install first agent", "Instalar el primer equipo")}</Button>
            </Link>
          }
        />
      ) : null}

      <div className="grid gap-6 xl:grid-cols-[1.45fr_0.55fr]">
        <Card className="overflow-hidden">
          <div className="flex items-center justify-between border-b border-ink-700 px-5 py-4">
            <div>
              <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
                {t("Activity", "Actividad")}
              </p>
              <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
                {t("Latest jobs", "Últimos trabajos")}
              </h2>
            </div>
            <Link
              href="/jobs"
              className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500 transition hover:text-signal"
            >
              {t("View all →", "Ver todos →")}
            </Link>
          </div>
          <div className="p-2 sm:p-3">
            <JobTable jobs={jobs.slice(0, 6)} agents={agents} compact onView={setDetailJob} />
          </div>
        </Card>

        <div className="space-y-6">
          <Card className="p-5">
            <div className="flex items-center justify-between gap-2">
              <div>
                <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
                  {t("Scheduling", "Programación")}
                </p>
                <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
                  {t("Upcoming backups", "Próximas copias de seguridad")}
                </h2>
              </div>
              <Link
                href="/plans"
                className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500 transition hover:text-signal"
              >
                {t("Plans →", "Planes →")}
              </Link>
            </div>
            <div className="mt-4 space-y-2">
              {upcoming.slice(0, 6).map((run) => (
                <div
                  key={`${run.at}-${run.plan_id}-${run.agent_id}`}
                  className="flex items-center justify-between gap-3 border border-ink-700 px-3 py-2"
                >
                  <div className="min-w-0">
                    <p className="truncate text-sm text-slate-200" title={run.plan_name}>
                      {run.plan_name}
                    </p>
                    <p className="font-mono text-[10px] text-slate-500">{run.hostname}</p>
                  </div>
                  <span className="whitespace-nowrap font-mono text-[10px] text-ice">
                    {formatDateTime(run.at)}
                  </span>
                </div>
              ))}
              {upcoming.length === 0 ? (
                <p className="border border-ink-700 px-3 py-4 text-center font-mono text-[10px] uppercase tracking-widest2 text-slate-600">
                  {t("No scheduled runs", "Sin ejecuciones programadas")}
                </p>
              ) : null}
            </div>
          </Card>

          <Card className="p-5">
            <div className="flex items-center justify-between gap-2">
              <div>
                <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
                  {t("Incidents", "Incidencias")}
                </p>
                <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
                  {t("Open alerts", "Alertas abiertas")}
                </h2>
              </div>
              <Link
                href="/alerts"
                className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500 transition hover:text-signal"
              >
                {t("View alerts →", "Ver alertas →")}
              </Link>
            </div>
            {alertsTotal === 0 ? (
              <p className="mt-4 border border-signal/20 bg-signal/5 px-3 py-4 text-center font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
                {t("No open alerts", "Sin alertas abiertas")}
              </p>
            ) : (
              <div className="mt-4 space-y-2">
                {SEVERITIES.map((sev) => {
                  const n = alertsOpen[sev] ?? 0;
                  if (n === 0) return null;
                  return (
                    <Link
                      key={sev}
                      href={`/alerts?severidad=${sev}`}
                      className="flex items-center justify-between gap-3 border border-ink-700 px-3 py-2 transition hover:border-signal/40"
                    >
                      <Badge tone={severityTone(sev)}>{severityLabel(sev)}</Badge>
                      <span className="font-mono text-sm text-slate-200">{n}</span>
                    </Link>
                  );
                })}
              </div>
            )}
          </Card>

          <Card className="p-5">
            <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
              {t("Repository", "Repositorio")}
            </p>
            <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
              {t("Destination status", "Estado del destino")}
            </h2>
            <div className="mt-4 flex items-center justify-between gap-3 border border-ink-700 px-3 py-3">
              <span className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                Kopia
              </span>
              <Badge tone={repoStatusTone(summary?.repository_status ?? "unknown")}>
                {repoStatusLabel(summary?.repository_status ?? "unknown")}
              </Badge>
            </div>
            <p className="mt-3 font-mono text-[10px] text-slate-600">
              {t("Scheduler: ", "Programador: ")}
              {summary?.last_scheduler_tick
                ? timeAgo(summary.last_scheduler_tick)
                : t("no signal", "sin señal")}
            </p>
          </Card>

          <Card className="p-5">
            <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
              {t("Access", "Acceso")}
            </p>
            <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
              {t("Operations", "Operaciones")}
            </h2>
            <div className="mt-4 grid gap-2">
              {[
                { href: "/agents", label: t("Install agent", "Instalar equipo") },
                { href: "/plans", label: t("Create plan", "Crear plan") },
                { href: "/restore-points", label: t("Browse backups", "Explorar copias") },
                { href: "/jobs", label: t("Review failures", "Revisar fallos") },
              ].map((item) => (
                <Link
                  key={item.href}
                  href={item.href}
                  className="flex items-center justify-between border border-ink-700 px-3 py-3 transition hover:border-signal/40 hover:bg-signal/5"
                >
                  <span className="font-display text-base uppercase tracking-[0.14em] text-slate-200">
                    {item.label}
                  </span>
                  <span className="font-mono text-[10px] text-slate-500">→</span>
                </Link>
              ))}
            </div>
          </Card>
        </div>
      </div>

      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-ink-800 pt-4 font-mono text-[9px] uppercase tracking-[0.18em] text-slate-600">
        <span>
          {t("Last read: ", "Última lectura: ")}
          {formatDateTime(lastLoaded ?? undefined)}
        </span>
        <span>{t("Automatic refresh · 5 s", "Actualización automática · 5 s")}</span>
      </div>

      {detailJob ? (
        <JobDetailModal token={token} jobId={detailJob.id} onClose={() => setDetailJob(null)} />
      ) : null}
    </div>
  );
}
