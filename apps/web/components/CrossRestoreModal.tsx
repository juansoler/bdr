"use client";

// Asistente unificado de restauración cross-hipervisor (fase C3): desde un
// punto de restauración (VMware, VM de Proxmox o imagen física) crea una VM
// NUEVA en el hipervisor destino. Siempre mode=new; LXC no participa. El
// asistente pregunta controladora/bus de disco, storage/datastore y muestra
// las advertencias de compatibilidad antes de lanzar; el servidor valida de
// nuevo y devuelve las suyas en la respuesta.
import { useCallback, useEffect, useMemo, useState } from "react";
import { Modal } from "@/components/Modal";
import { DiskResizeFields, buildDiskResizePayload, defaultDiskResizeValue, type DiskResizeValue } from "@/components/DiskResizeFields";
import { Button, Field, Input, Select, cx } from "@/components/ui";
import { ApiError, api, type RestorePoint, type RestoreCrossRequest, type RestoreCrossResponse, type VMwareInstanceList, type VMwareInventorySnapshot, type PVEInstanceSummary, type PVEStorageList } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useT } from "@/lib/language-context";

type SourceProvider = "vmware" | "pve" | "physical";

export function sourceProviderOf(rp: RestorePoint): SourceProvider | null {
  if (rp.kind === "vmware") return "vmware";
  if (rp.kind === "vm") return "pve";
  if (rp.kind === "image") return "physical";
  return null;
}

const fmtGiB = (b?: number) => {
  if (!b) return "—";
  if (b < 1 << 30) return `${(b / (1 << 20)).toFixed(0)} MB`;
  return `${(b / (1 << 30)).toFixed(b < 10 << 30 ? 1 : 0)} GiB`;
};

export function CrossRestoreModal({
  token,
  rp,
  onClose,
  onQueued,
}: {
  token: string;
  rp: RestorePoint;
  onClose: () => void;
  onQueued?: (msg: string) => void;
}) {
  const t = useT();
  const source = sourceProviderOf(rp);
  const [targetType, setTargetType] = useState<"vmware" | "pve" | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [warnings, setWarnings] = useState<string[]>([]);

  // Destinos disponibles.
  const [vmwareInstances, setVMwareInstances] = useState<{ id: string; name: string }[]>([]);
  const [pveInstances, setPveInstances] = useState<PVEInstanceSummary[]>([]);
  const [vmwareId, setVMwareId] = useState("");
  const [pveId, setPveId] = useState("");

  // Inventario VMware del destino (datastores y redes).
  const [datastores, setDatastores] = useState<{ moref_id: string; name: string; free_bytes?: number }[]>([]);
  const [networks, setNetworks] = useState<string[]>([]);

  // Storage PVE del nodo.
  const [storages, setStorages] = useState<{ storage: string; avail: number; type: string }[]>([]);

  // Campos comunes.
  const [name, setName] = useState("");
  const [connectNICs, setConnectNICs] = useState(false);
  const [verify, setVerify] = useState(false);
  const [start, setStart] = useState(false);
  const [diskResize, setDiskResize] = useState<DiskResizeValue>(defaultDiskResizeValue);

  // → VMware.
  const [datastore, setDatastore] = useState("");
  const [network, setNetwork] = useState("VM Network");
  const [controller, setController] = useState<"lsilogicsas" | "pvscsi" | "sata">("lsilogicsas");
  const [tpm, setTpm] = useState(false);
  const [cores, setCores] = useState("");
  const [memory, setMemory] = useState("");

  // → Proxmox.
  const [storage, setStorage] = useState("");
  const [bus, setBus] = useState<"sata" | "scsi" | "virtio">("sata");
  const [bridge, setBridge] = useState("vmbr0");
  const [netModel, setNetModel] = useState<"e1000" | "virtio">("e1000");
  const [firmware, setFirmware] = useState<"uefi" | "bios">("uefi");
  const [secureBoot, setSecureBoot] = useState(false);


  const loadInstances = useCallback(async () => {    setError(null);
    try {
      const [vmw, pve] = await Promise.all([
        api<VMwareInstanceList>("/api/v1/admin/vmware/instances", token).catch(() => ({ items: [] })),
        api<{ items: PVEInstanceSummary[] }>("/api/v1/admin/proxmox/instances", token).catch(() => ({ items: [] })),
      ]);
      setVMwareInstances((vmw.items ?? []).map((i) => ({ id: i.id, name: i.name })));
      setPveInstances(pve.items ?? []);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : t("Could not load destinations.", "No se pudieron cargar los destinos."));
    }
  }, [token, t]);

  useEffect(() => {
    loadInstances();
  }, [loadInstances]);

  // Nombre sugerido: el del punto + sufijo del destino.
  useEffect(() => {
    if (name) return;
    const base = rp.vmware?.name || rp.source_path?.split("/").pop() || rp.id.slice(0, 8);
    setName(targetType === "pve" ? `${base}-pve` : `${base}-vmw`);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [targetType]);

  // Carga del inventario/storage al elegir instancia destino.
  useEffect(() => {
    if (targetType !== "vmware" || !vmwareId) {
      setDatastores([]);
      setNetworks([]);
      return;
    }
    setBusy("inv");
    api<VMwareInventorySnapshot | null>(`/api/v1/admin/vmware/instances/${vmwareId}/inventory`, token)
      .then((snap) => {
        const raw = snap?.Data;
        const data: { datastores?: { moref_id: string; name: string; free_bytes?: number; accessible?: boolean }[]; networks?: { name?: string }[] } =
          typeof raw === "string" ? JSON.parse(raw) : (raw ?? {});
        setDatastores((data.datastores ?? []).filter((d) => d.accessible !== false));
        setNetworks((data.networks ?? []).map((n) => n.name ?? "").filter(Boolean));
      })
      .catch(() => {
        setError(t("No inventory for the destination instance: refresh it from the VMware page and come back, or type the datastore manually.", "Sin inventario de la instancia destino: refréscalo desde la página VMware y vuelve, o escribe el datastore a mano."));
      })
      .finally(() => setBusy(null));
  }, [targetType, vmwareId, token, t]);

  useEffect(() => {
    if (targetType !== "pve" || !pveId) {
      setStorages([]);
      return;
    }
    setBusy("stg");
    api<PVEStorageList>(`/api/v1/admin/proxmox/instances/${pveId}/storage`, token)
      .then((list) => {
        setStorages((list.items ?? []).filter((s) => s.content.includes("images") || s.content.includes("rootdir")));
      })
      .catch(() => {
        setError(t("Could not load the Proxmox storages: type the storage manually.", "No se pudieron cargar los storages de Proxmox: escribe el storage a mano."));
      })
      .finally(() => setBusy(null));
  }, [targetType, pveId, token, t]);

  const submit = async () => {
    if (!targetType) return;
    setBusy("submit");
    setError(null);
    try {
      const req: RestoreCrossRequest = {
        restore_point_id: rp.id,
        target_type: targetType,
        target_instance_id: targetType === "vmware" ? vmwareId : pveId,
        target_name: name.trim() || undefined,
        connect_nics_on_boot: connectNICs,
        verify: verify,
        start_after_restore: start,
        ...buildDiskResizePayload(diskResize),
      };
      if (targetType === "vmware") {
        req.target_datastore = datastore.trim();
        req.disk_controller = controller;
        req.firmware = firmware;
        req.network = network.trim() || undefined;
        req.cores = Number(cores) || undefined;
        req.memory_mib = Number(memory) || undefined;
        req.tpm = tpm || undefined;
      } else {
        req.target_storage = storage.trim();
        req.disk_bus = bus;
        req.net_bridge = bridge.trim() || undefined;
        req.net_model = netModel;
        req.firmware = firmware;
        req.secure_boot = secureBoot || undefined;
      }
      const res = await api<RestoreCrossResponse>("/api/v1/admin/restore/cross", token, {
        method: "POST",
        body: JSON.stringify(req),
      });
      const extra = res.warnings?.length ? `\n${res.warnings.map((w) => `⚠ ${w}`).join("\n")}` : "";
      onQueued?.(t("Cross restore queued.", "Restauración cruzada en cola.") + extra);
      onClose();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : t("The cross restore could not be launched.", "No se pudo lanzar la restauración cruzada."));
    } finally {
      setBusy(null);
    }
  };

  // Advertencias estáticas del cliente (el servidor devuelve las suyas
  // también, calculadas con las opciones finales).
  const clientWarnings = useMemo(() => {
    const out: string[] = [];
    const srcVMware = source === "vmware";
    if (targetType === "pve" && (bus === "scsi" || bus === "virtio")) {
      out.push(t(
        "Windows may not boot without VirtIO drivers on SCSI/VirtIO: choose SATA if unsure.",
        "Windows puede no arrancar sin drivers VirtIO en SCSI/VirtIO: si no estás seguro, elige SATA.",
      ));
    }
    if (targetType === "vmware" && controller === "pvscsi") {
      out.push(t(
        "Paravirtual controller may not boot Windows without VMware Tools drivers: LSI Logic SAS is the safe option.",
        "La controladora Paravirtual puede no arrancar Windows sin drivers de VMware Tools: LSI Logic SAS es la opción segura.",
      ));
    }
    if (tpm) {
      out.push(t(
        "The vTPM is created EMPTY: BitLocker may ask for the recovery key (TPM state does not migrate).",
        "El vTPM se crea VACÍO: BitLocker puede pedir la clave de recuperación (el estado del TPM no migra).",
      ));
    }
    if (targetType === "pve" && (firmware === "uefi" || (srcVMware && rp.vmware?.backup_type === undefined))) {
      out.push(t(
        "A fresh efidisk0 (UEFI NVRAM) is created: on first boot pick the boot device in the OVMF menu if it does not boot directly.",
        "Se crea un efidisk0 nuevo (NVRAM UEFI): en el primer arranque elige el dispositivo en el menú de OVMF si no arranca directo.",
      ));
    }
    out.push(t(
      "NICs are created disconnected with new MACs to avoid IP conflicts with the original machine.",
      "Las NICs se crean desconectadas con MACs nuevas para evitar conflictos de IP con la máquina original.",
    ));
    return out;
  }, [targetType, bus, controller, tpm, firmware, source, rp, t]);

  if (source === null) {
    return (
      <Modal kicker={t("Restore", "Restaurar")} title={rp.id.slice(0, 8)} onClose={onClose}>
        <p className="text-sm opacity-80">
          {t("This restore point cannot be restored cross-hypervisor.", "Este punto de restauración no admite restauración cruzada.")}
        </p>
      </Modal>
    );
  }

  const sourceLabel = source === "vmware" ? "VMware" : source === "pve" ? "Proxmox" : t("physical machine", "máquina física");

  return (
    <Modal kicker={t("Cross restore", "Restauración cruzada")} title={rp.id.slice(0, 8)} onClose={onClose} wide>
      <div className="grid gap-4">
        <p className="text-sm opacity-80">
          {t("Source", "Origen")}: <strong>{sourceLabel}</strong>
          {rp.vmware?.name ? ` (${rp.vmware.name})` : ""} · {rp.snapshot_id}
        </p>

        {/* Paso 1: destino */}
        {!targetType && (
          <div className="grid gap-2 sm:grid-cols-2">
            <button
              onClick={() => { setTargetType("vmware"); setController("lsilogicsas"); setFirmware("uefi"); }}
              className={cx("rounded-lg border border-line px-4 py-3 text-left transition hover:border-signal/60")}
            >
              <div className="font-medium">VMware ESXi / vCenter</div>
              <div className="text-xs opacity-70">{t("Create a new VM via the vSphere API", "Crea una VM nueva vía la API de vSphere")}</div>
            </button>
            <button
              onClick={() => { setTargetType("pve"); setBus("sata"); setNetModel("e1000"); }}
              className={cx("rounded-lg border border-line px-4 py-3 text-left transition hover:border-signal/60")}
            >
              <div className="font-medium">Proxmox VE</div>
              <div className="text-xs opacity-70">{t("Restore through the PVE node agent", "Restaura vía el agente del nodo PVE")}</div>
            </button>
          </div>
        )}

        {targetType === "vmware" && (
          <div className="grid gap-3">
            <Field label={t("Destination instance", "Instancia destino")}>
              <Select value={vmwareId} onChange={(e) => setVMwareId(e.target.value)}>
                <option value="">{t("— select —", "— elige —")}</option>
                {vmwareInstances.map((i) => <option key={i.id} value={i.id}>{i.name}</option>)}
              </Select>
            </Field>
            {vmwareId && (
              <>
                <Field label={t("VM name", "Nombre de la VM")}>
                  <Input value={name} onChange={(e) => setName(e.target.value)} />
                </Field>
                <Field label={t("Datastore (required)", "Datastore (obligatorio)")} hint={
                  datastores.length
                    ? t("From the destination inventory", "Del inventario del destino")
                    : t("Type it manually (no inventory cached)", "Escríbelo a mano (sin inventario en caché)")
                }>
                  {datastores.length ? (
                    <Select value={datastore} onChange={(e) => setDatastore(e.target.value)}>
                      <option value="">{t("— select —", "— elige —")}</option>
                      {datastores.map((d) => (
                        <option key={d.moref_id} value={d.moref_id}>
                          {d.name} · {fmtGiB(d.free_bytes)} {t("free", "libres")}
                        </option>
                      ))}
                    </Select>
                  ) : (
                    <Input value={datastore} onChange={(e) => setDatastore(e.target.value)} placeholder="datastore" />
                  )}
                </Field>
                <Field label={t("Disk controller", "Controladora de disco")} hint={t(
                  "LSI Logic SAS boots anything; pvscsi is faster but Windows may need drivers",
                  "LSI Logic SAS arranca siempre; pvscsi es más rápida pero Windows puede necesitar drivers",
                )}>
                  <Select value={controller} onChange={(e) => setController(e.target.value as typeof controller)}>
                    <option value="lsilogicsas">LSI Logic SAS ({t("safe", "segura")})</option>
                    <option value="pvscsi">Paravirtual / pvscsi ({t("fast", "rápida")})</option>
                    <option value="sata">SATA ({t("universal", "universal")})</option>
                  </Select>
                </Field>
                <Field label={t("Network", "Red")}>
                  {networks.length ? (
                    <Select value={network} onChange={(e) => setNetwork(e.target.value)}>
                      {networks.map((n) => <option key={n} value={n}>{n}</option>)}
                    </Select>
                  ) : (
                    <Input value={network} onChange={(e) => setNetwork(e.target.value)} placeholder="VM Network" />
                  )}
                </Field>
                <div className="grid grid-cols-2 gap-2">
                  <Field label={t("vCPUs (optional)", "vCPUs (opcional)")}>
                    <Input value={cores} onChange={(e) => setCores(e.target.value)} inputMode="numeric" placeholder="4" />
                  </Field>
                  <Field label={t("Memory MiB (optional)", "Memoria MiB (opcional)")}>
                    <Input value={memory} onChange={(e) => setMemory(e.target.value)} inputMode="numeric" placeholder="4096" />
                  </Field>
                </div>
                <Field label={t("Firmware", "Firmware")} hint={t(
                  "UEFI for modern VMs and required for vTPM; choose BIOS only if the original VM booted with BIOS",
                  "UEFI para VMs modernas y obligatorio para vTPM; elige BIOS solo si la VM original arrancaba con BIOS",
                )}>
                  <Select
                    value={firmware}
                    onChange={(e) => {
                      const next = e.target.value as typeof firmware;
                      setFirmware(next);
                      // El vTPM exige EFI: si se pide TPM con BIOS, se sube a UEFI.
                      if (next === "bios") setTpm(false);
                      if (next === "uefi" && tpm) setTpm(true);
                    }}
                  >
                    <option value="uefi">UEFI {tpm ? "(vTPM)" : ""}</option>
                    <option value="bios">BIOS (SeaBIOS-like)</option>
                  </Select>
                </Field>
                <label className="flex items-start gap-2 text-sm">
                  <input
                    type="checkbox"
                    checked={tpm}
                    disabled={firmware === "bios"}
                    onChange={(e) => {
                      setTpm(e.target.checked);
                      if (e.target.checked) setFirmware("uefi");
                    }}
                    className="mt-1"
                  />
                  <span>{t("Add vTPM 2.0 device (requires EFI + host TPM; the TPM state does not migrate)", "Añadir dispositivo vTPM 2.0 (exige EFI y TPM en el host; el estado del TPM no migra)")}</span>
                </label>
              </>
            )}
          </div>
        )}

        {targetType === "pve" && (
          <div className="grid gap-3">
            <Field label={t("PVE instance (node with agent)", "Instancia PVE (nodo con agente)")}>
              <Select value={pveId} onChange={(e) => setPveId(e.target.value)}>
                <option value="">{t("— select —", "— elige —")}</option>
                {pveInstances.map((i) => <option key={i.instance_id} value={i.instance_id}>{i.name}</option>)}
              </Select>
            </Field>
            {pveId && (
              <>
                <Field label={t("VM name", "Nombre de la VM")}>
                  <Input value={name} onChange={(e) => setName(e.target.value)} />
                </Field>
                <Field label={t("Storage / volume (required)", "Storage / volumen (obligatorio)")} hint={
                  storages.length
                    ? t("From the PVE node", "Del nodo PVE")
                    : t("Type it manually (p. ej. local-lvm)", "Escríbelo a mano (p. ej. local-lvm)")
                }>
                  {storages.length ? (
                    <Select value={storage} onChange={(e) => setStorage(e.target.value)}>
                      <option value="">{t("— select —", "— elige —")}</option>
                      {storages.map((s) => (
                        <option key={s.storage} value={s.storage}>
                          {s.storage} ({s.type}) · {fmtGiB(s.avail)} {t("free", "libres")}
                        </option>
                      ))}
                    </Select>
                  ) : (
                    <Input value={storage} onChange={(e) => setStorage(e.target.value)} placeholder="local-lvm" />
                  )}
                </Field>
                <Field label={t("Disk bus", "Bus de disco")} hint={t(
                  "SATA boots Windows without extra drivers; SCSI/VirtIO are faster for Linux",
                  "SATA arranca Windows sin drivers extra; SCSI/VirtIO son más rápidos para Linux",
                )}>
                  <Select value={bus} onChange={(e) => setBus(e.target.value as typeof bus)}>
                    <option value="sata">SATA ({t("safe for Windows", "segura para Windows")})</option>
                    <option value="scsi">SCSI virtio-scsi ({t("recommended for Linux", "recomendado para Linux")})</option>
                    <option value="virtio">VirtIO Block ({t("Linux only", "solo Linux")})</option>
                  </Select>
                </Field>
                <Field label={t("Firmware", "Firmware")}>
                  <Select value={firmware} onChange={(e) => setFirmware(e.target.value as typeof firmware)}>
                    <option value="uefi">UEFI (OVMF)</option>
                    <option value="bios">BIOS (SeaBIOS)</option>
                  </Select>
                </Field>
                {firmware === "uefi" && (
                  <label className="flex items-center gap-2 text-sm">
                    <input type="checkbox" checked={secureBoot} onChange={(e) => setSecureBoot(e.target.checked)} />
                    {t("Secure Boot (pre-enrolled keys)", "Secure Boot (claves pre-cargadas)")}
                  </label>
                )}
                <div className="grid grid-cols-2 gap-2">
                  <Field label={t("Network bridge", "Bridge de red")}>
                    <Input value={bridge} onChange={(e) => setBridge(e.target.value)} placeholder="vmbr0" />
                  </Field>
                  <Field label={t("NIC model", "Modelo de NIC")}>
                    <Select value={netModel} onChange={(e) => setNetModel(e.target.value as typeof netModel)}>
                      <option value="e1000">e1000 ({t("safe for Windows", "segura para Windows")})</option>
                      <option value="virtio">virtio ({t("fast", "rápida")})</option>
                    </Select>
                  </Field>
                </div>
              </>
            )}
          </div>
        )}

        {targetType && (
          <>
            <DiskResizeFields
              value={diskResize}
              onChange={setDiskResize}
              disks={rp.size_bytes ? [{ index: 0, label: t("Disk 0 (system)", "Disco 0 (sistema)"), origBytes: rp.size_bytes }] : undefined}
              vmwareTarget={targetType === "vmware"}
            />

            <div className="grid grid-cols-3 gap-2">
              <label className="flex items-start gap-2 text-sm">
                <input type="checkbox" checked={connectNICs} onChange={(e) => setConnectNICs(e.target.checked)} className="mt-1" />
                <span>{t("Connect NICs on boot", "Conectar NICs al arrancar")}</span>
              </label>
              <label className="flex items-start gap-2 text-sm">
                <input type="checkbox" checked={verify} onChange={(e) => setVerify(e.target.checked)} className="mt-1" />
                <span>{t("Verify after restore", "Verificar tras restaurar")}</span>
              </label>
              <label className="flex items-start gap-2 text-sm">
                <input type="checkbox" checked={start} onChange={(e) => setStart(e.target.checked)} className="mt-1" />
                <span>{t("Power on when done", "Encender al terminar")}</span>
              </label>
            </div>

            {(clientWarnings.length || warnings.length) > 0 && (
              <div className="rounded-lg border border-alert/40 bg-alert/5 px-4 py-3 text-xs">
                <p className="font-mono uppercase tracking-widest2 text-alert">{t("Compatibility warnings", "Advertencias de compatibilidad")}</p>
                <ul className="mt-2 list-disc space-y-1 pl-4">
                  {clientWarnings.map((w, i) => <li key={`c${i}`}>{w}</li>)}
                  {warnings.map((w, i) => <li key={`s${i}`}>{w}</li>)}
                </ul>
              </div>
            )}

            {error && <p className="text-sm text-danger">{error}</p>}

            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={onClose}>{t("Cancel", "Cancelar")}</Button>
              <Button
                onClick={submit}
                loading={busy === "submit"}
                disabled={busy !== null || (targetType === "vmware" ? (!vmwareId || !datastore.trim()) : (!pveId || !storage.trim()))}
              >
                {t("Restore to", "Restaurar en")} {targetType === "vmware" ? "VMware" : "Proxmox"}
              </Button>
            </div>
          </>
        )}
      </div>
    </Modal>
  );
}
