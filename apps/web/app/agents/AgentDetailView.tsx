"use client";

import Link from "next/link";
import { Fragment, useCallback, useEffect, useState } from "react";
import { JobDetailModal } from "@/components/JobDetailModal";
import { JobTable } from "@/components/JobTable";
import { ReconnectModal } from "@/components/ReconnectModal";
import { RevokeModal } from "@/components/RevokeModal";
import { TerminalConsole } from "@/components/TerminalConsole";
import { ScreenViewer } from "@/components/ScreenViewer";
import {
  Badge,
  Button,
  Card,
  EmptyState,
  ErrorBox,
  PageHeader,
  Progress,
  StatusBadge,
  VerifyBadge,
  cx,
  severityLabel,
  severityTone,
} from "@/components/ui";
import { useAuth } from "@/lib/auth";
import {
  ApiError,
  api,
  type AgentDetail,
  type BlockDevice,
  type NetInterface,
} from "@/lib/api";
import {
  formatBytes,
  formatDateTime,
  interfaceSummary,
  primaryIP,
  retentionSummary,
  shortId,
  timeAgo,
} from "@/lib/format";

export function AgentDetailView({ id }: { id: string }) {
  const { token } = useAuth();
  const [detail, setDetail] = useState<AgentDetail | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [showRevoke, setShowRevoke] = useState(false);
  const [detailJob, setDetailJob] = useState<string | null>(null);
  const [ctlVersion, setCtlVersion] = useState<string | null>(null);
  const [upgrading, setUpgrading] = useState(false);
  const [showTerminal, setShowTerminal] = useState(false);
  const [showScreen, setShowScreen] = useState(false);
  const [showReconnect, setShowReconnect] = useState(false);

  // Versión del control (para mostrar «Forzar actualización» solo si difiere).
  useEffect(() => {
    let alive = true;
    api<{ current: string }>("/api/v1/admin/system/update", token)
      .then((s) => {
        if (alive) setCtlVersion(s.current);
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, [token]);

  const load = useCallback(async () => {
    try {
      const d = await api<AgentDetail>(`/api/v1/admin/agents/${id}`, token);
      setDetail(d);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not load the agent details.");
    } finally {
      setLoading(false);
    }
  }, [id, token]);

  useEffect(() => {
    load();
    const interval = window.setInterval(load, 5000);
    return () => window.clearInterval(interval);
  }, [load]);

  async function backupNow() {
    if (!detail) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const out = await api<{ job_id: string }>(
        `/api/v1/admin/agents/${detail.agent.id}/backup`,
        token,
        { method: "POST", body: "{}" },
      );
      setNotice(`Job ${shortId(out.job_id)} queued.`);
      await load();
    } catch (err) {
      if (err instanceof ApiError && err.code === "E_PLAN_REQUIRED") {
        setError("This agent has no plan assigned. Create or assign a plan first.");
      } else {
        setError(err instanceof Error ? err.message : "Could not start the backup.");
      }
    } finally {
      setBusy(false);
    }
  }

  async function forceUpgrade() {
    if (!detail) return;
    setUpgrading(true);
    setError(null);
    setNotice(null);
    try {
      const out = await api<{ message: string }>(
        `/api/v1/admin/agents/${detail.agent.id}/upgrade`,
        token,
        { method: "POST", body: "{}" },
      );
      setNotice(out.message || "Update requested.");
      await load();
    } catch (err) {
      if (err instanceof ApiError && err.code === "E_UPGRADE_NONE") {
        setNotice(err.message);
      } else {
        setError(err instanceof Error ? err.message : "Could not request the update.");
      }
    } finally {
      setUpgrading(false);
    }
  }

  if (loading && !detail) {
    return (
      <div className="flex min-h-[40vh] items-center justify-center">
        <span className="h-8 w-8 animate-spin border border-signal border-t-transparent" />
      </div>
    );
  }

  if (error && !detail) {
    return (
      <div className="space-y-6">
        <PageHeader
          kicker="02 / Agent details"
          title="Agent"
          actions={
            <Link href="/agents">
              <Button variant="secondary">← Back to agents</Button>
            </Link>
          }
        />
        <ErrorBox message={error} onRetry={load} />
      </div>
    );
  }

  if (!detail) return null;

  const agent = detail.agent;
  const inv = agent.inventory;
  const revoked = agent.status === "revoked";
  const plans = detail.effective_plans ?? [];
  const jobs = detail.recent_jobs ?? [];
  const points = (detail.restore_points ?? []).slice(0, 10);
  const alerts = detail.open_alerts ?? [];

  return (
    <div className="space-y-6">
      <PageHeader
        kicker="02 / Agent details"
        title={agent.hostname}
        description={`Enrolled ${timeAgo(agent.enrolled_at)} · agent v${agent.agent_version || "—"} · ${agent.os_version || agent.os_family} ${agent.arch}`}
        actions={
          <>
            <Link href="/agents">
              <Button variant="quiet">← Agents</Button>
            </Link>
            <Button variant="secondary" onClick={load} loading={loading}>
              Refresh
            </Button>
            {!revoked ? (
              <>
                <Button variant="secondary" onClick={backupNow} loading={busy}>
                  Backup now
                </Button>
                <Button variant="secondary" onClick={() => setShowTerminal(true)}>
                  Open console
                </Button>
                <Button variant="secondary" onClick={() => setShowScreen(true)}>
                  View screen
                </Button>
                {ctlVersion && agent.agent_version && agent.agent_version !== ctlVersion ? (
                  <Button variant="secondary" onClick={forceUpgrade} loading={upgrading}>
                    Force update{ctlVersion ? ` to v${ctlVersion}` : ""}
                  </Button>
                ) : null}
                {agent.status === "offline" ? (
                  <Button variant="secondary" onClick={() => setShowReconnect(true)}>
                    Reconnect
                  </Button>
                ) : null}
                <Button variant="danger" onClick={() => setShowRevoke(true)}>
                  Revoke
                </Button>
              </>
            ) : null}
          </>
        }
      />

      {error ? <ErrorBox message={error} onRetry={load} /> : null}
      {notice ? (
        <div className="border border-signal/30 bg-signal/5 px-4 py-3 font-mono text-xs text-signal">
          {notice}
        </div>
      ) : null}
      {revoked ? (
        <div className="border border-neutral-500/30 bg-white/5 px-4 py-3 font-mono text-xs text-slate-400">
          Agent revoked{agent.revoked_at ? ` on ${formatDateTime(agent.revoked_at)}` : ""}
          {agent.revoked_reason ? ` — ${agent.revoked_reason}` : ""}.
        </div>
      ) : null}

      <div className="grid gap-6 xl:grid-cols-[1.35fr_0.65fr]">
        <div className="space-y-6">
          <Card className="overflow-hidden">
            <div className="flex items-center justify-between border-b border-ink-700 px-5 py-4">
              <div>
                <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
                  Protection
                </p>
                <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
                  Active plans
                </h2>
              </div>
              <Link
                href="/plans"
                className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500 transition hover:text-signal"
              >
                Plans →
              </Link>
            </div>
            <div className="p-2 sm:p-3">
              {plans.length === 0 ? (
                <div className="p-3">
                  <EmptyState
                    index="00 / PLANS"
                    title="No plan assigned"
                    description="This agent will not run backups until you assign a plan (directly or via a group)."
                    action={
                      <Link href="/plans">
                        <Button size="sm">Go to plans</Button>
                      </Link>
                    }
                  />
                </div>
              ) : (
                <div className="scroll-thin overflow-x-auto">
                  <table className="w-full min-w-[640px] border-collapse text-left">
                    <thead>
                      <tr className="border-b border-ink-700 font-mono text-[9px] uppercase tracking-[0.16em] text-slate-500">
                        <th className="px-3 py-3 font-normal">Plan</th>
                        <th className="px-3 py-3 font-normal">Via</th>
                        <th className="px-3 py-3 font-normal">Schedule</th>
                        <th className="px-3 py-3 font-normal">Retention</th>
                        <th className="px-3 py-3 font-normal">Next run</th>
                      </tr>
                    </thead>
                    <tbody>
                      {plans.map((ep) => (
                        <tr
                          key={ep.assignment_id}
                          className="border-b border-ink-800/80 text-sm transition hover:bg-white/[0.025]"
                        >
                          <td className="px-3 py-3">
                            <p className="text-slate-200">{ep.plan.name}</p>
                            <p className="mt-0.5 font-mono text-[10px] text-slate-600">
                              {ep.plan.kind === "image"
                                ? `full machine image${ep.plan.excludes && ep.plan.excludes.length > 0 ? ` · excl: ${ep.plan.excludes.join(", ")}` : ""}`
                                : (ep.plan.paths ?? []).join(" · ")}
                            </p>
                          </td>
                          <td className="px-3 py-3">
                            <Badge tone={ep.via === "group" ? "ice" : "signal"}>
                              {ep.via === "group" ? `group: ${ep.group_name ?? shortId(ep.group_id)}` : "direct"}
                            </Badge>
                          </td>
                          <td className="px-3 py-3 font-mono text-[10px] text-slate-500">
                            {ep.plan.schedule || "manual only"}
                            {ep.plan.window ? (
                              <span className="text-slate-600">
                                {" "}
                                · {ep.plan.window.start}–{ep.plan.window.end}
                              </span>
                            ) : null}
                          </td>
                          <td className="px-3 py-3 font-mono text-[10px] text-slate-500">
                            {retentionSummary(ep.plan.retention)}
                          </td>
                          <td className="whitespace-nowrap px-3 py-3 font-mono text-[10px] text-ice">
                            {formatDateTime(ep.next_run_at)}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          </Card>

          <Card className="overflow-hidden">
            <div className="flex items-center justify-between border-b border-ink-700 px-5 py-4">
              <div>
                <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
                  Activity
                </p>
                <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
                  Latest jobs
                </h2>
              </div>
              <Link
                href="/jobs"
                className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500 transition hover:text-signal"
              >
                View all →
              </Link>
            </div>
            <div className="p-2 sm:p-3">
              <JobTable
                jobs={jobs.slice(0, 8)}
                agents={[agent]}
                compact
                onView={(job) => setDetailJob(job.id)}
              />
            </div>
          </Card>

          <Card className="overflow-hidden">
            <div className="flex items-center justify-between border-b border-ink-700 px-5 py-4">
              <div>
                <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
                  Recovery
                </p>
                <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
                  Restore points
                </h2>
              </div>
              <Link
                href="/restore-points"
                className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500 transition hover:text-signal"
              >
                View all →
              </Link>
            </div>
            <div className="p-2 sm:p-3">
              {points.length === 0 ? (
                <div className="p-3">
                  <EmptyState
                    index="00 / RPS"
                    title="No backups yet"
                    description="When the first backup finishes successfully, its restore point will appear here."
                  />
                </div>
              ) : (
                <div className="scroll-thin overflow-x-auto">
                  <table className="w-full min-w-[640px] border-collapse text-left">
                    <thead>
                      <tr className="border-b border-ink-700 font-mono text-[9px] uppercase tracking-[0.16em] text-slate-500">
                        <th className="px-3 py-3 font-normal">Date</th>
                        <th className="px-3 py-3 font-normal">Source</th>
                        <th className="px-3 py-3 font-normal">Size</th>
                        <th className="px-3 py-3 font-normal">Verification</th>
                      </tr>
                    </thead>
                    <tbody>
                      {points.map((rp) => (
                        <tr
                          key={rp.id}
                          className="border-b border-ink-800/80 text-sm transition hover:bg-white/[0.025]"
                        >
                          <td className="whitespace-nowrap px-3 py-3 font-mono text-[10px] text-slate-400">
                            {formatDateTime(rp.created_at)}
                          </td>
                          <td className="px-3 py-3 font-mono text-[11px] text-slate-300" title={rp.source_path}>
                            <span className="block max-w-[280px] truncate">{rp.source_path}</span>
                          </td>
                          <td className="whitespace-nowrap px-3 py-3 font-mono text-[10px] text-slate-400">
                            {formatBytes(rp.size_bytes)} · {rp.files} files
                          </td>
                          <td className="px-3 py-3">
                            <VerifyBadge state={rp.verify_state} />
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          </Card>
        </div>

        <div className="space-y-6">
          <Card className="p-5">
            <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
              Status
            </p>
            <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
              Contact
            </h2>
            <div className="mt-4 space-y-3 font-mono text-[11px]">
              <Row label="Status">
                <StatusBadge status={agent.status} />
              </Row>
              <Row label="Last contact">{timeAgo(agent.last_seen_at)}</Row>
              <Row label="Next backup">{formatDateTime(agent.next_backup_at)}</Row>
              <Row label="Last backup">
                {formatDateTime(agent.last_backup_at)}
                {agent.last_backup_state === "failed" ? (
                  <span className="text-danger"> · failed</span>
                ) : null}
              </Row>
              <Row label="Certificate">{formatDateTime(agent.cert_expires_at)}</Row>
              <Row label="Repo user">{agent.repository_username || "—"}</Row>
              <Row label="Primary IP">{primaryIP(inv)}</Row>
              <Row label="Interfaces">
                {inv?.network?.length
                  ? `${interfaceSummary(inv)} active of ${inv.network.length}`
                  : "—"}
              </Row>
              <Row label="Current job">{shortId(agent.current_job_id)}</Row>
              {agent.upgrade_requested_at ? (
                <Row label="Forced update">
                  requested {timeAgo(agent.upgrade_requested_at)}
                </Row>
              ) : null}
              <Row label="Groups">
                {(agent.groups ?? []).length > 0 ? (
                  <span className="flex flex-wrap justify-end gap-1">
                    {(agent.groups ?? []).map((g) => (
                      <Badge key={g.id} tone="ice">
                        {g.name}
                      </Badge>
                    ))}
                  </span>
                ) : (
                  "—"
                )}
              </Row>
            </div>
          </Card>

          <Card className="p-5">
            <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
              Inventory
            </p>
            <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
              Hardware
            </h2>
            {!inv ? (
              <p className="mt-4 border border-ink-700 px-3 py-4 text-center font-mono text-[10px] uppercase tracking-widest2 text-slate-600">
                No inventory received
              </p>
            ) : (
              <div className="mt-4 space-y-4">
                <div className="grid grid-cols-2 gap-2">
                  <Tile label="CPU" value={`${inv.cpu_cores} vCPU`} />
                  <Tile label="RAM" value={`${Math.round(inv.ram_mb / 1024)} GB`} />
                  <Tile label="System" value={inv.os_version || inv.os_family} />
                  <Tile label="Architecture" value={inv.arch} />
                  <Tile label="Primary IP" value={primaryIP(inv)} />
                  <Tile
                    label="Interfaces"
                    value={
                      inv.network?.length
                        ? `${interfaceSummary(inv)} of ${inv.network.length}`
                        : "—"
                    }
                  />
                </div>
                <p className="font-mono text-[9px] uppercase tracking-widest2 text-slate-600">
                  Collected {timeAgo(inv.collected_at)}
                </p>

                {inv.disks && inv.disks.length > 0 ? (
                  <div>
                    <p className="mb-2 font-mono text-[9px] uppercase tracking-widest2 text-slate-500">
                      Mounted volumes
                    </p>
                    <div className="space-y-2">
                      {inv.disks.map((d) => {
                        const used =
                          d.total_bytes > 0
                            ? Math.max(0, Math.min(100, ((d.total_bytes - d.free_bytes) / d.total_bytes) * 100))
                            : 0;
                        return (
                          <div key={`${d.name}-${d.mountpoint}`} className="border border-ink-700 px-3 py-2">
                            <div className="flex items-center justify-between gap-2 font-mono text-[10px]">
                              <span className="text-slate-200">{d.mountpoint || d.name}</span>
                              <span className="text-slate-500">
                                {formatBytes(d.total_bytes - d.free_bytes)} / {formatBytes(d.total_bytes)}
                              </span>
                            </div>
                            <div className="mt-1.5">
                              <Progress
                                value={used}
                                tone={used > 90 ? "danger" : used > 75 ? "alert" : "signal"}
                              />
                            </div>
                            <p className="mt-1 font-mono text-[9px] text-slate-600">
                              free {formatBytes(d.free_bytes)}
                              {d.fs_type ? ` · ${d.fs_type}` : ""}
                            </p>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                ) : null}

                {inv.block_devices && inv.block_devices.length > 0 ? (
                  <div>
                    <p className="mb-2 font-mono text-[9px] uppercase tracking-widest2 text-slate-500">
                      Block devices
                    </p>
                    <div className="scroll-thin overflow-x-auto">
                      <table className="w-full border-collapse text-left">
                        <thead>
                          <tr className="border-b border-ink-700 font-mono text-[9px] uppercase tracking-[0.16em] text-slate-500">
                            <th className="py-2 pr-3 font-normal">Name</th>
                            <th className="py-2 pr-3 font-normal">Type</th>
                            <th className="py-2 pr-3 font-normal">Size</th>
                            <th className="py-2 font-normal">Mount</th>
                          </tr>
                        </thead>
                        <tbody>
                          <BlockRows devices={inv.block_devices} depth={0} />
                        </tbody>
                      </table>
                    </div>
                  </div>
                ) : null}

                {inv.network && inv.network.length > 0 ? (
                  <div>
                    <p className="mb-2 font-mono text-[9px] uppercase tracking-widest2 text-slate-500">
                      Network interfaces
                    </p>
                    <div className="space-y-2">
                      {inv.network.map((n) => (
                        <NetRow key={n.name} iface={n} primary={primaryIP(inv)} />
                      ))}
                    </div>
                  </div>
                ) : null}

                {inv.firmware ? (
                  <p className="font-mono text-[10px] text-slate-500">
                    Firmware: {inv.firmware.mode || "—"}
                    {inv.firmware.secure_boot === true ? " · secure boot" : ""}
                    {inv.firmware.tpm ? ` · TPM ${inv.firmware.tpm_version ?? ""}` : ""}
                  </p>
                ) : null}
                {inv.encrypted_volumes && inv.encrypted_volumes.length > 0 ? (
                  <div className="flex flex-wrap gap-1">
                    {inv.encrypted_volumes.map((v) => (
                      <Badge key={v.volume} tone={v.locked ? "alert" : "signal"}>
                        {v.volume}: {v.kind}
                        {v.locked ? " (locked)" : ""}
                      </Badge>
                    ))}
                  </div>
                ) : null}
              </div>
            )}
          </Card>

          <Card className="p-5">
            <div className="flex items-center justify-between gap-2">
              <div>
                <p className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">
                  Incidents
                </p>
                <h2 className="mt-1 font-display text-2xl uppercase tracking-wide text-slate-100">
                  Open alerts
                </h2>
              </div>
              <Link
                href="/alerts"
                className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500 transition hover:text-signal"
              >
                View all →
              </Link>
            </div>
            <div className="mt-4 space-y-2">
              {alerts.length === 0 ? (
                <p className="border border-signal/20 bg-signal/5 px-3 py-4 text-center font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
                  No alerts for this agent
                </p>
              ) : (
                alerts.map((a) => (
                  <div key={a.id} className="border border-ink-700 px-3 py-2.5">
                    <div className="flex items-center justify-between gap-2">
                      <Badge tone={severityTone(a.severity)}>{severityLabel(a.severity)}</Badge>
                      <span className="font-mono text-[10px] text-slate-500">×{a.count}</span>
                    </div>
                    <p className="mt-1.5 text-sm text-slate-200">{a.title}</p>
                    {a.detail ? (
                      <p className="mt-0.5 line-clamp-2 text-[11px] text-slate-500">{a.detail}</p>
                    ) : null}
                    <p className="mt-1 font-mono text-[9px] text-slate-600">
                      last {timeAgo(a.last_at)}
                    </p>
                  </div>
                ))
              )}
            </div>
          </Card>
        </div>
      </div>

      {showRevoke ? (
        <RevokeModal
          token={token}
          agent={agent}
          onClose={() => setShowRevoke(false)}
          onDone={() => {
            setNotice("Access revoked.");
            return load();
          }}
        />
      ) : null}
      {showReconnect ? (
        <ReconnectModal
          token={token}
          agent={agent}
          onClose={() => setShowReconnect(false)}
          onReconnected={() => {
            setNotice("Reconnect token generated. Run it on the machine and wait for the heartbeat.");
            void load();
          }}
        />
      ) : null}
      {detailJob ? (
        <JobDetailModal token={token} jobId={detailJob} onClose={() => setDetailJob(null)} />
      ) : null}
      {showTerminal ? (
        <div className="fixed inset-0 z-50 flex items-center justify-center p-4 bg-black/60">
          <div className="w-full max-w-4xl h-[85vh] bg-ink-950 border border-ink-700 rounded overflow-hidden">
            <div className="flex items-center justify-between border-b border-ink-700 px-4 py-3">
              <div className="flex items-center gap-2">
                <span className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">Terminal</span>
                <span className="text-slate-300">Remote console</span>
              </div>
              <Button variant="quiet" size="sm" onClick={() => setShowTerminal(false)}>
                Close
              </Button>
            </div>
            <TerminalConsole agentId={id} />
          </div>
        </div>
      ) : null}
      {showScreen ? (
        <div className="fixed inset-0 z-50 flex items-center justify-center p-4 bg-black/60">
          <div className="w-full max-w-5xl h-[85vh] bg-ink-950 border border-ink-700 rounded overflow-hidden flex flex-col">
            <div className="flex items-center justify-between border-b border-ink-700 px-4 py-3">
              <div className="flex items-center gap-2">
                <span className="font-mono text-[9px] uppercase tracking-widest2 text-signal/70">Screen</span>
                <span className="text-slate-300">Remote desktop</span>
              </div>
              <Button variant="quiet" size="sm" onClick={() => setShowScreen(false)}>
                Close
              </Button>
            </div>
            <div className="min-h-0 flex-1">
              <ScreenViewer agentId={id} osFamily={agent?.os_family} />
            </div>
          </div>
        </div>
      ) : null}
    </div>
  );
}

function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-3">
      <span className="text-slate-600">{label}</span>
      <span className="text-right text-slate-300">{children}</span>
    </div>
  );
}

function Tile({ label, value }: { label: string; value: string }) {
  return (
    <div className="border border-ink-700 px-3 py-2">
      <p className="font-mono text-[9px] uppercase tracking-widest2 text-slate-600">{label}</p>
      <p className="mt-0.5 truncate font-display text-lg uppercase text-slate-200" title={value}>
        {value}
      </p>
    </div>
  );
}

// NetRow pinta una interfaz del inventario: nombre y estado, MAC y sus
// direcciones (la IP primaria del equipo se resalta).
function NetRow({ iface, primary }: { iface: NetInterface; primary: string }) {
  const addresses = iface.addresses ?? [];
  return (
    <div className="border border-ink-700 px-3 py-2">
      <div className="flex items-center justify-between gap-2 font-mono text-[10px]">
        <span className="flex items-center gap-2 text-slate-200">
          <span className={cx("h-1.5 w-1.5 shrink-0", iface.up ? "bg-signal" : "bg-slate-600")} />
          {iface.name}
        </span>
        <span className={iface.up ? "text-slate-600" : "text-slate-700"}>
          {iface.up ? "up" : "down"}
        </span>
      </div>
      {iface.mac ? <p className="mt-1 font-mono text-[9px] text-slate-600">{iface.mac}</p> : null}
      {addresses.length > 0 ? (
        <div className="mt-1.5 flex flex-wrap gap-1">
          {addresses.map((a) => (
            <Badge key={a} tone={a.split("/")[0] === primary ? "ice" : "neutral"}>
              {a}
            </Badge>
          ))}
        </div>
      ) : (
        <p className="mt-1 font-mono text-[9px] text-slate-700">no addresses</p>
      )}
    </div>
  );
}

function BlockRows({
  devices,
  depth,
}: {
  devices: BlockDevice[];
  depth: number;
}) {
  return (
    <>
      {devices.map((d) => (
        <Fragment key={d.name}>
          <tr className="border-b border-ink-800/80 font-mono text-[10px] text-slate-400">
            <td className="py-2 pr-3" style={{ paddingLeft: `${depth * 14}px` }}>
              {d.name}
            </td>
            <td className="py-2 pr-3 text-slate-500">{d.type}</td>
            <td className="whitespace-nowrap py-2 pr-3">{formatBytes(d.size_bytes)}</td>
            <td className="py-2 text-slate-500">{d.mountpoint || "—"}</td>
          </tr>
          {d.children && d.children.length > 0 ? (
            <BlockRows devices={d.children} depth={depth + 1} />
          ) : null}
        </Fragment>
      ))}
    </>
  );
}
