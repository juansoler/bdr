"use client";

import { useEffect, useRef, useState } from "react";
import { useAuth, csrfHeader } from "@/lib/auth";
import { API_BASE } from "@/lib/api";
import { useT } from "@/lib/language-context";
import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { WebLinksAddon } from "@xterm/addon-web-links";
import "@xterm/xterm/css/xterm.css";

type ConsoleStatus = "connecting" | "open" | "error";

// Terminal remota: crea una sesión en el servidor, conecta el WebSocket del
// stream y renderiza xterm.js. El contenedor se monta SIEMPRE (los estados
// de espera y error son overlays): si el div no estuviera en el DOM, el
// efecto no podría inicializar xterm y la sesión nunca se abriría.
export function TerminalConsole({ agentId }: { agentId: string }) {
  const { token } = useAuth();
  const t = useT();
  const containerRef = useRef<HTMLDivElement | null>(null);
  const wsRef = useRef<WebSocket | null>(null);
  const [status, setStatus] = useState<ConsoleStatus>("connecting");
  const [errorMsg, setErrorMsg] = useState("");

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    let disposed = false;
    let ws: WebSocket | null = null;

    const term = new Terminal({
      fontFamily: "'SF Mono', 'Menlo', 'Consolas', 'monospace'",
      fontSize: 12,
      lineHeight: 1.3,
      cursorBlink: true,
      convertEol: false,
      scrollback: 2000,
      theme: {
        background: "#282a36",
        foreground: "#c5c8c6",
        cursor: "#c5c8c6",
        selectionBackground: "#44475a",
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.loadAddon(new WebLinksAddon());
    term.open(el);
    fit.fit();

    const dataSub = term.onData((data) => {
      // Entrada del operador: bytes crudos en frame binario.
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(new TextEncoder().encode(data));
      }
    });

    const sendResize = () => {
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(
          JSON.stringify({ type: "resize", payload: { cols: term.cols, rows: term.rows } }),
        );
      }
    };
    const onWinResize = () => {
      fit.fit();
      sendResize();
    };
    window.addEventListener("resize", onWinResize);

    const abort = new AbortController();
    let currentStatus: ConsoleStatus = "connecting";

    async function openSession() {
      try {
        // API_BASE: en desarrollo el panel corre en :3000 contra la API en
        // :8080 — un fetch relativo /api/... nunca llegaría al servidor.
        const headers: Record<string, string> = {
          "Content-Type": "application/json",
          ...csrfHeader(),
        };
        if (token) headers.Authorization = `Bearer ${token}`;
        const resp = await fetch(`${API_BASE}/api/v1/admin/agents/${agentId}/terminal/sessions`, {
          method: "POST",
          headers,
          credentials: "include",
          body: "{}",
          signal: abort.signal,
        });
        if (!resp.ok) {
          const txt = await resp.text();
          throw new Error(`HTTP ${resp.status} — ${txt.slice(0, 300)}`);
        }
        const data = (await resp.json()) as {
          session_id: string;
          stream_url?: string;
          stream_ticket?: string;
        };
        if (disposed) return;

        // El servidor puede devolver la URL absoluta (ws://…) o relativa.
        // Los WebSockets no pueden enviar la cabecera Authorization: la
        // credencial viaja como ?ticket=… (secreto entregado al crear la sesión).
        const httpBase = API_BASE || window.location.origin;
        const raw =
          data.stream_url ||
          `/api/v1/admin/terminal/sessions/${data.session_id}/stream`;
        const wsURL = (raw.startsWith("ws")
          ? raw
          : `${httpBase.replace(/^http/, "ws")}${raw}`) +
          (data.stream_ticket ? `?ticket=${encodeURIComponent(data.stream_ticket)}` : "");

        ws = new WebSocket(wsURL);
        ws.binaryType = "arraybuffer";
        wsRef.current = ws;

        ws.onopen = () => {
          // Ajusta el tamaño inicial de la PTY al del panel.
          sendResize();
        };

        ws.onmessage = (ev) => {
          if (disposed) return;
          if (ev.data instanceof ArrayBuffer) {
            term.write(new Uint8Array(ev.data));
            if (currentStatus !== "open") {
              currentStatus = "open";
              setStatus("open");
            }
            return;
          }
          if (typeof ev.data !== "string") return;
          try {
            const msg = JSON.parse(ev.data) as {
              type: string;
              payload?: { code?: number; reason?: string; message?: string };
            };
            switch (msg.type) {
              case "open": // sesión lista (PTY abierta en el agente)
                currentStatus = "open";
                setStatus("open");
                term.focus();
                break;
              case "exit":
                currentStatus = "error";
                setStatus("error");
                setErrorMsg(t(`The shell exited (code ${msg.payload?.code ?? "?"}).`, `El shell terminó (código ${msg.payload?.code ?? "?"}).`));
                break;
              case "closed":
                currentStatus = "error";
                setStatus("error");
                setErrorMsg(
                  msg.payload?.reason
                    ? t(`Session closed: ${msg.payload.reason}`, `Sesión cerrada: ${msg.payload.reason}`)
                    : t("Session closed.", "Sesión cerrada."),
                );
                break;
              case "error":
                currentStatus = "error";
                setStatus("error");
                setErrorMsg(`${t("Error", "Error")}: ${msg.payload?.message ?? t("unknown", "desconocido")}`);
                break;
            }
          } catch {
            // Mensaje de control no JSON: ignorar.
          }
        };

        ws.onerror = () => {
          if (disposed || currentStatus === "error") return;
          currentStatus = "error";
          setStatus("error");
          setErrorMsg(t("WebSocket connection error with the server.", "Error de conexión WebSocket con el servidor."));
        };

        ws.onclose = () => {
          if (disposed) return;
          if (currentStatus !== "error") {
            currentStatus = "open";
            setStatus("open");
          }
          term.write(`\r\n\u001b[38;5;245m— ${t("connection closed", "conexión cerrada")} —\u001b[0m\r\n`);
        };
      } catch (e) {
        if (disposed || (e instanceof DOMException && e.name === "AbortError")) return;
        currentStatus = "error";
        setStatus("error");
        setErrorMsg(e instanceof Error ? e.message : t("Unknown error", "Error desconocido"));
      }
    }

    openSession();

    return () => {
      disposed = true;
      abort.abort();
      window.removeEventListener("resize", onWinResize);
      dataSub.dispose();
      ws?.close();
      term.dispose();
      wsRef.current = null;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agentId, token]);

  return (
    <div className="relative h-[600px] w-full border border-ink-700 bg-[#282a36]">
      {/* Contenedor SIEMPRE montado: xterm necesita el elemento en el DOM. */}
      <div ref={containerRef} className="h-full w-full p-1" />

      {status === "connecting" ? (
        <div className="absolute inset-0 flex items-center justify-center bg-[#282a36]">
          <span className="h-8 w-8 animate-spin border border-signal border-t-transparent" />
          <span className="ml-4 font-mono text-sm text-slate-300">
            {t("Connecting remote console…", "Conectando a la consola remota…")}
          </span>
        </div>
      ) : null}

      {status === "error" ? (
        <div className="absolute inset-0 flex flex-col items-center justify-center gap-2 bg-[#282a36]/95 px-6 text-center">
          <p className="font-mono text-xs uppercase tracking-widest2 text-signal">
            {t("The console is not available", "La consola no está disponible")}
          </p>
          <p className="max-w-md break-all text-sm text-slate-300">{errorMsg}</p>
          <p className="max-w-md text-xs text-slate-500">
            {t(
              "Check that the machine is online and that the agent has the version with a terminal channel (≥ 0.12.2).",
              "Comprueba que la máquina esté en línea y que el agente tenga la versión con canal de terminal (≥ 0.12.2).",
            )}
          </p>
        </div>
      ) : null}
    </div>
  );
}