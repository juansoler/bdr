"use client";

import { useEffect, useState } from "react";
import { API_BASE, api, type RescueISOInfo } from "@/lib/api";
import { formatBytes } from "@/lib/format";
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
          setError(err instanceof Error ? err.message : "Could not query the rescue ISO.");
        }
      });
    return () => {
      cancelled = true;
    };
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
                  ? "Served on LAN (--downloads-dir)"
                  : `GitHub Release v${info.version}`}
              </Badge>
            ) : null}
          </div>
          <p className="text-xs text-slate-400">
            Lightweight live environment (~230 MB) that automatically starts the{" "}
            <code className="text-signal">bdr-agent rescue</code> assistant on screen. Works for any
            Windows or Linux machine, with a panel code or in autonomous Break-Glass mode (no server).
          </p>
          {info?.size_bytes ? (
            <p className="font-mono text-[10px] text-slate-500">
              Size: {formatBytes(info.size_bytes)}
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
                {copied ? "Copied" : "Copy hash"}
              </button>
            </div>
          ) : null}
        </div>

        <a
          href={downloadHref}
          className="inline-flex shrink-0 items-center gap-2 border border-signal bg-signal/15 px-4 py-2.5 font-mono text-xs uppercase tracking-widest2 text-signal transition hover:bg-signal hover:text-ink-950"
        >
          ↓ Download rescue ISO
        </a>
      </div>

      {!compact ? (
        <div className="grid gap-3 sm:grid-cols-2">
          <div className="border border-ink-700 p-3.5 text-xs leading-relaxed text-slate-400">
            <p className="mb-1.5 font-mono text-[10px] uppercase tracking-widest2 text-slate-200">
              1. Physical machine (USB drive)
            </p>
            Write the ISO to a USB drive of 1 GB or more with{" "}
            <strong className="text-slate-200">Balena Etcher</strong>,{" "}
            <strong className="text-slate-200">Ventoy</strong>,{" "}
            <strong className="text-slate-200">Rufus</strong> (DD mode) or on Linux/macOS with:
            <pre className="mt-2 overflow-x-auto border border-ink-800 bg-ink-950 p-2 font-mono text-[10px] text-slate-300">
              sudo dd if=bdr-rescue-amd64.iso of=/dev/sdX bs=4M status=progress oflag=sync
            </pre>
          </div>
          <div className="border border-ink-700 p-3.5 text-xs leading-relaxed text-slate-400">
            <p className="mb-1.5 font-mono text-[10px] uppercase tracking-widest2 text-slate-200">
              2. Remote server or VM (Virtual Console)
            </p>
            Mount <code className="text-slate-200">bdr-rescue-amd64.iso</code> directly as
            virtual CD/DVD in <strong className="text-slate-200">iDRAC, iLO, IPMI, Proxmox VE, VMware o Hyper-V</strong>{" "}
            and boot the machine from that media. For isolated networks without Internet, copy the ISO to{" "}
            <code className="text-slate-200">/opt/bdr/agents/bdr-rescue-amd64.iso</code> on the BDR server.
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
  return (
    <Modal
      kicker="Bare-metal recovery · RF-18"
      title="BDR Rescue boot media (ISO)"
      onClose={onClose}
      wide
    >
      <div className="mt-6 space-y-5">
        <RescueMediaPanel token={token} />
        <div className="flex items-center justify-end border-t border-ink-700 pt-4">
          <Button variant="secondary" onClick={onClose}>
            Close
          </Button>
        </div>
      </div>
    </Modal>
  );
}
