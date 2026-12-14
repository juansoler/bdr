"use client";

import { useEffect, useState } from "react";
import { api, type Agent, type ReconnectToken } from "@/lib/api";
import { formatDateTime } from "@/lib/format";
import { useT } from "@/lib/language-context";
import { Button, ErrorBox } from "./ui";

// ReconnectModal genera un token de reconexión para un agente existente y
// muestra el one-liner que lo reenlaza SIN crear un equipo nuevo: conserva
// su identidad, grupos, planes e historial. El token dura 15 minutos y es
// de un solo uso.
export function ReconnectModal({
  token,
  agent,
  onClose,
  onReconnected,
}: {
  token: string;
  agent: Agent;
  onClose: () => void;
  onReconnected: () => void;
}) {
  const t = useT();
  const [created, setCreated] = useState<ReconnectToken | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState<string | null>(null);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  useEffect(() => {
    let alive = true;
    api<ReconnectToken>(`/api/v1/admin/agents/${agent.id}/reconnect-token`, token, {
      method: "POST",
      body: "{}",
    })
      .then((out) => {
        if (alive) setCreated(out);
      })
      .catch((err) => {
        if (alive) setError(err instanceof Error ? err.message : t("Could not generate the reconnect token.", "No se pudo generar el token de reconexión."));
      });
    return () => {
      alive = false;
    };
    // Sin t en dependencias: regeneraría el token de reconexión en cada
    // cambio de idioma; el caso de uso de t es solo el mensaje de error.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agent.id, token]);

  async function copy(label: string, value: string) {
    try {
      if (navigator.clipboard && window.isSecureContext) {
        await navigator.clipboard.writeText(value);
      } else {
        const ta = document.createElement("textarea");
        ta.value = value;
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.select();
        const ok = document.execCommand("copy");
        document.body.removeChild(ta);
        if (!ok) throw new Error("execCommand failed");
      }
      setCopied(label);
      window.setTimeout(() => setCopied(null), 1600);
    } catch {
      setError(t("The browser did not allow copying. Select the text manually.", "El navegador no permitió copiar. Selecciona el texto manualmente."));
    }
  }

  // Comando manual de respaldo si el SO/arquitectura no tienen instalador.
  // Mismo origen (window.location.origin): el :8080 fijo rompía detrás de
  // Caddy/HTTPS y en puertos no estándar.
  const manualCommand = created
    ? agent.os_family === "windows"
      ? `bdr-agent.exe enroll --server ${window.location.origin} --token ${created.token} --data-dir C:\\ProgramData\\BDR`
      : `sudo bdr-agent enroll --server ${window.location.origin} --token ${created.token} --data-dir /var/lib/bdr-agent`
    : "";

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-ink-950/80 px-4 py-8 backdrop-blur-sm"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        role="dialog"
        aria-modal="true"
        aria-labelledby="reconnect-title"
        className="panel cut scroll-thin max-h-[90vh] w-full max-w-2xl overflow-y-auto p-6 sm:p-8"
      >
        <div className="flex items-start justify-between gap-4">
          <div>
            <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
              {t("Agent offline", "Agente sin conexión")}
            </p>
            <h2
              id="reconnect-title"
              className="mt-1 font-display text-3xl uppercase tracking-wide text-slate-100"
            >
              {t("Reconnect agent", "Reconectar equipo")}
            </h2>
          </div>
          <Button variant="ghost" size="sm" onClick={onClose} aria-label={t("Close", "Cerrar")}>
            {t("Close", "Cerrar")}
          </Button>
        </div>

        <div className="mt-5 space-y-5">
          <p className="text-sm leading-relaxed text-slate-400">
            {t("This machine keeps its identity: groups, plans and history are untouched; only its credentials are rotated.", "Esta máquina conserva su identidad: grupos, planes e historial quedan intactos; solo se rotan sus credenciales.")}
            {t(" Run the command on the machine", " Ejecuta el comando en la máquina")}
            {agent.os_family === "windows" ? t(" (PowerShell as Administrator)", " (PowerShell como administrador)") : t(" (with sudo)", " (con sudo)")}
            {t(" and it will reappear connected under the same name.", " y volverá a aparecer conectada con el mismo nombre.")}
          </p>

          {error ? <ErrorBox message={error} /> : null}

          {!created && !error ? (
            <p className="border border-ink-700 px-3 py-4 text-center font-mono text-[10px] uppercase tracking-widest2 text-slate-600">
              {t("Generating token…", "Generando token…")}
            </p>
          ) : null}

          {created ? (
            <div className="border border-signal/30 bg-signal/5 p-4">
              <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal">
                {t("Reconnect token", "Token de reconexión")} — {agent.hostname}
              </p>
              <p className="mt-2 text-sm text-slate-300">
                {t("Single use; expires on", "De un solo uso; expira el")}{" "}
                {formatDateTime(created.expires_at)}.
              </p>
              {created.one_liner ? (
                <div className="mt-3 flex items-start gap-2">
                  <code className="scroll-thin flex-1 overflow-x-auto border border-ink-600 bg-ink-950 px-3 py-2 font-mono text-xs text-signal">
                    {created.one_liner}
                  </code>
                  <Button size="sm" variant="ghost" onClick={() => copy("oneliner", created.one_liner ?? "")}>
                    {copied === "oneliner" ? t("Copied", "Copiado") : t("Copy", "Copiar")}
                  </Button>
                </div>
              ) : (
                <div className="mt-3">
                  <p className="mb-2 font-mono text-[10px] uppercase tracking-widest2 text-alert">
                    {t("No installer for", "No hay instalador para")} {created.os}/{created.arch}{t(" — use the token manually:", " — usa el token manualmente:")}
                  </p>
                  <pre className="scroll-thin overflow-x-auto border border-ink-600 bg-ink-950 p-3 font-mono text-[11px] text-slate-300">
                    {manualCommand}
                  </pre>
                  <div className="mt-2 flex items-start gap-2">
                    <code className="scroll-thin flex-1 overflow-x-auto border border-ink-600 bg-ink-950 px-3 py-2 font-mono text-xs text-signal">
                      {created.token}
                    </code>
                    <Button size="sm" variant="ghost" onClick={() => copy("token", created.token)}>
                      {copied === "token" ? t("Copied", "Copiado") : t("Copy", "Copiar")}
                    </Button>
                  </div>
                </div>
              )}
              <p className="mt-3 font-mono text-[10px] text-slate-500">
                {t(
                  "If the agent is still installed but disconnected (e.g. DNS), this command recovers it. If the machine was reinstalled from scratch, it also works: it does not duplicate the agent.",
                  "Si el agente sigue instalado pero sin conexión (p. ej. por DNS), este comando lo recupera. Si la máquina se reinstaló desde cero, también funciona: no duplica el equipo.",
                )}
              </p>
            </div>
          ) : null}

          <div className="flex items-center justify-end gap-2 border-t border-ink-700 pt-5">
            <Button variant="quiet" onClick={onClose}>
              {t("Close", "Cerrar")}
            </Button>
            {created ? (
              <Button
                variant="secondary"
                onClick={() => {
                  onReconnected();
                  onClose();
                }}
              >
                {t("Done, back to details", "Listo, volver al detalle")}
              </Button>
            ) : null}
          </div>
        </div>
      </div>
    </div>
  );
}
