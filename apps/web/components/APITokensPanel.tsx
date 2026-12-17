"use client";

import { useCallback, useEffect, useState } from "react";
import {
  Badge,
  Button,
  Card,
  ErrorBox,
  Input,
  Select,
  cx,
} from "./ui";
import { useAuth } from "@/lib/auth";
import { useT } from "@/lib/language-context";
import {
  api,
  apiCreateSelfToken,
  apiCreateToken,
  apiListSelfTokens,
  apiListTokens,
  apiRevokeSelfToken,
  apiRevokeToken,
  type APIToken,
  type APITokenCreated,
} from "@/lib/api";
import { formatDateTime } from "@/lib/format";

type TokenScope = "admin" | "self";

interface MeData {
  user: { id: string; email: string; role: string };
  session: { auth_method: string };
  permissions: string[];
}

export function APITokensPanel() {
  const { token } = useAuth();
  const t = useT();

  const [me, setMe] = useState<MeData | null>(null);
  const [scope, setScope] = useState<TokenScope>("admin");
  const [items, setItems] = useState<APIToken[]>([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const [name, setName] = useState("");
  const [role, setRole] = useState("operator");
  const [ttlDays, setTtlDays] = useState("90");
  const [created, setCreated] = useState<APITokenCreated | null>(null);
  const [copied, setCopied] = useState(false);

  const isAdmin = Boolean(me?.permissions?.includes("admin"));
  const canUseSelf = Boolean(me?.session?.auth_method === "session");

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const m = await api<MeData>("/api/v1/auth/me", token);
      setMe(m);
      const admin = m.permissions?.includes("admin") ?? false;
      const activeScope: TokenScope = admin ? scope : "self";
      if (!admin && scope !== "self") {
        setScope("self");
      }
      const res =
        activeScope === "admin"
          ? await apiListTokens(token)
          : await apiListSelfTokens(token);
      setItems(res.items ?? []);
      setError(null);
    } catch (err) {
      setError(
        err instanceof Error
          ? err.message
          : t("Could not load API tokens.", "No se pudieron cargar los tokens de API."),
      );
    } finally {
      setLoading(false);
    }
  }, [token, scope, t]);

  useEffect(() => {
    load();
  }, [load]);

  async function onCreate(e: React.FormEvent) {
    e.preventDefault();
    if (!name.trim()) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    setCopied(false);
    try {
      const days = Number(ttlDays);
      const expires = Number.isFinite(days) && days > 0 ? Math.round(days * 86400) : 0;
      const res =
        scope === "admin" && isAdmin
          ? await apiCreateToken(token, {
              name: name.trim(),
              role,
              expires_in_seconds: expires,
            })
          : await apiCreateSelfToken(token, {
              name: name.trim(),
              expires_in_seconds: expires,
            });
      setCreated(res);
      setName("");
      setNotice(t("API token created.", "Token de API creado."));
      await load();
    } catch (err) {
      setError(
        err instanceof Error
          ? err.message
          : t("Could not create token.", "No se pudo crear el token."),
      );
    } finally {
      setBusy(false);
    }
  }

  async function onRevoke(tok: APIToken) {
    if (
      !window.confirm(
        t(
          `Revoke token "${tok.name}" (${tok.prefix}...)? Any CLI or integration using it will lose access.`,
          `¿Revocar el token "${tok.name}" (${tok.prefix}...)? Cualquier CLI o integración que lo use perderá acceso.`,
        ),
      )
    ) {
      return;
    }
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      if (scope === "admin" && isAdmin) {
        await apiRevokeToken(token, tok.id);
      } else {
        await apiRevokeSelfToken(token, tok.id);
      }
      setNotice(t("Token revoked.", "Token revocado."));
      await load();
    } catch (err) {
      setError(
        err instanceof Error
          ? err.message
          : t("Could not revoke token.", "No se pudo revocar el token."),
      );
    } finally {
      setBusy(false);
    }
  }

  const origin =
    typeof window !== "undefined" ? window.location.origin : "https://bdr.example";

  async function copyText(text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch {
      // ignore clipboard errors
    }
  }

  function tokenStatus(tok: APIToken): { label: string; tone: "signal" | "alert" | "danger" } {
    if (tok.revoked_at) return { label: t("Revoked", "Revocado"), tone: "danger" };
    if (tok.expires_at && new Date(tok.expires_at).getTime() <= Date.now()) {
      return { label: t("Expired", "Caducado"), tone: "alert" };
    }
    return { label: t("Active", "Activo"), tone: "signal" };
  }

  return (
    <div className="space-y-6">
      {error ? <ErrorBox message={error} /> : null}
      {notice ? (
        <div className="border border-signal/40 bg-signal/10 px-4 py-2 font-mono text-xs text-signal">
          {notice}
        </div>
      ) : null}

      {isAdmin && canUseSelf ? (
        <div className="flex flex-wrap gap-2">
          <button
            type="button"
            onClick={() => setScope("admin")}
            className={cx(
              "border px-3 py-1.5 font-mono text-xs uppercase tracking-widest2 transition",
              scope === "admin"
                ? "border-signal bg-signal/10 text-signal"
                : "border-ink-700 text-slate-400 hover:text-slate-200",
            )}
          >
            {t("All integration tokens", "Todos los tokens (Admin)")}
          </button>
          <button
            type="button"
            onClick={() => setScope("self")}
            className={cx(
              "border px-3 py-1.5 font-mono text-xs uppercase tracking-widest2 transition",
              scope === "self"
                ? "border-signal bg-signal/10 text-signal"
                : "border-ink-700 text-slate-400 hover:text-slate-200",
            )}
          >
            {t("My personal tokens", "Mis tokens personales")}
          </button>
        </div>
      ) : null}

      {created ? (
        <Card className="space-y-3 border-signal/60 bg-signal/5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="font-mono text-xs uppercase tracking-widest2 text-signal">
              {t(
                "Copy your token now — it will not be shown again",
                "Copia tu token ahora — no volverá a mostrarse",
              )}
            </h3>
            <Button type="button" variant="ghost" onClick={() => setCreated(null)}>
              {t("Dismiss", "Cerrar")}
            </Button>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <code className="flex-1 overflow-x-auto border border-ink-700 bg-ink-950 px-3 py-2 font-mono text-xs text-slate-100">
              {created.token}
            </code>
            <Button type="button" onClick={() => copyText(created.token)}>
              {copied ? t("Copied", "Copiado") : t("Copy token", "Copiar token")}
            </Button>
          </div>
          <div className="space-y-1">
            <p className="font-mono text-[10px] uppercase tracking-widest2 text-slate-400">
              {t("Quick CLI login", "Acceso rápido con bdrctl")}
            </p>
            <div className="flex flex-wrap items-center gap-2">
              <code className="flex-1 overflow-x-auto border border-ink-700 bg-ink-950 px-3 py-2 font-mono text-xs text-slate-300">
                {`bdrctl login --url ${origin} --token ${created.token}`}
              </code>
              <Button
                type="button"
                variant="secondary"
                onClick={() =>
                  copyText(`bdrctl login --url ${origin} --token ${created.token}`)
                }
              >
                {t("Copy command", "Copiar comando")}
              </Button>
            </div>
          </div>
        </Card>
      ) : null}

      <Card className="space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div>
            <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
              {t("Create API token", "Crear token de API")}
            </h2>
            <p className="mt-1 text-xs text-slate-400">
              {scope === "admin" && isAdmin
                ? t(
                    "Integration tokens can be scoped to viewer, operator or admin.",
                    "Los tokens de integración pueden limitarse a viewer, operator o admin.",
                  )
                : t(
                    "Personal tokens inherit your current account role.",
                    "Los tokens personales heredan el rol de tu cuenta actual.",
                  )}
            </p>
          </div>
        </div>
        <form onSubmit={onCreate} className="grid gap-3 sm:grid-cols-4 sm:items-end">
          <label className="block space-y-1.5 sm:col-span-2">
            <span className="block font-mono text-[10px] uppercase tracking-widest2 text-slate-400">
              {t("Name", "Nombre")}
            </span>
            <Input
              required
              placeholder={t("e.g. bdrctl-ops or ci-pipeline", "p. ej. bdrctl-ops o ci-pipeline")}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </label>
          {scope === "admin" && isAdmin ? (
            <label className="block space-y-1.5">
              <span className="block font-mono text-[10px] uppercase tracking-widest2 text-slate-400">
                {t("Role", "Rol")}
              </span>
              <Select value={role} onChange={(e) => setRole(e.target.value)}>
                <option value="viewer">viewer</option>
                <option value="operator">operator</option>
                <option value="admin">admin</option>
              </Select>
            </label>
          ) : null}
          <label className="block space-y-1.5">
            <span className="block font-mono text-[10px] uppercase tracking-widest2 text-slate-400">
              {t("Expiration", "Caducidad")}
            </span>
            <Select value={ttlDays} onChange={(e) => setTtlDays(e.target.value)}>
              <option value="30">{t("30 days", "30 días")}</option>
              <option value="90">{t("90 days", "90 días")}</option>
              <option value="365">{t("365 days", "365 días")}</option>
              {scope === "admin" && isAdmin ? (
                <option value="0">{t("No expiration", "Sin caducidad")}</option>
              ) : null}
            </Select>
          </label>
          <div className="sm:col-span-4">
            <Button type="submit" disabled={busy || !name.trim()}>
              {busy ? t("Creating…", "Creando…") : t("Generate token", "Generar token")}
            </Button>
          </div>
        </form>
      </Card>

      <Card className="space-y-3">
        <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
          {t("Issued tokens", "Tokens emitidos")}
        </h2>
        {loading ? (
          <p className="text-xs text-slate-400">{t("Loading…", "Cargando…")}</p>
        ) : items.length === 0 ? (
          <p className="text-xs text-slate-400">
            {t("No API tokens issued yet.", "No hay tokens de API emitidos todavía.")}
          </p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left font-mono text-xs">
              <thead>
                <tr className="border-b border-ink-700 text-[10px] uppercase tracking-widest2 text-slate-400">
                  <th className="py-2 pr-3">{t("Name", "Nombre")}</th>
                  <th className="py-2 pr-3">{t("Prefix", "Prefijo")}</th>
                  <th className="py-2 pr-3">{t("Role", "Rol")}</th>
                  <th className="py-2 pr-3">{t("Status", "Estado")}</th>
                  <th className="py-2 pr-3">{t("Last used", "Último uso")}</th>
                  <th className="py-2 pr-3">{t("Expires", "Caduca")}</th>
                  <th className="py-2 text-right">{t("Actions", "Acciones")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-ink-800">
                {items.map((tok) => {
                  const st = tokenStatus(tok);
                  return (
                    <tr key={tok.id}>
                      <td className="py-2 pr-3 text-slate-200">{tok.name}</td>
                      <td className="py-2 pr-3 text-slate-400">{tok.prefix}…</td>
                      <td className="py-2 pr-3 text-slate-300">{tok.role}</td>
                      <td className="py-2 pr-3">
                        <Badge tone={st.tone}>{st.label}</Badge>
                      </td>
                      <td className="py-2 pr-3 text-slate-400">
                        {tok.last_used_at ? formatDateTime(tok.last_used_at) : "—"}
                      </td>
                      <td className="py-2 pr-3 text-slate-400">
                        {tok.expires_at
                          ? formatDateTime(tok.expires_at)
                          : t("Never", "Nunca")}
                      </td>
                      <td className="py-2 text-right">
                        {!tok.revoked_at ? (
                          <Button
                            type="button"
                            variant="danger"
                            disabled={busy}
                            onClick={() => onRevoke(tok)}
                          >
                            {t("Revoke", "Revocar")}
                          </Button>
                        ) : (
                          <span className="text-slate-500">—</span>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      <Card className="space-y-3">
        <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
          {t("REST API & CLI reference", "Referencia API REST y CLI")}
        </h2>
        <p className="text-xs text-slate-400">
          {t(
            "Inspect all endpoints interactively via OpenAPI 3.1 or operate directly from the terminal with bdrctl.",
            "Consulta todos los endpoints de forma interactiva mediante OpenAPI 3.1 u opera desde consola con bdrctl.",
          )}
        </p>
        <div className="flex flex-wrap gap-2 font-mono text-xs">
          <a
            href="/api/docs"
            target="_blank"
            rel="noopener noreferrer"
            className="border border-signal/50 bg-signal/10 px-3 py-1.5 text-signal hover:bg-signal/20"
          >
            {t("Open API Docs (/api/docs)", "Abrir API Docs (/api/docs)")}
          </a>
          <a
            href="/api/v1/openapi.json"
            target="_blank"
            rel="noopener noreferrer"
            className="border border-ink-700 px-3 py-1.5 text-slate-300 hover:border-slate-500"
          >
            openapi.json
          </a>
          <a
            href="/api/v1/openapi.yaml"
            target="_blank"
            rel="noopener noreferrer"
            className="border border-ink-700 px-3 py-1.5 text-slate-300 hover:border-slate-500"
          >
            openapi.yaml
          </a>
        </div>
        <pre className="overflow-x-auto border border-ink-700 bg-ink-950 p-3 font-mono text-xs text-slate-300">
{`bdrctl login --url ${origin}
bdrctl status
bdrctl agents list -o table
bdrctl agents backup <host> --watch
bdrctl shell <host>`}
        </pre>
      </Card>
    </div>
  );
}
