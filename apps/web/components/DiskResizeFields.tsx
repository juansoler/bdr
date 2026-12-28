"use client";

import { Field, Input, Select } from "@/components/ui";
import type { DiskResizeMode, DiskResizeSpec } from "@/lib/api";
import { useT } from "@/lib/language-context";

export interface DiskResizeValue {
  enabled: boolean;
  mode: DiskResizeMode;
  sizesGiB: Record<number, string>;
}

export interface DiskResizeDiskInfo {
  index: number;
  label?: string;
  origBytes?: number;
}

export const defaultDiskResizeValue: DiskResizeValue = {
  enabled: false,
  mode: "auto",
  sizesGiB: {},
};

export function buildDiskResizePayload(value: DiskResizeValue): {
  disk_resizes?: DiskResizeSpec[];
  disk_resize_mode?: DiskResizeMode;
} {
  if (!value.enabled) return {};
  const specs: DiskResizeSpec[] = [];
  for (const [idxStr, raw] of Object.entries(value.sizesGiB)) {
    const gib = Math.floor(Number(raw));
    if (Number.isFinite(gib) && gib > 0) {
      specs.push({ disk_index: Number(idxStr), size_gib: gib });
    }
  }
  if (specs.length === 0) return {};
  return {
    disk_resizes: specs,
    disk_resize_mode: value.mode,
  };
}

export function DiskResizeFields({
  value,
  onChange,
  disks,
  vmwareTarget,
}: {
  value: DiskResizeValue;
  onChange: (next: DiskResizeValue) => void;
  disks?: DiskResizeDiskInfo[];
  vmwareTarget?: boolean;
}) {
  const t = useT();
  const list: DiskResizeDiskInfo[] = disks && disks.length > 0 ? disks : [{ index: 0, label: t("Disk 0 (system)", "Disco 0 (sistema)") }];

  return (
    <div className="rounded-lg border border-line/70 bg-ink-900/40 p-3">
      <label className="flex cursor-pointer items-center gap-2 text-sm font-medium">
        <input
          type="checkbox"
          checked={value.enabled}
          onChange={(e) => onChange({ ...value, enabled: e.target.checked })}
          className="accent-signal"
        />
        <span>{t("Customize target disk size (shrink or expand)", "Modificar tamaño de disco destino (reducir o ampliar)")}</span>
      </label>

      {value.enabled && (
        <div className="mt-3 grid gap-3">
          <div className="grid gap-2">
            {list.map((d) => {
              const origGiB = d.origBytes ? Math.ceil(d.origBytes / (1 << 30)) : undefined;
              const raw = value.sizesGiB[d.index] ?? "";
              const num = Number(raw);
              let badge: string | null = null;
              let badgeClass = "text-slate-400";
              if (num > 0 && origGiB) {
                if (num < origGiB) {
                  badge = t("Shrink", "Reducir");
                  badgeClass = "text-amber-300";
                } else if (num > origGiB) {
                  badge = t("Expand", "Ampliar");
                  badgeClass = "text-emerald-300";
                } else {
                  badge = t("Original", "Original");
                }
              }
              const baseLabel = d.label || `${t("Disk", "Disco")} ${d.index}`;
              const labelText = [
                baseLabel,
                origGiB ? `(${t("orig", "orig")}: ${origGiB} GiB)` : "",
                badge ? `[${badge}]` : "",
              ].filter(Boolean).join(" ");
              return (
                <Field
                  key={d.index}
                  label={labelText}
                >
                  <div className="flex items-center gap-2">
                    <Input
                      type="number"
                      min={1}
                      step={1}
                      value={raw}
                      placeholder={origGiB ? String(origGiB) : "250"}
                      onChange={(e) =>
                        onChange({
                          ...value,
                          sizesGiB: { ...value.sizesGiB, [d.index]: e.target.value },
                        })
                      }
                    />
                    <span className="text-xs opacity-70">GiB</span>
                    {badge ? <span className={`text-xs font-mono ${badgeClass}`}>{badge}</span> : null}
                  </div>
                </Field>
              );
            })}
          </div>

          <Field label={t("Partition strategy", "Estrategia de particiones")}>
            <Select
              value={value.mode}
              onChange={(e) => onChange({ ...value, mode: e.target.value as DiskResizeMode })}
            >
              <option value="auto">{t("Auto adapt — expand main / shrink proportionally (recommended)", "Adaptar automáticamente (recomendado)")}</option>
              <option value="expand-last">{t("Expand last resizable partition", "Expandir la última partición redimensionable")}</option>
              <option value="proportional">{t("Proportional resize across partitions", "Redimensionado proporcional entre particiones")}</option>
              <option value="keep">{t("Keep original partition sizes (leave free space)", "Mantener tamaños originales (dejar espacio libre)")}</option>
            </Select>
          </Field>

          <p className="text-xs opacity-70">
            {t(
              "Supports NTFS, ext2/3/4, XFS and btrfs. Encrypted or layered volumes (BitLocker, LUKS, LVM, ZFS, MDRAID) cannot be shrunk automatically.",
              "Soporta NTFS, ext2/3/4, XFS y btrfs. Volúmenes cifrados o por capas (BitLocker, LUKS, LVM, ZFS, MDRAID) no se pueden reducir automáticamente.",
            )}
            {vmwareTarget
              ? " " + t(
                  "Shrinking disks on VMware requires a Linux agent with temporary staging space.",
                  "Reducir discos en VMware requiere un agente Linux con espacio temporal suficiente.",
                )
              : ""}
          </p>
        </div>
      )}
    </div>
  );
}
