"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { API_BASE } from "@/lib/api";
import { csrfHeader } from "@/lib/auth";
import { useT } from "@/lib/language-context";
import { Button, ErrorBox, Input } from "./ui";

interface SetupResponse {
  secret: string;
  otpauth_url: string;
  issuer: string;
  account: string;
}

interface EnableResponse {
  recovery_codes: string[];
}

// Alta OBLIGATORIA de TOTP en el primer login: el servidor marca la sesión
// con mfa_setup_required mientras la cuenta no tenga segundo factor. El
// flujo es setup (secreto) → verify (código) → códigos de recuperación
// (se muestran UNA vez) → entrar a la consola.
export function TotpOnboarding({ onDone }: { onDone: () => void }) {
  const t = useT();
  const [secret, setSecret] = useState("");
  const [otpauth, setOtpauth] = useState("");
  const [account, setAccount] = useState("");
  const [code, setCode] = useState("");
  const [recovery, setRecovery] = useState<string[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState<string | null>(null);
  const started = useRef(false);

  const start = useCallback(async () => {
    setBusy(true);
    setError(null);
    try {
      const res = await fetch(`${API_BASE}/api/v1/auth/totp/setup`, {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json", ...csrfHeader() },
        body: "{}",
      });
      if (!res.ok) {
        const txt = await res.text();
        throw new Error(txt.slice(0, 300) || `HTTP ${res.status}`);
      }
      const out = (await res.json()) as SetupResponse;
      setSecret(out.secret);
      setOtpauth(out.otpauth_url);
      setAccount(`${out.issuer} · ${out.account}`);
    } catch (err) {
      setError(err instanceof Error ? err.message : t("Could not start TOTP setup.", "No se pudo iniciar la configuración de TOTP."));
    } finally {
      setBusy(false);
    }
  }, [t]);

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    void start();
  }, [start]);

  async function copy(label: string, value: string) {
    try {
      await navigator.clipboard.writeText(value);
      setCopied(label);
      window.setTimeout(() => setCopied(null), 1600);
    } catch {
      setError(t("Copy failed: select the value manually.", "No se pudo copiar: selecciona el valor manualmente."));
    }
  }

  async function verify(e: React.FormEvent) {
    e.preventDefault();
    const value = code.trim();
    if (!value) {
      setError(t("Enter the 6-digit code.", "Introduce el código de 6 dígitos."));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const res = await fetch(`${API_BASE}/api/v1/auth/totp/enable`, {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json", ...csrfHeader() },
        body: JSON.stringify({ code: value }),
      });
      if (!res.ok) {
        const txt = await res.text();
        throw new Error(txt.slice(0, 300) || `HTTP ${res.status}`);
      }
      const out = (await res.json()) as EnableResponse;
      setRecovery(out.recovery_codes ?? []);
    } catch (err) {
      setError(err instanceof Error ? err.message : t("Code not valid; check your device clock.", "Código no válido; comprueba la hora del dispositivo."));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="relative z-10 flex min-h-screen items-center justify-center px-5 py-12">
      <div className="w-full max-w-lg">
        <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
          {t("01 / Account security", "01 / Seguridad de la cuenta")}
        </p>
        <h1 className="mt-2 font-display text-3xl uppercase tracking-wide text-slate-100">
          {t("Set up two-factor authentication", "Configura la verificación en dos pasos")}
        </h1>
        <p className="mt-3 text-sm leading-relaxed text-slate-400">
          {t(
            "This account needs a second factor before using the console. Scan the code with your authenticator app (or paste the setup URI), then confirm the 6-digit code.",
            "Esta cuenta necesita un segundo factor antes de usar la consola. Escanea el código con tu app de autenticación (o pega la URI de configuración) y confirma el código de 6 dígitos.",
          )}
        </p>

        {error ? <div className="mt-5"><ErrorBox message={error} /></div> : null}

        {recovery ? (
          <div className="panel cut mt-6 space-y-4 p-6">
            <p className="font-mono text-[10px] uppercase tracking-widest2 text-alert">
              {t("Save your recovery codes now — they are shown only once", "Guarda tus códigos de recuperación ahora — se muestran solo una vez")}
            </p>
            <pre className="scroll-thin overflow-x-auto border border-ink-600 bg-ink-950 p-4 font-mono text-[11px] leading-relaxed text-slate-200">
              {(recovery ?? []).join("\n")}
            </pre>
            <div className="flex items-center justify-between">
              <Button variant="secondary" size="sm" onClick={() => copy("codes", (recovery ?? []).join("\n"))}>
                {copied === "codes" ? t("Copied", "Copiado") : t("Copy codes", "Copiar códigos")}
              </Button>
              <Button variant="primary" onClick={onDone}>
                {t("Continue to console", "Continuar a la consola")}
              </Button>
            </div>
          </div>
        ) : (
          <div className="panel cut mt-6 space-y-5 p-6">
            <div>
              <p className="font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                {t("Secret (manual entry)", "Secreto (entrada manual)")} — {account}
              </p>
              <div className="mt-2 flex items-start gap-2">
                <code className="scroll-thin flex-1 overflow-x-auto border border-ink-600 bg-ink-950 px-3 py-2 font-mono text-xs text-signal">
                  {secret || "…"}
                </code>
                <Button size="sm" variant="ghost" onClick={() => copy("secret", secret)} disabled={!secret}>
                  {copied === "secret" ? t("Copied", "Copiado") : t("Copy", "Copiar")}
                </Button>
              </div>
              <div className="mt-2 flex items-start gap-2">
                <code className="scroll-thin flex-1 overflow-x-auto border border-ink-600 bg-ink-950 px-3 py-2 font-mono text-[10px] break-all text-slate-400">
                  {otpauth || "…"}
                </code>
                <Button size="sm" variant="ghost" onClick={() => copy("uri", otpauth)} disabled={!otpauth}>
                  {copied === "uri" ? t("Copied", "Copiado") : t("Copy URI", "Copiar URI")}
                </Button>
              </div>
            </div>

            <form onSubmit={verify} className="space-y-4">
              <label className="block">
                <span className="mb-1.5 block font-mono text-[10px] uppercase tracking-widest2 text-slate-500">
                  {t("6-digit code", "Código de 6 dígitos")}
                </span>
                <Input
                  type="text"
                  value={code}
                  onChange={(e) => setCode(e.target.value)}
                  placeholder="123456"
                  autoComplete="one-time-code"
                  className="font-mono tracking-[0.3em]"
                />
              </label>
              <Button type="submit" variant="primary" loading={busy} className="w-full">
                {t("Verify and enable", "Verificar y activar")}
              </Button>
            </form>

            <p className="font-mono text-[10px] leading-relaxed text-slate-500">
              {t(
                "Enabling generates 10 recovery codes. Store them: they are the only way in if you lose the authenticator.",
                "Al activar se generan 10 códigos de recuperación. Guárdalos: son la única vía de entrada si pierdes la app de autenticación.",
              )}
            </p>
          </div>
        )}
      </div>
    </div>
  );
}
