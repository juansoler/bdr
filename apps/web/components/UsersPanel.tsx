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
import { api, type UserView } from "@/lib/api";
import { formatDateTime } from "@/lib/format";

// Gestión de usuarios y acceso (RBAC + TOTP + estado de la cuenta).
// El backend expone GET/POST /admin/users y PATCH/DELETE /admin/users/{id};
// el PATCH con `password` hace reset de contraseña y revoca las sesiones.
export function UsersPanel() {
  const { token } = useAuth();
  const t = useT();
  const [users, setUsers] = useState<UserView[]>([]);
  const [meId, setMeId] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  // Alta de usuario
  const [showCreate, setShowCreate] = useState(false);
  const [nuEmail, setNuEmail] = useState("");
  const [nuName, setNuName] = useState("");
  const [nuPass, setNuPass] = useState("");
  const [nuRole, setNuRole] = useState("viewer");

  // Reset de contraseña por fila
  const [resetId, setResetId] = useState<string | null>(null);
  const [resetPass, setResetPass] = useState("");

  const load = useCallback(async () => {
    try {
      const [list, me] = await Promise.all([
        api<{ items: UserView[] }>("/api/v1/admin/users", token),
        api<{ user: { id: string } }>("/api/v1/auth/me", token),
      ]);
      setUsers(list.items ?? []);
      setMeId(me.user?.id ?? null);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : t("Could not load users.", "No se pudieron cargar los usuarios."));
    } finally {
      setLoading(false);
    }
  }, [token, t]);

  useEffect(() => {
    load();
  }, [load]);

  async function createUser(e: React.FormEvent) {
    e.preventDefault();
    setBusy("create");
    setError(null);
    setNotice(null);
    try {
      await api("/api/v1/admin/users", token, {
        method: "POST",
        body: JSON.stringify({
          email: nuEmail.trim(),
          name: nuName.trim() || undefined,
          password: nuPass,
          role: nuRole,
        }),
      });
      setNuEmail("");
      setNuName("");
      setNuPass("");
      setNuRole("viewer");
      setShowCreate(false);
      setNotice(t("User created.", "Usuario creado."));
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : t("Could not create the user.", "No se pudo crear el usuario."));
    } finally {
      setBusy(null);
    }
  }

  async function patchUser(u: UserView, body: Record<string, unknown>, okMsg: string) {
    setBusy(u.id);
    setError(null);
    setNotice(null);
    try {
      await api(`/api/v1/admin/users/${u.id}`, token, {
        method: "PATCH",
        body: JSON.stringify(body),
      });
      setNotice(okMsg);
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : t("Could not update the user.", "No se pudo actualizar el usuario."));
    } finally {
      setBusy(null);
    }
  }

  async function removeUser(u: UserView) {
    if (!window.confirm(t(`Delete the account ${u.email}? Its sessions will be revoked.`, `¿Eliminar la cuenta ${u.email}? Sus sesiones serán revocadas.`))) {
      return;
    }
    setBusy(u.id);
    setError(null);
    setNotice(null);
    try {
      await api(`/api/v1/admin/users/${u.id}`, token, { method: "DELETE" });
      setNotice(t("User deleted.", "Usuario eliminado."));
      await load();
    } catch (err) {
      setError(err instanceof Error ? err.message : t("Could not delete the user.", "No se pudo eliminar el usuario."));
    } finally {
      setBusy(null);
    }
  }

  const roleLabel = (role: string) =>
    role === "admin"
      ? t("Admin", "Administrador")
      : role === "operator"
        ? t("Operator", "Operador")
        : t("Viewer", "Lector");

  return (
    <div className="space-y-6">
      <Card className="space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <h2 className="font-mono text-xs uppercase tracking-widest2 text-slate-300">
            {t("Users and access", "Usuarios y acceso")}
          </h2>
          <Button size="sm" onClick={() => setShowCreate((v) => !v)}>
            {showCreate ? t("Close form", "Cerrar formulario") : t("Add user", "Añadir usuario")}
          </Button>
        </div>
        <p className="text-sm leading-relaxed text-slate-400">
          {t(
            "Accounts with role-based access: Admin (everything), Operator (operate agents, plans and restores) and Viewer (read-only). Password resets revoke that account's sessions.",
            "Cuentas con acceso por rol: Administrador (todo), Operador (opera equipos, planes y restauraciones) y Lector (solo lectura). Un reset de contraseña revoca las sesiones de esa cuenta.",
          )}
        </p>

        {showCreate ? (
          <form onSubmit={createUser} className="grid gap-3 border border-ink-700 p-4 sm:grid-cols-2">
            <label className="block">
              <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                {t("Email", "Email")}
              </span>
              <Input type="email" value={nuEmail} onChange={(e) => setNuEmail(e.target.value)} placeholder="persona@empresa.test" required />
            </label>
            <label className="block">
              <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                {t("Name", "Nombre")}
              </span>
              <Input value={nuName} onChange={(e) => setNuName(e.target.value)} placeholder={t("Optional", "Opcional")} />
            </label>
            <label className="block">
              <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                {t("Password", "Contraseña")}
              </span>
              <Input type="password" value={nuPass} onChange={(e) => setNuPass(e.target.value)} autoComplete="new-password" required />
            </label>
            <label className="block">
              <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                {t("Role", "Rol")}
              </span>
              <Select value={nuRole} onChange={(e) => setNuRole(e.target.value)}>
                <option value="admin">{t("Admin", "Administrador")}</option>
                <option value="operator">{t("Operator", "Operador")}</option>
                <option value="viewer">{t("Viewer", "Lector")}</option>
              </Select>
            </label>
            <div className="flex items-center justify-end gap-2 sm:col-span-2">
              <Button type="button" variant="quiet" onClick={() => setShowCreate(false)}>
                {t("Cancel", "Cancelar")}
              </Button>
              <Button type="submit" loading={busy === "create"}>
                {t("Create user", "Crear usuario")}
              </Button>
            </div>
          </form>
        ) : null}

        {error ? <ErrorBox message={error} /> : null}
        {notice ? (
          <div className="border border-signal/40 bg-signal/10 px-4 py-2 font-mono text-xs text-signal">{notice}</div>
        ) : null}

        {loading ? (
          <p className="border border-ink-700 px-3 py-4 text-center font-mono text-[10px] uppercase tracking-widest2 text-slate-600">
            {t("Loading…", "Cargando…")}
          </p>
        ) : (
          <div className="scroll-thin overflow-x-auto">
            <table className="w-full min-w-[760px] border-collapse text-left text-sm">
              <thead>
                <tr className="border-b border-ink-700 font-mono text-[9px] uppercase tracking-[0.16em] text-slate-500">
                  <th className="px-3 py-3 font-normal">{t("Email", "Email")}</th>
                  <th className="px-3 py-3 font-normal">{t("Name", "Nombre")}</th>
                  <th className="px-3 py-3 font-normal">{t("Role", "Rol")}</th>
                  <th className="px-3 py-3 font-normal">TOTP</th>
                  <th className="px-3 py-3 font-normal">{t("Status", "Estado")}</th>
                  <th className="px-3 py-3 font-normal">{t("Last login", "Último acceso")}</th>
                  <th className="px-3 py-3 text-right font-normal">{t("Actions", "Acciones")}</th>
                </tr>
              </thead>
              <tbody>
                {users.map((u) => {
                  const isMe = u.id === meId;
                  const busyRow = busy === u.id;
                  return (
                    <tr key={u.id} className={cx("border-b border-ink-800/80 transition hover:bg-white/[0.025]", busyRow && "opacity-50")}>
                      <td className="px-3 py-3">
                        <span className="text-slate-200">{u.email}</span>
                        {isMe ? <span className="ml-2 font-mono text-[9px] uppercase text-signal/80">{t("(you)", "(tú)")}</span> : null}
                      </td>
                      <td className="px-3 py-3 text-slate-400">{u.name}</td>
                      <td className="px-3 py-3">
                        {isMe ? (
                          <Badge tone="signal">{roleLabel(u.role)}</Badge>
                        ) : (
                          <Select
                            value={u.role}
                            onChange={(e) => patchUser(u, { role: e.target.value }, t("Role updated.", "Rol actualizado."))}
                            disabled={busyRow}
                            className="w-36 py-1 text-xs"
                          >
                            <option value="admin">{t("Admin", "Administrador")}</option>
                            <option value="operator">{t("Operator", "Operador")}</option>
                            <option value="viewer">{t("Viewer", "Lector")}</option>
                          </Select>
                        )}
                      </td>
                      <td className="px-3 py-3">
                        {u.totp_enabled ? <Badge tone="signal">TOTP</Badge> : <span className="text-slate-600">—</span>}
                      </td>
                      <td className="px-3 py-3">
                        {u.disabled ? (
                          <Badge tone="alert">{t("Disabled", "Deshabilitada")}</Badge>
                        ) : (
                          <Badge tone="signal">{t("Active", "Activa")}</Badge>
                        )}
                      </td>
                      <td className="whitespace-nowrap px-3 py-3 font-mono text-[10px] text-slate-500">
                        {u.last_login_at ? formatDateTime(u.last_login_at) : "—"}
                      </td>
                      <td className="whitespace-nowrap px-3 py-3 text-right">
                        <div className="inline-flex items-center gap-1">
                          <Button
                            variant="ghost"
                            size="sm"
                            disabled={busyRow || resetId === u.id}
                            onClick={() => {
                              setResetId(resetId === u.id ? null : u.id);
                              setResetPass("");
                            }}
                          >
                            {t("Password", "Contraseña")}
                          </Button>
                          {!isMe ? (
                            <>
                              <Button
                                variant="ghost"
                                size="sm"
                                disabled={busyRow}
                                onClick={() =>
                                  patchUser(
                                    u,
                                    { disabled: !u.disabled },
                                    u.disabled ? t("Account enabled.", "Cuenta habilitada.") : t("Account disabled.", "Cuenta deshabilitada."),
                                  )
                                }
                              >
                                {u.disabled ? t("Enable", "Habilitar") : t("Disable", "Deshabilitar")}
                              </Button>
                              <Button variant="danger" size="sm" disabled={busyRow} onClick={() => removeUser(u)}>
                                {t("Delete", "Eliminar")}
                              </Button>
                            </>
                          ) : null}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}

        {/* Reset de contraseña por fila: PATCH {password} — el servidor
            revoca las sesiones activas de esa cuenta. */}
        {users.map((u) =>
          resetId === u.id ? (
            <form
              key={`reset-${u.id}`}
              onSubmit={(e) => {
                e.preventDefault();
                patchUser(u, { password: resetPass }, t("Password reset. That account's sessions were revoked.", "Contraseña restablecida. Las sesiones de esa cuenta fueron revocadas."));
                setResetId(null);
                setResetPass("");
              }}
              className="flex flex-wrap items-end gap-3 border border-ink-700 p-4"
            >
              <span className="font-mono text-xs text-slate-300">{u.email}</span>
              <label className="block">
                <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                  {t("New password", "Nueva contraseña")}
                </span>
                <Input type="password" value={resetPass} onChange={(e) => setResetPass(e.target.value)} autoComplete="new-password" required autoFocus />
              </label>
              <Button type="submit" size="sm" variant="primary" loading={busy === u.id}>
                {t("Reset and revoke sessions", "Restablecer y revocar sesiones")}
              </Button>
              <Button type="button" variant="quiet" size="sm" onClick={() => setResetId(null)}>
                {t("Cancel", "Cancelar")}
              </Button>
            </form>
          ) : null,
        )}

        <p className="font-mono text-[10px] leading-relaxed text-slate-500">
          {t(
            "Each account can enable TOTP from its own session menu after signing in. The bootstrap token (BDR_ADMIN_TOKEN) keeps working as a recovery credential.",
            "Cada cuenta puede activar TOTP desde su propia sesión tras iniciar. El token de arranque (BDR_ADMIN_TOKEN) sigue funcionando como credencial de recuperación.",
          )}
        </p>
      </Card>
    </div>
  );
}
