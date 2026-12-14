"use client";

import { useEffect, useState } from "react";
import { API_BASE, api, type RescueISOInfo } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import { useT } from "@/lib/language-context";
import { Modal } from "./Modal";
import { Badge, Button, ErrorBox } from "./ui";

export async function copyTextSafe(value: string): Promise<boolean> {
  try {
    if (typeof navigator !== "undefined" && navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(value);
      return true;
    }
    const ta = document.createElement("textarea");
    ta.value = value;
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand("copy");
    document.body.removeChild(ta);
    return ok;
  } catch {
    return false;
  }
}

export function RescueMediaPanel({
  token,
  compact = false,
}: {
  token: string;
  compact?: boolean;
}) {
  const t = useT();
  const [info, setInfo] = useState<RescueISOInfo | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    let cancelled = false;
    api<RescueISOInfo>("/api/v1/admin/rescue-iso/info", token)
      .then((res) => {
        if (!cancelled) {
          setInfo(res);
          setError(null);
        }
      })
      .catch((err) => {
        if (!cancelled) {
          setError(err instanceof Error ? err.message : t("Could not query the rescue ISO.", "No se pudo consultar la ISO de rescate."));
        }
      });
    return () => {
      cancelled = true;
    };
    // Sin t en dependencias: re-fetch innecesario de la info de la ISO al
    // cambiar de idioma (solo afecta al mensaje de error).
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [token]);

  const downloadHref = `${API_BASE}${info?.download_url || "/api/v1/download/rescue-iso/amd64"}`;

  async function handleCopySHA() {
    if (!info?.sha256) return;
    if (await copyTextSafe(info.sha256)) {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 2000);
    }
  }

  return (
    <div className="space-y-4">
      {error ? <ErrorBox message={error} /> : null}

      <div className="flex flex-wrap items-center justify-between gap-4 border border-ink-700 bg-ink-900/60 p-4">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-2">
            <span className="font-mono text-xs text-slate-200">
              {info?.filename || "bdr-rescue-amd64.iso"}
            </span>
            <Badge tone="ice">BIOS + UEFI · x86_64</Badge>
            {info ? (
              <Badge tone={info.source === "local" ? "signal" : "neutral"}>
                {info.source === "local"
                  ? t("Served on LAN (--downloads-dir)", "Servida en la LAN (--downloads-dir)")
                  : `GitHub Release v${info.version}`}
              </Badge>
            ) : null}
          </div>
          <p className="text-xs text-slate-400">
            {t("Lightweight live environment (~230 MB) that automatically starts the", "Entorno live ligero (~230 MB) que arranca automáticamente")}{" "}
            <code className="text-signal">bdr-agent rescue</code>{" "}
            {t("assistant on screen. Works for any Windows or Linux machine, with a panel code or in autonomous Break-Glass mode (no server).", "en pantalla. Sirve para cualquier máquina Windows o Linux, con un código del panel o en modo Break-Glass autónomo (sin servidor).")}
          </p>
          {info?.size_bytes ? (
            <p className="font-mono text-[10px] text-slate-500">
              {t("Size:", "Tamaño:")} {formatBytes(info.size_bytes)}
            </p>
          ) : null}
          {info?.sha256 ? (
            <div className="flex flex-wrap items-center gap-2 pt-1 font-mono text-[10px] text-slate-500">
              <span className="break-all">SHA-256: {info.sha256}</span>
              <button
                type="button"
                onClick={handleCopySHA}
                className="border border-ink-600 px-1.5 py-0.5 text-[9px] uppercase tracking-widest2 text-slate-300 hover:border-signal hover:text-signal"
              >
                {copied ? t("Copied", "Copiado") : t("Copy hash", "Copiar hash")}
              </button>
            </div>
          ) : null}
        </div>

        <a
          href={downloadHref}
          className="inline-flex shrink-0 items-center gap-2 border border-signal bg-signal/15 px-4 py-2.5 font-mono text-xs uppercase tracking-widest2 text-signal transition hover:bg-signal hover:text-ink-950"
        >
          {t("↓ Download rescue ISO", "↓ Descargar ISO de rescate")}
        </a>
      </div>

      {!compact ? (
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="border border-ink-700 p-3.5 text-xs leading-relaxed text-slate-400">
            <p className="mb-1.5 font-mono text-[10px] uppercase tracking-widest2 text-slate-200">
              {t("1. Physical machine (USB drive)", "1. Máquina física (memoria USB)")}
            </p>
            {t("Write the ISO to a USB drive of 1 GB or more with", "Graba la ISO en una memoria USB de 1 GB o más con")}{" "}
            <strong className="text-slate-200">Balena Etcher</strong>,{" "}
            <strong className="text-slate-200">Ventoy</strong>,{" "}
            <strong className="text-slate-200">Rufus</strong>
            {t(" (DD mode) or on Linux/macOS with:", " (modo DD) o en Linux/macOS con:")}
            <pre className="mt-2 overflow-x-auto border border-ink-800 bg-ink-950 p-2 font-mono text-[10px] text-slate-300">
              sudo dd if=bdr-rescue-amd64.iso of=/dev/sdX bs=4M status=progress oflag=sync
            </pre>
          </div>
          <div className="border border-ink-700 p-3.5 text-xs leading-relaxed text-slate-400">
            <p className="mb-1.5 font-mono text-[10px] uppercase tracking-widest2 text-slate-200">
              2. Remote server or VM (Virtual Console)
            </p>
            <p className="mb-1.5 font-mono text-[10px] uppercase tracking-widest2 text-slate-200">
              {t("2. Remote server or VM (Virtual Console)", "2. Servidor remoto o VM (consola virtual)")}
            </p>
            {t("Mount", "Monta")} <code className="text-slate-200">bdr-rescue-amd64.iso</code>
            {t(" directly as virtual CD/DVD in", " directamente como CD/DVD virtual en")}{" "}
            <strong className="text-slate-200">{t("iDRAC, iLO, IPMI, Proxmox VE, VMware or Hyper-V", "iDRAC, iLO, IPMI, Proxmox VE, VMware o Hyper-V")}</strong>{" "}
            {t("and boot the machine from that media. For isolated networks without Internet, copy the ISO to", "y arranca la máquina desde ese medio. Para redes aisladas sin Internet, copia la ISO a")}{" "}
            <code className="text-slate-200">/opt/bdr/agents/bdr-rescue-amd64.iso</code>{" "}
            {t("on the BDR server.", "en el servidor BDR.")}
          </div>
        </div>
      ) : null}
    </div>
  );
}

export function RescueMediaModal({
  token,
  onClose,
}: {
  token: string;
  onClose: () => void;
}) {
  const t = useT();
  return (
    <Modal
      kicker={t("Bare-metal recovery · RF-18", "Recuperación de máquina física · RF-18")}
      title={t("BDR Rescue boot media (ISO)", "Medio de arranque de rescate BDR (ISO)")}
      onClose={onClose}
      wide
    >
      <div className="mt-6 space-y-5">
        <RescueMediaPanel token={token} />
        <div className="flex items-center justify-end border-t border-ink-700 pt-4">
          <Button variant="secondary" onClick={onClose}>
            {t("Close", "Cerrar")}
          </Button>
        </div>
      </div>
    </Modal>
  );
}
