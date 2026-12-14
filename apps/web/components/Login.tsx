"use client";

import { useEffect, useState } from "react";
import { api, API_BASE, type AgentList, publicHealth } from "@/lib/api";
import { CSRF_STORAGE_KEY, csrfHeader } from "@/lib/auth";
import { useT } from "@/lib/language-context";
import { Button, ErrorBox, inputClass } from "./ui";

type HealthState =
  | { state: "checking" }
  | { state: "online"; version: string }
  | { state: "offline" };

type LoginError = { en: string; es: string } | { raw: string };

// MeResponse alineada con contracts.MeResponse (server).
interface MeResponse {
  user: { email: string; totp_enabled: boolean };
  session: { mfa_passed: boolean; mfa_setup_required?: boolean };
  csrf_token?: string;
}

export function Login({
  onSignIn,
  onCookieSignIn,
}: {
  onSignIn: (token: string) => void;
  /** totpSetupRequired: la cuenta aún no tiene TOTP → el panel fuerza su alta. */
  onCookieSignIn: (csrf: string, totpSetupRequired: boolean) => void;
}) {
  const t = useT();
  const [mode, setMode] = useState<"token" | "account">("token");
  const [token, setToken] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [mfaRequired, setMfaRequired] = useState(false);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<LoginError | null>(null);
  const [health, setHealth] = useState<HealthState>({ state: "checking" });

  useEffect(() => {
    let alive = true;
    publicHealth().then((h) => {
      if (!alive) return;
      setHealth(h ? { state: "online", version: h.version } : { state: "offline" });
    });
    return () => {
      alive = false;
    };
  }, []);

  async function submit(e: React.FormEvent) {
    e.preventDefault();
    const value = token.trim();
    if (!value) {
      setError({ en: "Enter the administration token.", es: "Introduce el token de administración." });
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await api<AgentList>("/api/v1/admin/agents", value);
      onSignIn(value);
    } catch (err) {
      setError(
        err instanceof Error
          ? { raw: err.message }
          : { en: "Could not validate the token.", es: "No se pudo validar el token." },
      );
    } finally {
      setBusy(false);
    }
  }

  // Login por cuenta: POST /auth/login crea la sesión (cookie HttpOnly) y
  // devuelve el CSRF. Si el usuario tiene TOTP, la sesión arranca sin MFA
  // pasado (permisos vacíos) y hay que completar POST /auth/mfa.
  async function submitAccount(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const res = await fetch(`${API_BASE}/api/v1/auth/login`, {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ email: email.trim(), password }),
      });
      if (!res.ok) {
        const txt = await res.text();
        throw new Error(txt.slice(0, 300) || `HTTP ${res.status}`);
      }
      const me = (await res.json()) as MeResponse;
      // El paso OTP SOLO aplica a cuentas que YA tienen TOTP configurado
      // (toda sesión nace con mfa_passed=false, incluso sin segundo
      // factor: bloquear aquí encerraba a los usuarios nuevos).
      if (me.user.totp_enabled && !me.session?.mfa_passed) {
        // El POST /auth/mfa exige el CSRF de la sesión recién creada:
        // hay que persistirlo ANTES del segundo factor (el logout limpia
        // esta clave; sin esto, el segundo login moría en E_CSRF).
        window.sessionStorage.setItem(CSRF_STORAGE_KEY, me.csrf_token ?? "");
        setMfaRequired(true);
        return;
      }
      // Sin TOTP configurado: el panel fuerza su alta en el primer login
      // (mfa_setup_required lo señala el servidor).
      onCookieSignIn(me.csrf_token ?? "", me.session?.mfa_setup_required === true);
    } catch (err) {
      setError(
        err instanceof Error
          ? { raw: err.message }
          : { en: "Could not sign in.", es: "No se pudo iniciar sesión." },
      );
    } finally {
      setBusy(false);
    }
  }

  // Segundo factor: código TOTP de la app o código de recuperación
  // (formato BDR-XXXX-XXXX-XXXX) en el mismo campo.
  async function submitMFA(e: React.FormEvent) {
    e.preventDefault();
    const value = code.trim();
    if (!value) {
      setError({ en: "Enter the verification code.", es: "Introduce el código de verificación." });
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const body = value.toUpperCase().startsWith("BDR-")
        ? { recovery_code: value }
        : { code: value };
      const res = await fetch(`${API_BASE}/api/v1/auth/mfa`, {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json", ...csrfHeader() },
        body: JSON.stringify(body),
      });
      if (!res.ok) {
        const txt = await res.text();
        throw new Error(txt.slice(0, 300) || `HTTP ${res.status}`);
      }
      const me = (await res.json()) as MeResponse;
      onCookieSignIn(me.csrf_token ?? "", false);
    } catch (err) {
      setError(
        err instanceof Error
          ? { raw: err.message }
          : { en: "Could not verify the code.", es: "No se pudo verificar el código." },
      );
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="relative z-10 grid min-h-screen lg:grid-cols-[1.15fr_0.85fr]">
      <section className="relative hidden overflow-hidden border-r border-ink-700 lg:flex lg:flex-col lg:justify-between lg:p-12">
        <div className="grid-fade absolute inset-0 opacity-60" />
        <div className="absolute -right-24 top-1/3 h-[420px] w-[420px] rounded-full border border-signal/10" />
        <div className="absolute -right-10 top-1/2 h-[220px] w-[220px] rounded-full border border-signal/20" />

        <div className="relative">
          <div className="flex items-center gap-3 font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
            <span className="h-2 w-2 bg-signal" />
            {t("Continuity console", "Consola de continuidad")}
          </div>
          <h1 className="mt-10 max-w-xl font-display text-7xl font-semibold uppercase leading-[0.86] tracking-wide text-slate-100">
            {t("Protect.", "Protege.")}
            <br />
            {t("Verify.", "Verifica.")}
            <br />
            <span className="text-signal">{t("Recover.", "Recupera.")}</span>
          </h1>
          <p className="mt-8 max-w-md text-sm leading-relaxed text-slate-400">
            {t(
              "A control plane for backups, immutable repositories and machine restoration in Proxmox. No orphaned agents, no ambiguous states.",
              "Un plano de control para copias de seguridad, repositorios inmutables y restauración de equipos en Proxmox. Sin agentes huérfanos, sin estados ambiguos.",
            )}
          </p>
        </div>

        <div className="relative flex items-end justify-between gap-6 border-t border-ink-700 pt-6">
          <div className="font-mono text-[10px] uppercase leading-relaxed tracking-[0.18em] text-slate-600">
            {t("BDR // CONTROL PLANE", "BDR // PLANO DE CONTROL")}
            <br />
            {health.state === "checking"
              ? t("checking API…", "comprobando API…")
              : health.state === "online"
                ? `API ${health.version} · ${t("online", "en línea")}`
                : t("API unavailable", "API no disponible")}
          </div>
          <div className="rail-text font-mono text-[9px] uppercase tracking-[0.35em] text-slate-700">
            {t("PROTECT · RECOVER · VERIFY", "PROTEGE · RECUPERA · VERIFICA")}
          </div>
        </div>
      </section>

      <section className="flex items-center justify-center px-5 py-12 sm:px-10">
        <div className="w-full max-w-md">
          <div className="mb-10 lg:hidden">
            <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal">
              {t("BDR // Control Plane", "BDR // Plano de control")}
            </p>
            <h1 className="mt-2 font-display text-5xl uppercase leading-none text-slate-100">
              {t("Console", "Consola")}
            </h1>
          </div>

          <div className="panel cut p-7">
            <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
              {t("01 / Authentication", "01 / Autenticación")}
            </p>
            <h2 className="mt-2 font-display text-3xl uppercase tracking-wide text-slate-100">
              {mfaRequired
                ? t("Two-factor verification", "Verificación en dos pasos")
                : mode === "account"
                  ? t("Sign in", "Iniciar sesión")
                  : t("Administrative access", "Acceso administrativo")}
            </h2>

            {mfaRequired ? (
              <>
                <p className="mt-3 text-sm leading-relaxed text-slate-400">
                  {t(
                    "Enter the 6-digit code from your authenticator app. A recovery code (BDR-…) also works.",
                    "Introduce el código de 6 dígitos de tu app de autenticación. También vale un código de recuperación (BDR-…).",
                  )}
                </p>
                <form onSubmit={submitMFA} className="mt-7 space-y-4">
                  <label className="block">
                    <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                      {t("Verification code", "Código de verificación")}
                    </span>
                    <input
                      type="text"
                      value={code}
                      onChange={(e) => setCode(e.target.value)}
                      placeholder="123456"
                      autoComplete="one-time-code"
                      autoFocus
                      spellCheck={false}
                      className={`${inputClass} font-mono tracking-[0.3em]`}
                    />
                  </label>
                  {error ? (
                    <ErrorBox message={"raw" in error ? error.raw : t(error.en, error.es)} />
                  ) : null}
                  <Button type="submit" loading={busy} className="w-full">
                    {t("Verify", "Verificar")}
                  </Button>
                </form>
              </>
            ) : (
              <>
                {/* Selector de método: cuenta de usuario (cookie + TOTP
                    opcional) o bearer de administración. */}
                <div className="mt-5 grid grid-cols-2 gap-2">
                  <Button
                    type="button"
                    variant={mode === "account" ? "primary" : "ghost"}
                    onClick={() => { setMode("account"); setError(null); }}
                  >
                    {t("User account", "Cuenta de usuario")}
                  </Button>
                  <Button
                    type="button"
                    variant={mode === "token" ? "primary" : "ghost"}
                    onClick={() => { setMode("token"); setError(null); }}
                  >
                    {t("Admin token", "Token de administración")}
                  </Button>
                </div>

                {mode === "account" ? (
                  <form onSubmit={submitAccount} className="mt-6 space-y-4">
                    <label className="block">
                      <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                        Email
                      </span>
                      <input
                        type="email"
                        value={email}
                        onChange={(e) => setEmail(e.target.value)}
                        placeholder="admin@empresa.test"
                        autoComplete="username"
                        autoFocus
                        spellCheck={false}
                        className={inputClass}
                      />
                    </label>
                    <label className="block">
                      <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                        {t("Password", "Contraseña")}
                      </span>
                      <input
                        type="password"
                        value={password}
                        onChange={(e) => setPassword(e.target.value)}
                        placeholder="••••••••••••••••"
                        autoComplete="current-password"
                        className={inputClass}
                      />
                    </label>
                    {error ? (
                      <ErrorBox message={"raw" in error ? error.raw : t(error.en, error.es)} />
                    ) : null}
                    <Button type="submit" loading={busy} className="w-full">
                      {t("Sign in", "Iniciar sesión")}
                    </Button>
                    <p className="font-mono text-[10px] leading-relaxed text-slate-500">
                      {t(
                        "Session cookie (HttpOnly) + CSRF. Create accounts in Settings → Users.",
                        "Cookie de sesión (HttpOnly) + CSRF. Crea cuentas en Ajustes → Usuarios.",
                      )}
                    </p>
                  </form>
                ) : (
                  <>
                    <p className="mt-3 text-sm leading-relaxed text-slate-400">
                      {t("Enter the value of", "Introduce el valor de")}{" "}
                      <code className="font-mono text-xs text-ice">BDR_ADMIN_TOKEN</code>{" "}
                      {t(
                        "from the server. It is saved only in this tab.",
                        "del servidor. Solo se guarda en esta pestaña.",
                      )}
                    </p>
                    <form onSubmit={submit} className="mt-7 space-y-4">
                      <label className="block">
                        <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                          {t("Admin token", "Token de administración")}
                        </span>
                        <input
                          type="password"
                          value={token}
                          onChange={(e) => setToken(e.target.value)}
                          placeholder="••••••••••••••••"
                          autoComplete="off"
                          spellCheck={false}
                          className={inputClass}
                        />
                      </label>
                      {error ? (
                        <ErrorBox message={"raw" in error ? error.raw : t(error.en, error.es)} />
                      ) : null}
                      <Button type="submit" loading={busy} className="w-full">
                        {t("Enter console", "Entrar en la consola")}
                      </Button>
                    </form>
                  </>
                )}
              </>
            )}

            <div className="mt-7 border-t border-ink-700 pt-5 font-mono text-[10px] leading-relaxed tracking-wide text-slate-500">
              <p className="text-slate-400">
                {mode === "account" && !mfaRequired
                  ? t("HttpOnly cookie session · audited.", "Sesión con cookie HttpOnly · auditada.")
                  : t("Local session, no cookies.", "Sesión local, sin cookies.")}
              </p>
            </div>
          </div>

          <p className="mt-6 text-center font-mono text-[9px] uppercase tracking-[0.24em] text-slate-600">
            {t("Access restricted · all actions audited", "Acceso restringido · todas las acciones auditadas")}
          </p>
        </div>
      </section>
    </div>
  );
}
