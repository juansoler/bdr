"use client";

import { useCallback, useEffect, useState } from "react";
import { Button, ErrorBox, Field, Input, cx } from "@/components/ui";
import { ApiError, api, type StorageTargetView } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { useT } from "@/lib/language-context";

type TargetKind = "s3" | "filesystem";

export default function StoragePage() {
  const { token } = useAuth();
  const tr = useT();
  const [targets, setTargets] = useState<StorageTargetView[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [showAdd, setShowAdd] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);

  const [kind, setKind] = useState<TargetKind>("s3");
  const [name, setName] = useState("");
  const [path, setPath] = useState("");
  const [smbUser, setSmbUser] = useState("");
  const [smbPassword, setSmbPassword] = useState("");
  const [smbDomain, setSmbDomain] = useState("");
  const [endpoint, setEndpoint] = useState("");
  const [bucket, setBucket] = useState("");
  const [prefix, setPrefix] = useState("");
  const [region, setRegion] = useState("");
  const [accessKey, setAccessKey] = useState("");
  const [secretKey, setSecretKey] = useState("");
  const [noTLS, setNoTLS] = useState(false);
  const [objectLock, setObjectLock] = useState(false);
  const [retentionDays, setRetentionDays] = useState(7);
  const [syncInterval, setSyncInterval] = useState(60);
  const [repoPassword, setRepoPassword] = useState("");
  const [revealed, setRevealed] = useState<{ name: string; password: string } | null>(null);

  const isFS = kind === "filesystem";
  const isSMBPath = (p: string) => p.trim().startsWith("//") || p.trim().toLowerCase().startsWith("smb://");
  const isSMB = isFS && isSMBPath(path);

  const load = useCallback(async () => {
    if (!token) return;
    setLoading(true);
    setError(null);
    try {
      const out = await api<{ items: StorageTargetView[] }>(
        "/api/v1/admin/storage/targets", token);
      setTargets(out.items);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not load.", "No se pudo cargar."));
    } finally {
      setLoading(false);
    }
  }, [token, tr]);

  useEffect(() => { load(); }, [load]);

  async function create(e: React.FormEvent) {
    e.preventDefault();
    setBusy("create");
    setError(null);
    if (isFS && !path.startsWith("/")) {
      if (!isSMB) {
        setError(tr("The path must be absolute (e.g. /mnt/backups) or an SMB share (//server/share).", "La ruta debe ser absoluta (p. ej. /mnt/backups) o un recurso SMB (//server/share)."));
        setBusy(null);
        return;
      }
      if (!/^\/\/[^/]+\/.+/.test(path.trim().replace(/^smb:\/\//, ""))) {
        setError(tr("The SMB path must include the share (e.g. //server/share).", "La ruta SMB debe incluir el recurso compartido (p. ej. //server/share)."));
        setBusy(null);
        return;
      }
    }
    const body = JSON.stringify(
      isFS
        ? {
            name, kind, path, prefix: prefix || undefined,
            smb_user: isSMB ? smbUser || undefined : undefined,
            smb_domain: isSMB && smbDomain ? smbDomain : undefined,
            smb_password: isSMB && smbPassword ? smbPassword : undefined,
            repo_password: repoPassword || undefined,
            sync_interval_minutes: syncInterval, enabled: true,
          }
        : {
            name, kind, endpoint, bucket, prefix: prefix || undefined,
            region: region || undefined,
            access_key: accessKey, secret_key: secretKey, no_tls: noTLS,
            object_lock: objectLock, retention_days: retentionDays,
            repo_password: repoPassword || undefined,
            sync_interval_minutes: syncInterval, enabled: true,
          },
    );
    try {
      await api(
        editingId
          ? `/api/v1/admin/storage/targets/${editingId}`
          : "/api/v1/admin/storage/targets",
        token,
        { method: editingId ? "PUT" : "POST", body },
      );
      setShowAdd(false);
      setEditingId(null);
      reset();
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not save the target.", "No se pudo guardar el destino."));
    } finally {
      setBusy(null);
    }
  }

  function startEdit(t: StorageTargetView) {
    setEditingId(t.id);
    setShowAdd(true);
    setError(null);
    setKind(t.kind ?? "s3");
    setName(t.name);
    setPath(t.path ?? "");
    setSmbUser(t.smb_user ?? "");
    setSmbDomain(t.smb_domain ?? "");
    setSmbPassword(""); // empty = keep the current encrypted SMB password
    setEndpoint(t.endpoint ?? "");
    setBucket(t.bucket ?? "");
    setPrefix(t.prefix ?? "");
    setRegion(t.region ?? "");
    setAccessKey(t.access_key ?? "");
    setSecretKey(""); // empty = keep the current encrypted secret
    setNoTLS(t.no_tls);
    setObjectLock(t.object_lock);
    setRetentionDays(t.retention_days);
    setSyncInterval(t.sync_interval_minutes);
  }

  async function revealRepoPassword(t: StorageTargetView) {
    setBusy(t.id);
    setError(null);
    try {
      const out = await api<{ repo_password: string }>(
        `/api/v1/admin/storage/targets/${t.id}/repo-password`,
        token,
      );
      setRevealed({ name: t.name, password: out.repo_password });
      try {
        await navigator.clipboard.writeText(out.repo_password);
      } catch {
        // no clipboard permission: the password stays visible in the notice
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : tr("Could not reveal the repo password.", "No se pudo revelar la contraseña del repositorio."));
    } finally {
      setBusy(null);
    }
  }

  async function verify(id: string) {
    setBusy(id);
    setError(null);
    try {
      await api(`/api/v1/admin/storage/targets/${id}/verify`, token, { method: "POST" });
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Verification failed.", "La verificación falló."));
    } finally {
      setBusy(null);
    }
  }

  async function sync(id: string) {
    setBusy(id);
    setError(null);
    try {
      await api(`/api/v1/admin/storage/targets/${id}/sync`, token, { method: "POST" });
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Replication failed.", "La replicación falló."));
    } finally {
      setBusy(null);
    }
  }

  async function remove(id: string) {
    setBusy(id);
    try {
      await api(`/api/v1/admin/storage/targets/${id}`, token, { method: "DELETE" });
      await load();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : tr("Could not delete.", "No se pudo eliminar."));
    } finally {
      setBusy(null);
    }
  }

  function reset() {
    setKind("s3");
    setName(""); setPath(""); setSmbUser(""); setSmbPassword(""); setSmbDomain("");
    setEndpoint(""); setBucket(""); setPrefix(""); setRegion(""); setAccessKey(""); setSecretKey("");
    setRepoPassword(""); // empty = keep/generate the repo password
    setNoTLS(false);
    setObjectLock(false);
    setRetentionDays(7);
    setSyncInterval(60);
  }

  function handleEndpointChange(val: string) {
    setEndpoint(val);
    if (!region) {
      const match = val.match(/(?:^|\/\/)(?:[^/.]+\.)?([a-z0-9-]+)\.your-objectstorage\.com/i);
      if (match && match[1]) {
        setRegion(match[1].toLowerCase());
      }
    }
  }

  return (
    <div className="mx-auto max-w-6xl px-6 py-8">
      <div className="flex items-start justify-between gap-4">
        <div>
          <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
            {tr("Replication 3-2-1", "Replicación 3-2-1")}
          </p>
          <h1 className="mt-1 font-display text-4xl uppercase tracking-wide text-slate-100">
            {tr("Storage", "Almacenamiento")}
          </h1>
          <p className="mt-2 max-w-2xl text-sm text-slate-400">
            {tr(
              "Targets for replication and backups: S3-compatible buckets with optional Object Lock or physical paths (local disk, mounted NAS). The path must be accessible from the control server and from the agents that use it.",
              "Destinos para replicación y copias de seguridad: buckets compatibles con S3 con Object Lock opcional o rutas físicas (disco local, NAS montado). La ruta debe ser accesible desde el servidor de control y desde los equipos que la usan.",
            )}
          </p>
        </div>
        <Button onClick={() => { setShowAdd((v) => !v); setEditingId(null); reset(); }}>
          {showAdd ? tr("Close", "Cerrar") : tr("Add target", "Añadir destino")}
        </Button>
      </div>

      {showAdd ? (
        <form onSubmit={create} className="panel mt-6 space-y-4 p-5">
          <p className="font-mono text-[10px] uppercase tracking-widest2 text-signal/80">
            {editingId ? tr("Edit target", "Editar destino") : tr("New target", "Nuevo destino")}
          </p>
          <Field label={tr("Target type", "Tipo de destino")}>
            <div className="flex gap-2">
              {([
                { id: "s3", label: tr("S3-compatible", "Compatible S3"), desc: "MinIO, AWS, Wasabi…" },
                { id: "filesystem", label: tr("Physical path", "Ruta física"), desc: tr("Local disk or mounted NAS", "Disco local o NAS montado") },
              ] as const).map((opt) => (
                <button
                  key={opt.id}
                  type="button"
                  onClick={() => setKind(opt.id)}
                  className={cx(
                    "border px-3 py-2 text-left text-sm transition",
                    kind === opt.id
                      ? "border-signal/60 bg-signal/10 text-slate-100"
                      : "border-ink-600 text-slate-400 hover:border-ink-500",
                  )}
                >
                  <span className="block font-mono text-[10px] uppercase tracking-widest2">{opt.label}</span>
                  <span className="text-xs text-slate-500">{opt.desc}</span>
                </button>
              ))}
            </div>
          </Field>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field label={tr("Name", "Nombre")} hint={tr("Label in the panel", "Etiqueta en el panel")}>
              <Input value={name} onChange={(e) => setName(e.target.value)} placeholder="minio-lab" required />
            </Field>
            {isFS ? (
              <Field label={isSMB ? tr("SMB path", "Ruta SMB") : tr("Physical path", "Ruta física")} hint={isSMB ? tr("//server/share[/subdir] — native SMB client, no mount", "//server/share[/subdir] — cliente SMB nativo, sin montaje") : tr("Absolute, e.g. /mnt/backups (must exist)", "Absoluta, p. ej. /mnt/backups (debe existir)")}>
                <Input value={path} onChange={(e) => setPath(e.target.value)} placeholder={isSMB ? "//home-nas/backups" : "/mnt/backups"} required />
              </Field>
            ) : (
              <>
                <Field label="Endpoint" hint={tr("host:port or domain (e.g. fsn1.your-objectstorage.com)", "host:puerto o dominio (p. ej. fsn1.your-objectstorage.com)")}>
                  <Input value={endpoint} onChange={(e) => handleEndpointChange(e.target.value)} placeholder="fsn1.your-objectstorage.com" required />
                </Field>
                <Field label="Bucket" hint={tr("Must exist at the provider", "Debe existir en el proveedor")}>
                  <Input value={bucket} onChange={(e) => setBucket(e.target.value)} placeholder="bdr-backups" required />
                </Field>
                <Field label={tr("Access Key", "Clave de acceso")}>
                  <Input value={accessKey} onChange={(e) => setAccessKey(e.target.value)} required />
                </Field>
                <Field label={tr("Secret Key", "Clave secreta")} hint={editingId ? tr("Empty = keep the current secret", "Vacío = conserva el secreto actual") : tr("Stored encrypted (AES-256-GCM)", "Se almacena cifrada (AES-256-GCM)")}>
                  <Input type="password" value={secretKey} onChange={(e) => setSecretKey(e.target.value)} required={!editingId} />
                </Field>
              </>
            )}
            {isSMB ? (
              <>
                <Field label={tr("SMB user", "Usuario SMB")} hint={tr("NAS or AD user (e.g. backup@DOMAIN → user here, domain below)", "Usuario del NAS o de AD (p. ej. backup@DOMAIN → usuario aquí, dominio abajo)")}>
                  <Input value={smbUser} onChange={(e) => setSmbUser(e.target.value)} placeholder="bdr-backup" />
                </Field>
                <Field label={tr("SMB password", "Contraseña SMB")} hint={editingId ? tr("Empty = keep the current one", "Vacío = conserva la actual") : tr("Stored encrypted (AES-256-GCM)", "Se almacena cifrada (AES-256-GCM)")}>
                  <Input type="password" value={smbPassword} onChange={(e) => setSmbPassword(e.target.value)} required={!editingId} />
                </Field>
                <Field label={tr("Domain (optional)", "Dominio (opcional)")} hint={tr("AD domain or NAS workgroup (e.g. COMPANY.LOCAL)", "Dominio de AD o grupo de trabajo del NAS (p. ej. COMPANY.LOCAL)")}>
                  <Input value={smbDomain} onChange={(e) => setSmbDomain(e.target.value)} placeholder="COMPANY.LOCAL" />
                </Field>
              </>
            ) : null}
            <Field label={tr("Prefix (optional)", "Prefijo (opcional)")} hint={isSMB ? tr("Subdirectory inside the share", "Subdirectorio dentro del recurso compartido") : isFS ? tr("Subdirectory inside the path", "Subdirectorio dentro de la ruta") : tr("To separate uses of the same bucket (e.g. image)", "Para separar usos del mismo bucket (p. ej. imagen)")}>
              <Input value={prefix} onChange={(e) => setPrefix(e.target.value)} placeholder={isFS ? "imagen" : "imagen"} />
            </Field>
            <Field
              label={tr("Repo password (optional)", "Contraseña del repositorio (opcional)")}
              hint={tr(
                "Empty = generated on first use. With a value = ADOPTS the existing repository at the target (created by another BDR instance): nothing is formatted. Get it with «Repo password» from the instance that created it.",
                "Vacío = se genera en el primer uso. Con valor = ADOPTA el repositorio existente en el destino (creado por otra instancia BDR): no se formatea nada. Consíguela con «Contraseña del repositorio» desde la instancia que la creó.",
              )}
            >
              <Input
                type="password"
                value={repoPassword}
                onChange={(e) => setRepoPassword(e.target.value)}
                placeholder={tr("only to adopt an existing repository", "solo para adoptar un repositorio existente")}
                autoComplete="off"
              />
            </Field>
            {!isFS && !isSMB ? (
              <Field label={tr("Region (optional)", "Región (opcional)")} hint={tr("Location code (fsn1, hel1, nbg1… on Hetzner; auto-detected from the endpoint if omitted)", "Código de ubicación (fsn1, hel1, nbg1… en Hetzner; se autodetecta del endpoint si se omite)")}>
                <Input value={region} onChange={(e) => setRegion(e.target.value)} placeholder="fsn1" />
              </Field>
            ) : null}
            {!isFS ? (
              <Field label={tr("Retention (days)", "Retención (días)")} hint={tr("Object Lock GOVERNANCE: 0 = no lock", "Object Lock GOVERNANCE: 0 = sin bloqueo")}>
                <Input type="number" min={0} value={retentionDays}
                  onChange={(e) => setRetentionDays(Number(e.target.value) || 0)} />
              </Field>
            ) : null}
            <Field label={tr("Replicate every (minutes)", "Replicar cada (minutos)")} hint={tr("0 = manual only", "0 = solo manual")}>
              <Input type="number" min={0} value={syncInterval}
                onChange={(e) => setSyncInterval(Number(e.target.value) || 0)} />
            </Field>
          </div>
          {!isFS ? (
            <div className="flex flex-wrap gap-4">
              <label className="flex items-center gap-2 text-sm text-slate-300">
                <input type="checkbox" checked={noTLS} onChange={(e) => setNoTLS(e.target.checked)} />
                {tr("No TLS (local MinIO)", "Sin TLS (MinIO local)")}
              </label>
              <label className="flex items-center gap-2 text-sm text-slate-300">
                <input type="checkbox" checked={objectLock} onChange={(e) => setObjectLock(e.target.checked)} />
                {tr("Object Lock active (immutability)", "Object Lock activo (inmutabilidad)")}
              </label>
            </div>
          ) : (
            <div className="border border-ink-600 bg-ink-900/40 p-3 text-xs text-slate-400">
              {isSMB ? (
                <>
                  {tr("SMB shares are accessed with a native SMB client (no mount): valid for ", "Los recursos compartidos SMB se acceden con un cliente SMB nativo (sin montaje): válido para ")}
                  <strong className="text-slate-200">{tr("image, VM and LXC backups", "copias de seguridad de imagen, VM y LXC")}</strong>
                  {tr(", with NTLM authentication against an AD domain or workgroup. Repo replication to SMB uses ", ", con autenticación NTLM contra un dominio de AD o grupo de trabajo. La replicación del repositorio a SMB usa ")}
                  <code className="text-signal">rclone</code>
                  {tr(". Without Object Lock: immutability depends on the retention of the target.", ". Sin Object Lock: la inmutabilidad depende de la retención del destino.")}
                </>
              ) : (
                <>
                  {tr(
                    "The physical path does not apply Object Lock: immutability of file backups is guaranteed by the retention policy of the target's Kopia repository.",
                    "La ruta física no aplica Object Lock: la inmutabilidad de las copias de seguridad de archivos está garantizada por la política de retención del repositorio Kopia del destino.",
                  )}
                </>
              )}
            </div>
          )}
          {error ? <ErrorBox message={error} /> : null}
          <div className="flex justify-end gap-2">
            {editingId ? (
              <Button type="button" variant="ghost" onClick={() => { setShowAdd(false); setEditingId(null); reset(); }}>
                {tr("Cancel", "Cancelar")}
              </Button>
            ) : null}
            <Button type="submit" loading={busy === "create"}>
              {editingId ? tr("Save changes", "Guardar cambios") : tr("Register target", "Registrar destino")}
            </Button>
          </div>
        </form>
      ) : null}

      {error && !showAdd ? <div className="mt-4"><ErrorBox message={error} /></div> : null}

      {revealed ? (
        <div className="mt-4 border border-amber-600/40 bg-amber-500/5 p-4 text-sm text-amber-200">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <div>
              <p className="font-mono text-[10px] uppercase tracking-widest2">
                {tr("Repo password", "Contraseña del repositorio")} · {revealed.name} — {tr("keep it safe: it is used to adopt this repository from another instance", "guárdala: se usa para adoptar este repositorio desde otra instancia")}
              </p>
              <p className="mt-1 break-all font-mono text-xs text-slate-100">{revealed.password}</p>
            </div>
            <Button size="sm" variant="ghost" onClick={() => setRevealed(null)}>{tr("Close", "Cerrar")}</Button>
          </div>
        </div>
      ) : null}

      <div className="mt-8 space-y-6">
        {loading ? (
          <p className="text-sm text-slate-500">{tr("Loading…", "Cargando…")}</p>
        ) : targets.length === 0 ? (
          <p className="text-sm text-slate-500">
            {tr("No targets. Add an S3-compatible target or a physical path for replication.", "No hay destinos. Añade un destino compatible con S3 o una ruta física para la replicación.")}
          </p>
        ) : (
          targets.map((t) => (
            <div key={t.id} className="panel p-5">
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div>
                  <h2 className="font-display text-xl uppercase tracking-wide text-slate-100">{t.name}</h2>
                  <p className="mt-1 font-mono text-[10px] text-slate-500">
                    {t.kind === "filesystem"
                      ? <>
                          {t.path}{t.prefix ? "/" + t.prefix : ""} · {t.smb ? "SMB" : tr("physical path", "ruta física")}
                          {t.smb && t.smb_user ? ` · ${t.smb_domain ? t.smb_domain + "\\" : ""}${t.smb_user}` : ""}
                        </>
                      : <>
                          {t.endpoint} · {t.bucket}{t.prefix ? "/" + t.prefix : ""} · {t.access_key}
                          {t.no_tls ? " · no TLS" : " · TLS"}
                        </>}
                  </p>
                </div>
                <div className="flex gap-2">
                  <Button size="sm" variant="ghost" onClick={() => startEdit(t)}>{tr("Edit", "Editar")}</Button>
                  {t.repo_password_set ? (
                    <Button size="sm" variant="ghost" loading={busy === t.id}
                      onClick={() => revealRepoPassword(t)}>{tr("Repo password", "Contraseña del repositorio")}</Button>
                  ) : null}
                  <Button size="sm" variant="ghost" loading={busy === t.id}
                    onClick={() => verify(t.id)}>{tr("Verify", "Verificar")}</Button>
                  <Button size="sm" variant="ghost" loading={busy === t.id}
                    onClick={() => sync(t.id)}>{tr("Replicate now", "Replicar ahora")}</Button>
                  <Button size="sm" variant="ghost" loading={busy === t.id}
                    onClick={() => remove(t.id)}>{tr("Delete", "Eliminar")}</Button>
                </div>
              </div>
              <div className="mt-3 flex flex-wrap gap-3 font-mono text-[10px] text-slate-500">
                <span className="border border-ink-600 px-2 py-0.5 text-slate-400">
                  {t.kind === "filesystem" ? (t.smb ? "SMB" : tr("physical path", "ruta física")) : "S3"}
                </span>
                {t.kind === "filesystem" ? (
                  <span className="border border-ink-600 px-2 py-0.5">{tr("no Object Lock", "sin Object Lock")}</span>
                ) : (
                  <span className={cx(
                    "border px-2 py-0.5",
                    t.object_lock ? "border-signal/30 text-signal" : "border-ink-600 text-slate-500",
                  )}>
                    {t.object_lock ? `Object Lock ${t.retention_days}d` : tr("No lock", "Sin bloqueo")}
                  </span>
                )}
                <span className="border border-ink-600 px-2 py-0.5">
                  {tr("replicate every", "replicar cada")} {t.sync_interval_minutes} min
                </span>
                {t.enabled
                  ? <span className="border border-emerald-600/30 text-emerald-400 px-2 py-0.5">{tr("active", "activo")}</span>
                  : <span className="border border-ink-600 px-2 py-0.5 text-slate-500">{tr("inactive", "inactivo")}</span>}
                {t.last_verify_status
                  ? <span>{tr("verified:", "verificado:")} {t.last_verify_status}</span>
                  : null}
                {t.last_sync_at
                  ? <span>{tr("last replication:", "última replicación:")} {t.last_sync_at.slice(0, 16).replace("T", " ")}</span>
                  : null}
                {t.last_sync_status
                  ? <span className={t.last_sync_status === "ok" ? "text-emerald-400" : "text-alert"}>
                      {t.last_sync_status}
                    </span>
                  : null}
              </div>
            </div>
          ))
        )}
      </div>
    </div>
  );
}
