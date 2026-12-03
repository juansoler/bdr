"use client";

import { useCallback, useEffect, useState } from "react";
import {
  Badge,
  Button,
  Card,
  ErrorBox,
  Input,
  PageHeader,
  Select,
  cx,
} from "@/components/ui";
import { RescueMediaPanel } from "@/components/RescueMediaModal";
import { useAuth } from "@/lib/auth";
import {
  api,
  apiConfigBackup,
  apiConfigRestore,
  type ConfigBackup,
} from "@/lib/api";
import { formatDateTime } from "@/lib/format";

interface SettingsData {
  environment_name: string;
  agent_offline_minutes: number;
  alert_min_severity: string;
  alert_renotify_hours: number;
  webhook_url: string;
  webhook_format?: string;
  webhook_secret?: string;
  webhook_secret_configured?: boolean;
  smtp_host: string;
  smtp_port: number;
  smtp_username: string;
  smtp_password?: string;
  smtp_password_configured?: boolean;
  smtp_from: string;
  smtp_to: string[];
  smtp_starttls: boolean;
  session_hours: number;
}

interface NotificationTestResult {
  webhook: string;
  email: string;
}

interface AuditEvent {
  seq: number;
  id: string;
  at: string;
  actor_type: string;
  actor_name?: string;
  action: string;
  target_type?: string;
  target_id?: string;
  result: string;
}

interface AuditVerify {
  ok: boolean;
  events: number;
  first_seq: number;
  last_seq: number;
  broken_at?: number;
  broken_reason?: string;
}

type Tab = "alerts" | "audit" | "backup";

function Labeled({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <label className="block space-y-1.5">
      <span className="block font-mono text-[10px] uppercase tracking-widest2 text-slate-400">
        {label}
      </span>
      {children}
    </label>
  );
}

export default function SettingsPage() {
  const { token } = useAuth();
  const [tab, setTab] = useState<Tab>("alerts");
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const [settings, setSettings] = useState<SettingsData | null>(null);
  const [smtpToText, setSmtpToText] = useState("");
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [testResult, setTestResult] = useState<NotificationTestResult | null>(null);

  const [auditItems, setAuditItems] = useState<AuditEvent[]>([]);
  const [auditFilter, setAuditFilter] = useState("");
  const [verifyRes, setVerifyRes] = useState<AuditVerify | null>(null);

  const [backupBusy, setBackupBusy] = useState(false);

  const loadSettings = useCallback(async () => {
    try {
      const s = await api<SettingsData>("/api/v1/admin/settings", token);
      setSettings(s);
      setSmtpToText((s.smtp_to ?? []).join(", "));
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not load settings.");
    }
  }, [token]);

  const loadAudit = useCallback(async () => {
    try {
      const q = auditFilter.trim()
        ? `?limit=100&action=${encodeURIComponent(auditFilter.trim())}`
        : "?limit=100";
      const res = await api<{ items: AuditEvent[] }>(`/api/v1/admin/audit${q}`, token);
      setAuditItems(res.items ?? []);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not load the audit log.");
    }
  }, [token, auditFilter]);

  useEffect(() => {
    if (tab === "alerts") loadSettings();
    if (tab === "audit") loadAudit();
  }, [tab, loadSettings, loadAudit]);

  async function saveSettings(e: React.FormEvent) {
    e.preventDefault();
    if (!settings) return;
    setSaving(true);
    setNotice(null);
    setError(null);
    try {
      const payload: SettingsData = {
        ...settings,
        smtp_to: smtpToText
          .split(",")
          .map((x) => x.trim())
          .filter(Boolean),
      };
      await api("/api/v1/admin/settings", token, {
        method: "PUT",
        body: JSON.stringify(payload),
      });
      setNotice("Settings saved.");
      await loadSettings();
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not save settings.");
    } finally {
      setSaving(false);
    }
  }

  async function testNotifications() {
    setTesting(true);
    setTestResult(null);
    setError(null);
    try {
      const res = await api<NotificationTestResult>(
        "/api/v1/admin/settings/test-notification",
        token,
        { method: "POST", body: "{}" },
      );
      setTestResult(res);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Error testing notifications.");
    } finally {
      setTesting(false);
    }
  }

  async function verifyAudit() {
    setError(null);
    try {
      const res = await api<AuditVerify>("/api/v1/admin/audit/verify", token);
      setVerifyRes(res);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not verify the audit log.");
    }
  }

  async function downloadConfigBackup() {
    setBackupBusy(true);
    setError(null);
    try {
      const snap = await apiConfigBackup(token);
      const blob = new Blob([JSON.stringify(snap, null, 2)], { type: "application/json" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = `bdr-config-${new Date().toISOString().slice(0, 10)}.json`;
      a.click();
      URL.revokeObjectURL(url);
      setNotice("Configuration backup downloaded.");
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not export the configuration.");
    } finally {
      setBackupBusy(false);
    }
  }

  async function handleRestoreFile(e: React.ChangeEvent<HTMLInputElement>) {
    const file = e.target.files?.[0];
    if (!file) return;
    setBackupBusy(true);
    setError(null);
    setNotice(null);
    try {
      const text = await file.text();
      const snap = JSON.parse(text) as ConfigBackup;
      await apiConfigRestore(token, snap);
      setNotice("Configuration restored successfully.");
    } catch (err) {
      setError(err instanceof Error ? err.message : "Invalid configuration file.");
    } finally {
      setBackupBusy(false);
      e.target.value = "";
    }
  }

  return (
    <div className="space-y-6">
      <PageHeader
        kicker="11 / System"
        title="Administration and settings"
        description="Alert channels (Webhook, Slack, Discord, Telegram, Teams, ntfy and SMTP), cryptographic audit verification and global backup."
      />

      <div className="flex flex-wrap gap-2 border-b border-ink-700 pb-3">
        {(
          [
            ["alerts", "Alerts and channels"],
            ["audit", "SHA-256 audit"],
            ["backup", "Configuration backup"],
          ] as const
        ).map(([id, label]) => (
          <button
            key={id}
            type="button"
            onClick={() => {
              setTab(id);
              setNotice(null);
              setError(null);
            }}
            className={cx(
              "border px-3 py-1.5 font-mono text-xs uppercase tracking-widest2 transition",
              tab === id
                ? "border-signal bg-signal/10 text-signal"
                : "border-ink-700 text-slate-400 hover:text-slate-200",
            )}
          >
            {label}
          </button>
        ))}
      </div>

      {error ? <ErrorBox message={error} /> : null}
      {notice ? (
        <div className="border border-signal/40 bg-signal/10 px-4 py-2 font-mono text-xs text-signal">
          {notice}
        </div>
      ) : null}

      {tab === "alerts" && settings ? (
        <form onSubmit={saveSettings} className="space-y-6">
          <Card className="space-y-4">
            <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
              General and thresholds
            </h2>
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
              <Labeled label="Environment name">
                <Input
                  value={settings.environment_name}
                  onChange={(e) => setSettings({ ...settings, environment_name: e.target.value })}
                />
              </Labeled>
              <Labeled label="Minutes without contact (offline)">
                <Input
                  type="number"
                  value={settings.agent_offline_minutes}
                  onChange={(e) =>
                    setSettings({ ...settings, agent_offline_minutes: Number(e.target.value) })
                  }
                />
              </Labeled>
              <Labeled label="Minimum severity">
                <Select
                  value={settings.alert_min_severity}
                  onChange={(e) => setSettings({ ...settings, alert_min_severity: e.target.value })}
                >
                  <option value="low">Low</option>
                  <option value="medium">Medium</option>
                  <option value="high">High</option>
                  <option value="critical">Critical</option>
                </Select>
              </Labeled>
              <Labeled label="Re-notify every (hours)">
                <Input
                  type="number"
                  value={settings.alert_renotify_hours}
                  onChange={(e) =>
                    setSettings({ ...settings, alert_renotify_hours: Number(e.target.value) })
                  }
                />
              </Labeled>
            </div>
          </Card>

          <Card className="space-y-4">
            <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
              Webhook / Native messaging
            </h2>
            <div className="grid gap-4 sm:grid-cols-3">
              <Labeled label="Format">
                <Select
                  value={settings.webhook_format ?? "generic"}
                  onChange={(e) => setSettings({ ...settings, webhook_format: e.target.value })}
                >
                  <option value="generic">Generic (JSON + HMAC)</option>
                  <option value="slack">Slack</option>
                  <option value="discord">Discord</option>
                  <option value="telegram">Telegram (?chat_id=...)</option>
                  <option value="teams">Microsoft Teams</option>
                  <option value="ntfy">ntfy</option>
                </Select>
              </Labeled>
              <Labeled label="Webhook URL">
                <Input
                  placeholder="https://..."
                  value={settings.webhook_url}
                  onChange={(e) => setSettings({ ...settings, webhook_url: e.target.value })}
                />
              </Labeled>
              <Labeled
                label={
                  settings.webhook_secret_configured
                    ? "Secret / Bearer (configured)"
                    : "Secret / Bearer (optional)"
                }
              >
                <Input
                  type="password"
                  placeholder="Leave empty to keep"
                  value={settings.webhook_secret ?? ""}
                  onChange={(e) => setSettings({ ...settings, webhook_secret: e.target.value })}
                />
              </Labeled>
            </div>
          </Card>

          <Card className="space-y-4">
            <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
              SMTP email
            </h2>
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
              <Labeled label="SMTP server">
                <Input
                  value={settings.smtp_host}
                  onChange={(e) => setSettings({ ...settings, smtp_host: e.target.value })}
                />
              </Labeled>
              <Labeled label="Port">
                <Input
                  type="number"
                  value={settings.smtp_port}
                  onChange={(e) => setSettings({ ...settings, smtp_port: Number(e.target.value) })}
                />
              </Labeled>
              <Labeled label="Sender (From)">
                <Input
                  value={settings.smtp_from}
                  onChange={(e) => setSettings({ ...settings, smtp_from: e.target.value })}
                />
              </Labeled>
              <Labeled label="SMTP user">
                <Input
                  value={settings.smtp_username}
                  onChange={(e) => setSettings({ ...settings, smtp_username: e.target.value })}
                />
              </Labeled>
              <Labeled
                label={
                  settings.smtp_password_configured
                    ? "SMTP password (configured)"
                    : "SMTP password"
                }
              >
                <Input
                  type="password"
                  placeholder="Leave empty to keep"
                  value={settings.smtp_password ?? ""}
                  onChange={(e) => setSettings({ ...settings, smtp_password: e.target.value })}
                />
              </Labeled>
              <Labeled label="Recipients (comma-separated)">
                <Input
                  value={smtpToText}
                  onChange={(e) => setSmtpToText(e.target.value)}
                />
              </Labeled>
            </div>
          </Card>

          <div className="flex flex-wrap items-center gap-3">
            <Button type="submit" variant="primary" loading={saving}>
              Save settings
            </Button>
            <Button type="button" variant="secondary" loading={testing} onClick={testNotifications}>
              Test channels
            </Button>
            {testResult ? (
              <span className="font-mono text-xs text-slate-300">
                Webhook: {testResult.webhook} · Email: {testResult.email}
              </span>
            ) : null}
          </div>
        </form>
      ) : null}

      {tab === "audit" ? (
        <Card className="space-y-4">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
              Chained audit log
            </h2>
            <div className="flex flex-wrap items-center gap-2">
              <Input
                placeholder="Filter action..."
                value={auditFilter}
                onChange={(e) => setAuditFilter(e.target.value)}
              />
              <Button variant="secondary" size="sm" onClick={loadAudit}>
                Search
              </Button>
              <Button variant="primary" size="sm" onClick={verifyAudit}>
                Verify SHA-256
              </Button>
            </div>
          </div>
          {verifyRes ? (
            <div className="flex items-center gap-3 border border-ink-700 bg-ink-900/60 px-3 py-2 font-mono text-xs">
              <Badge tone={verifyRes.ok ? "signal" : "danger"}>
                {verifyRes.ok ? "Chain intact" : "Chain broken"}
              </Badge>
              <span>
                {verifyRes.events} events (#{verifyRes.first_seq} – #{verifyRes.last_seq})
              </span>
              {!verifyRes.ok && verifyRes.broken_reason ? (
                <span className="text-danger">
                  seq {verifyRes.broken_at}: {verifyRes.broken_reason}
                </span>
              ) : null}
            </div>
          ) : null}
          <div className="overflow-x-auto">
            <table className="w-full text-left font-mono text-xs">
              <thead className="border-b border-ink-700 text-slate-500">
                <tr>
                  <th className="py-2 pr-3">#</th>
                  <th className="py-2 pr-3">Date</th>
                  <th className="py-2 pr-3">Actor</th>
                  <th className="py-2 pr-3">Action</th>
                  <th className="py-2 pr-3">Target</th>
                  <th className="py-2">Result</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-ink-800">
                {auditItems.map((ev) => (
                  <tr key={ev.id}>
                    <td className="py-2 pr-3 text-slate-500">{ev.seq}</td>
                    <td className="py-2 pr-3 text-slate-400">{formatDateTime(ev.at)}</td>
                    <td className="py-2 pr-3">{ev.actor_name || ev.actor_type}</td>
                    <td className="py-2 pr-3 text-signal">{ev.action}</td>
                    <td className="py-2 pr-3 text-slate-400">
                      {ev.target_type} {ev.target_id}
                    </td>
                    <td className="py-2">
                      <Badge tone={ev.result === "ok" ? "signal" : "danger"}>{ev.result}</Badge>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      ) : null}

      {tab === "backup" ? (
        <div className="space-y-6">
          <Card className="space-y-4">
            <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
              Control plane backup and migration
            </h2>
            <p className="text-sm text-slate-400">
              Export the operational configuration (settings, agents, plans, groups, S3/SMB targets,
              repo credentials and SQL plans) in portable JSON format to migrate or restore.
            </p>
            <div className="flex flex-wrap items-center gap-4">
              <Button variant="primary" loading={backupBusy} onClick={downloadConfigBackup}>
                Export configuration (JSON)
              </Button>
              <label className="cursor-pointer border border-ink-600 px-3 py-2 font-mono text-xs uppercase tracking-widest2 text-slate-300 hover:border-signal hover:text-signal">
                Restore from JSON
                <input
                  type="file"
                  accept="application/json"
                  className="hidden"
                  onChange={handleRestoreFile}
                />
              </label>
            </div>
          </Card>

          <Card className="space-y-4">
            <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
              Bare-metal boot media (rescue ISO)
            </h2>
            <p className="text-sm text-slate-400">
              Download the official <code className="text-signal">bdr-rescue-amd64.iso</code>{" "}
              image to have a contingency USB drive ready before any hardware
              incident.
            </p>
            <RescueMediaPanel token={token} />
          </Card>
        </div>
      ) : null}
    </div>
  );
}
