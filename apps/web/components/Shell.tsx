"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { useCallback, useEffect, useRef, useState } from "react";
import { useAuth } from "@/lib/auth";
import { api, publicHealth, type Health, type Summary, type UpdateStatus, type UpdateInstallResponse } from "@/lib/api";
import { useLanguage } from "@/lib/language-context";
import type { Language } from "@/lib/language";
import { usePolling } from "@/lib/usePolling";
import { Badge, Button, Dot, cx, Select } from "./ui";

type Localized = { en: string; es: string };

// Etiquetas de navegación bilingües. El idioma activo llega desde el
// LanguageProvider de la barra lateral; así el menú cambia al instante.
const NAV: ReadonlyArray<{
  href: string;
  index: string;
  label: Localized;
  hint: Localized;
  alertBadge?: boolean;
}> = [
  { href: "/", index: "01", label: { en: "Summary", es: "Resumen" }, hint: { en: "Global status", es: "Estado global" } },
  { href: "/agents", index: "02", label: { en: "Agents", es: "Equipos" }, hint: { en: "Inventory and actions", es: "Inventario y acciones" } },
  { href: "/plans", index: "03", label: { en: "Plans", es: "Planes" }, hint: { en: "Selection and destinations", es: "Selección y destinos" } },
  { href: "/jobs", index: "04", label: { en: "Jobs", es: "Trabajos" }, hint: { en: "Execution and errors", es: "Ejecución y errores" } },
  { href: "/restore-points", index: "05", label: { en: "Restore points", es: "Puntos de recuperación" }, hint: { en: "Snapshots and exploration", es: "Snapshots y exploración" } },
  { href: "/alerts", index: "06", label: { en: "Alerts", es: "Alertas" }, hint: { en: "Open incidents", es: "Incidentes abiertos" }, alertBadge: true },
  { href: "/proxmox", index: "07", label: { en: "Proxmox", es: "Proxmox" }, hint: { en: "Instances and inventory", es: "Instancias e inventario" } },
  { href: "/storage", index: "08", label: { en: "Storage", es: "Almacenamiento" }, hint: { en: "S3 and physical paths", es: "S3 y rutas físicas" } },
  { href: "/sql", index: "09", label: { en: "SQL Server", es: "SQL Server" }, hint: { en: "Backups, plans and PITR", es: "Backups, planes y PITR" } },
  { href: "/pg", index: "10", label: { en: "PostgreSQL", es: "PostgreSQL" }, hint: { en: "pg_dump and restore", es: "pg_dump y restauración" } },
  { href: "/vmware", index: "11", label: { en: "VMware", es: "VMware" }, hint: { en: "ESXi/vCenter: backup and restore", es: "ESXi/vCenter: backup y restauración" } },
  { href: "/settings", index: "12", label: { en: "System", es: "Sistema" }, hint: { en: "Alerts, audit and config", es: "Alertas, auditoría y configuración" } },
];

function Brand({ compact = false, lang = "en" }: { compact?: boolean; lang?: Language }) {
  return (
    <Link href="/" className="group flex items-center gap-3">
      <span className="relative flex h-9 w-9 items-center justify-center border border-signal/60 bg-signal/10">
        <span className="absolute h-px w-5 rotate-45 bg-signal" />
        <span className="absolute h-2 w-2 bg-signal" />
      </span>
      <span>
        <span className="block font-display text-xl font-semibold uppercase leading-none tracking-[0.18em] text-slate-100">
          BDR
        </span>
        {!compact ? (
          <span className="mt-0.5 block font-mono text-[8px] uppercase tracking-[0.28em] text-slate-500">
            {lang === "es" ? "Plano de control" : "Control plane"}
          </span>
        ) : null}
      </span>
    </Link>
  );
}

function useHealth() {
  const [health, setHealth] = useState<Health | null>(null);
  const loadHealth = useCallback(() => {
    publicHealth().then((h) => setHealth(h));
  }, []);
  useEffect(() => {
    loadHealth();
  }, [loadHealth]);
  usePolling(loadHealth, 15000);
  return health;
}

// Contador de alertas abiertas para la insignia del menú (refresco 30 s).
function useOpenAlerts() {
  const { token } = useAuth();
  const [count, setCount] = useState<number | null>(null);
  const load = useCallback(async () => {
    try {
      const s = await api<Summary>("/api/v1/admin/summary", token);
      const total = Object.values(s.alerts_open ?? {}).reduce((acc, n) => acc + n, 0);
      setCount(total);
    } catch {
      // sin token válido o sin conexión: se mantiene el último valor
    }
  }, [token]);
  useEffect(() => {
    load();
  }, [load]);
  usePolling(load, 30000);
  return count;
}

function AlertCount({ count }: { count: number | null }) {
  if (count === null || count <= 0) return null;
  return (
    <Badge tone={count > 0 ? "danger" : "neutral"} className="shrink-0">
      {count}
    </Badge>
  );
}

// useUpdateBanner sondea el canal de actualizaciones. Al abrir el panel
// fuerza un chequeo inmediato (POST /check) para no depender de la cadencia
// del servidor (1 h); después sondea el estado cada 10 min. Solo notifica:
// la instalación exige confirmación del administrador.
function useUpdateBanner(): {
  status: UpdateStatus | null;
  refresh: () => Promise<void>;
  checking: boolean;
} {
  const { token } = useAuth();
  const [status, setStatus] = useState<UpdateStatus | null>(null);
  const [checking, setChecking] = useState(false);
  const load = useCallback(async () => {
    try {
      const s = await api<UpdateStatus>("/api/v1/admin/system/update", token);
      setStatus(s);
    } catch {
      // sin sesión: el banner no aplica
    }
  }, [token]);
  const refresh = useCallback(async () => {
    setChecking(true);
    try {
      const s = await api<UpdateStatus>("/api/v1/admin/system/update/check", token, {
        method: "POST",
        body: "{}",
      });
      setStatus(s);
    } catch {
      // canal no disponible: se mantiene el último estado conocido
    }
    setChecking(false);
  }, [token]);
  useEffect(() => {
    refresh();
    const id = window.setInterval(load, 600000);
    return () => window.clearInterval(id);
  }, [refresh, load]);
  return { status, refresh, checking };
}

// UpdateBanner es la notificación de versión disponible. «Actualizar ahora»
// descarga el bundle del release, verifica el SHA-256, sustituye el binario
// y reinicia el servidor (Unix). En Windows el servidor devuelve la
// instrucción de ejecutar el instalador. La variante compact vive dentro
// del header móvil (sticky): siempre visible incluso con scroll.
function UpdateBanner({ update, compact = false }: { update: UpdateStatus; compact?: boolean }) {
  const { token } = useAuth();
  const { lang } = useLanguage();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const reloadTimer = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (reloadTimer.current !== null) {
        window.clearTimeout(reloadTimer.current);
      }
    };
  }, []);

  async function installNow() {
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const out = await api<UpdateInstallResponse>(
        "/api/v1/admin/system/update/install",
        token,
        { method: "POST", body: "{}" },
      );
      if (out.restarting) {
        reloadTimer.current = window.setTimeout(() => window.location.reload(), 12000);
      } else {
        setBusy(false);
        setNotice(
          out.message ||
            (lang === "es"
              ? "Actualización lista; sigue las instrucciones del instalador."
              : "Update ready; follow the installer instructions."),
        );
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : (lang === "es" ? "No se pudo iniciar la actualización." : "Could not start the update."));
      setBusy(false);
    }
  }

  return (
    <div
      className={
        compact
          ? "flex flex-wrap items-center gap-2 border-b border-signal/40 bg-signal/10 px-4 py-1.5 text-[11px] text-slate-200"
          : "hidden lg:flex flex-wrap items-center gap-3 border-b border-signal/40 bg-signal/10 px-4 py-2 text-xs text-slate-200"
      }
    >
      <span className="font-mono uppercase tracking-widest2 text-signal">
        {lang === "es" ? `Actualización ${update.latest} disponible` : `Update ${update.latest} available`}
      </span>
      {!compact && (
        <span className="text-slate-400">
          {lang === "es"
            ? `versión en ejecución ${update.current} · notificada; nada se instala sin tu confirmación`
            : `running version ${update.current} · notified; nothing installs without your confirmation`}
        </span>
      )}
      {update.notes_url && /^https?:\/\//i.test(update.notes_url) ? (
        <a href={update.notes_url} target="_blank" rel="noopener noreferrer" className="underline decoration-dotted underline-offset-2 hover:text-signal">
          {lang === "es" ? "Notas de la versión" : "Release notes"}
        </a>
      ) : null}
      <span className="ml-auto flex items-center gap-3">
        {notice ? <span className="text-ok">{notice}</span> : null}
        {error ? <span className="text-danger">{error}</span> : null}
        <Button size="sm" variant="primary" loading={busy} onClick={installNow}>
          {lang === "es" ? (compact ? "Actualizar" : "Actualizar ahora") : compact ? "Update" : "Update now"}
        </Button>
      </span>
    </div>
  );
}

// CommunityBanner invita a apoyar el proyecto: estrella en GitHub, issues y
// PRs (CONTRIBUTING.md). Se muestra en instalaciones nuevas y reaparece tras
// cada actualización: el cierre se guarda en localStorage claveado por la
// versión del servidor (/healthz), así que al actualizar el servidor el
// banner vuelve a mostrarse aunque ya se hubiera cerrado en la versión
// anterior. Sin versión conocida (API sin responder) no se muestra: no hay
// clave estable para el despido.
function CommunityBanner({ version }: { version?: string }) {
  const { lang } = useLanguage();
  const storageKey = `bdr.community.seen.${version ?? "unknown"}`;
  // Arranca cerrado y se abre tras comprobar localStorage: evita el
  // parpadeo para quien ya lo cerró en esta versión.
  const [closed, setClosed] = useState(true);
  useEffect(() => {
    if (!version) return;
    try {
      setClosed(window.localStorage.getItem(storageKey) === "1");
    } catch {
      // localStorage bloqueado (navegador privado estricto): siempre visible
      setClosed(false);
    }
  }, [version, storageKey]);
  if (!version || closed) return null;
  function close() {
    setClosed(true);
    try {
      window.localStorage.setItem(storageKey, "1");
    } catch {
      // sin persistencia: reaparecerá en la próxima carga
    }
  }
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 border-b border-ink-700 bg-ink-900/60 px-4 py-2 text-xs text-slate-300 sm:px-6">
      <span className="flex items-center gap-2 font-mono text-[11px] uppercase tracking-widest2 text-amber-400">
        <svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true" className="h-3.5 w-3.5">
          <path d="M12 2.5l2.83 6.1 6.67.77-4.93 4.56 1.33 6.57L12 17.15 6.1 20.5l1.33-6.57L2.5 9.37l6.67-.77L12 2.5z" />
        </svg>
        {lang === "es" ? "¿Te resulta útil BDR?" : "Finding BDR useful?"}
      </span>
      <span className="text-slate-400">
        {lang === "es"
          ? "Dale una estrella en GitHub, abre un issue para errores o ideas, o envía un PR: las contribuciones son bienvenidas."
          : "Star it on GitHub, open an issue for bugs or ideas, or send a PR — contributions are welcome."}
      </span>
      <span className="ml-auto flex items-center gap-3">
        <a
          href="https://github.com/juansoler/bdr"
          target="_blank"
          rel="noopener noreferrer"
          className="underline decoration-dotted underline-offset-2 hover:text-amber-400"
        >
          {lang === "es" ? "Estrella" : "Star"}
        </a>
        <a
          href="https://github.com/juansoler/bdr/issues/new/choose"
          target="_blank"
          rel="noopener noreferrer"
          className="underline decoration-dotted underline-offset-2 hover:text-amber-400"
        >
          {lang === "es" ? "Issue" : "Issue"}
        </a>
        <a
          href="https://github.com/juansoler/bdr/blob/main/CONTRIBUTING.md"
          target="_blank"
          rel="noopener noreferrer"
          className="underline decoration-dotted underline-offset-2 hover:text-amber-400"
        >
          {lang === "es" ? "Contribuir (PR)" : "Contribute (PR)"}
        </a>
        <button
          type="button"
          onClick={close}
          aria-label={lang === "es" ? "No mostrar de nuevo" : "Don't show again"}
          title={lang === "es" ? "No mostrar de nuevo (vuelve tras actualizar)" : "Don't show again (returns after an update)"}
          className="border border-ink-600 px-1.5 py-0.5 font-mono text-[10px] leading-none text-slate-500 hover:text-slate-300"
        >
          ✕
        </button>
      </span>
    </div>
  );
}

function ShellInner({ children }: { children: React.ReactNode }) {
  const pathname = usePathname();
  const { signOut } = useAuth();
  const health = useHealth();
  const openAlerts = useOpenAlerts();
  const { status: update, refresh: checkUpdates, checking: updateChecking } = useUpdateBanner();
  const { lang, setLang } = useLanguage();
  const t = (en: string, es: string) => (lang === "es" ? es : en);
  const updateNote = update?.last_error
    ? t(`channel: ${update.last_error}`, `canal: ${update.last_error}`)
    : update?.update_available
      ? t(`available ${update.latest}`, `disponible ${update.latest}`)
      : update?.checked_at
        ? t(
            `up to date · ${new Date(update.checked_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}`,
            `al día · ${new Date(update.checked_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}`,
          )
        : t("channel not checked", "canal sin comprobar");

  return (
    <div className="relative z-10 min-h-screen">
      {/* El banner fluye al inicio de la página (no fixed): un fijo top-0
          tapaba el header móvil y la parte superior del sidebar. */}
      {update?.update_available ? <UpdateBanner update={update} /> : null}
      {health?.version ? <CommunityBanner version={health.version} /> : null}
      <div className="flex min-h-screen">
      {/* La barra queda fija pero si su contenido no cabe en la pantalla se
          desplaza dentro de sí misma (scroll fino): sin esto, en ventanas
          bajas los últimos enlaces y el pie quedan inalcanzables porque el
          scroll de la página no mueve un elemento sticky. */}
      <aside className="scroll-thin sticky top-0 hidden h-screen w-60 shrink-0 flex-col overflow-y-auto border-r border-ink-700 bg-ink-950/80 px-4 py-5 lg:flex">
        <Brand lang={lang} />

        <nav className="mt-6 flex flex-none flex-col gap-1">
          {NAV.map((item) => {
            const active =
              item.href === "/" ? pathname === "/" : pathname.startsWith(item.href);
            return (
              <Link
                key={item.href}
                href={item.href}
                className={cx(
                  "group flex items-center gap-3 border-l-2 px-3 py-2 transition",
                  active
                    ? "border-signal bg-signal/5 text-signal"
                    : "border-transparent text-slate-400 hover:border-ink-600 hover:bg-white/[0.03] hover:text-slate-200",
                )}
              >
                <span className="font-mono text-[9px] tracking-widest2 opacity-60">
                  {item.index}
                </span>
                <span className="min-w-0 flex-1">
                  <span className="block font-display text-lg uppercase leading-none tracking-[0.14em]">
                    {item.label[lang]}
                  </span>
                  <span className="mt-1 block text-[10px] text-slate-500 group-hover:text-slate-400">
                    {item.hint[lang]}
                  </span>
                </span>
                {"alertBadge" in item && item.alertBadge ? <AlertCount count={openAlerts} /> : null}
              </Link>
            );
          })}
        </nav>

        <div className="mt-auto flex-none space-y-3 border-t border-ink-700 pt-4">
          <div className="flex items-center justify-between font-mono text-[9px] uppercase tracking-[0.18em]">
            <span className="flex items-center gap-2 text-slate-500">
              <Dot tone={health ? "signal" : "danger"} live={Boolean(health)} />
              {health ? `API ${health.version}` : t("API offline", "API sin conexión")}
            </span>
          </div>
          <div className="flex items-center justify-between gap-2">
            <span className="min-w-0 truncate font-mono text-[9px] uppercase tracking-widest2 text-slate-600">
              {updateNote}
            </span>
            <Button variant="ghost" size="sm" loading={updateChecking} onClick={() => checkUpdates()}>
              {lang === "es" ? "Comprobar" : "Check"}
            </Button>
          </div>
          <div className="flex items-center justify-between">
            <span className="font-mono text-[9px] uppercase tracking-widest2 text-slate-600">
              {lang === "es" ? "Sesión local" : "Local session"}
            </span>
            <Button variant="ghost" size="sm" onClick={signOut}>
              {lang === "es" ? "Salir" : "Sign out"}
            </Button>
          </div>
          <div className="flex items-center justify-between gap-2">
            <label className="font-mono text-[9px] uppercase tracking-widest2 text-slate-600" htmlFor="lang-select">
              {lang === "es" ? "Idioma" : "Language"}
            </label>
            <Select id="lang-select" value={lang} onChange={(e) => setLang(e.target.value)} className="w-28 py-1 text-[11px]">
              <option value="en">English</option>
              <option value="es">Español</option>
            </Select>
          </div>
          <p className="rail-text hidden h-24 items-end font-mono text-[8px] uppercase tracking-[0.4em] text-slate-700 xl:flex">
            PROTECT · RECOVER · VERIFY
          </p>
        </div>
      </aside>

      <div className="min-w-0 flex-1">
        <header className="sticky top-0 z-20 border-b border-ink-700 bg-ink-950/85 backdrop-blur lg:hidden">
          <div className="flex items-center justify-between px-4 py-3">
            <Brand compact lang={lang} />
            <div className="flex items-center gap-2">
              <span className="flex items-center gap-1.5 font-mono text-[9px] uppercase tracking-widest2 text-slate-500">
                <Dot tone={health ? "signal" : "danger"} live={Boolean(health)} />
                {health ? t("online", "en línea") : t("offline", "sin conexión")}
              </span>
              {/* Selector de idioma compacto: en escritorio vive en el
                  sidebar (oculto en móvil) — sin esto no había forma de
                  cambiar el idioma desde un móvil/tablet. */}
              <Select
                aria-label={lang === "es" ? "Idioma" : "Language"}
                value={lang}
                onChange={(e) => setLang(e.target.value)}
                className="w-16 py-1 text-[11px]"
              >
                <option value="en">EN</option>
                <option value="es">ES</option>
              </Select>
              <Button variant="ghost" size="sm" onClick={signOut}>
                {lang === "es" ? "Salir" : "Sign out"}
              </Button>
            </div>
          </div>
          <nav className="scroll-thin flex gap-1 overflow-x-auto px-3 pb-2">
            {NAV.map((item) => {
              const active =
                item.href === "/" ? pathname === "/" : pathname.startsWith(item.href);
              return (
                <Link
                  key={item.href}
                  href={item.href}
                  className={cx(
                    "whitespace-nowrap border px-3 py-1.5 font-display text-sm uppercase tracking-[0.14em]",
                    active
                      ? "border-signal/40 bg-signal/10 text-signal"
                      : "border-ink-700 text-slate-400",
                  )}
                >
                  {item.label[lang]}
                  {"alertBadge" in item && item.alertBadge && openAlerts ? (
                    <span className="ml-2 font-mono text-[9px] text-danger">({openAlerts})</span>
                  ) : null}
                </Link>
              );
            })}
          </nav>
          {/* Actualización disponible en móvil: fila compacta dentro del
              header sticky — visible incluso con scroll (el banner de
              escritorio queda fuera, arriba del sidebar). */}
          {update?.update_available ? <UpdateBanner update={update} compact /> : null}
        </header>

        <main className="mx-auto w-full max-w-7xl px-4 py-7 sm:px-8 sm:py-10">{children}</main>

        <footer className="mx-auto flex w-full max-w-7xl items-center justify-between gap-3 border-t border-ink-800 px-4 py-5 font-mono text-[9px] uppercase tracking-[0.2em] text-slate-600 sm:px-8">
          <span className="text-slate-500">{t("BDR Console · own use", "BDR Console · uso propio")}</span>
          <span className="hidden sm:inline">{t("Data does not leave your infrastructure", "Los datos no salen de tu infraestructura")}</span>
          {/* Comprobar actualizaciones accesible en TODAS las vistas: en
              escritorio ya vive en el sidebar; en móvil solo estaba aquí. */}
          <div className="flex items-center gap-3">
            <span className="hidden min-w-0 truncate sm:inline">{updateNote}</span>
            <span className="truncate sm:hidden">{update?.update_available ? t("update available", "actualización disponible") : updateNote}</span>
            <Button variant="ghost" size="sm" loading={updateChecking} onClick={() => checkUpdates()}>
              {lang === "es" ? "Comprobar" : "Check"}
            </Button>
          </div>
        </footer>
      </div>
      </div>
    </div>
  );
}

export function Shell({ children }: { children: React.ReactNode }) {
  return <ShellInner>{children}</ShellInner>;
}
