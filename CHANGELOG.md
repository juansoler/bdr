# Changelog del producto

Formato basado en Keep a Changelog; versionado semántico mientras el producto no llegue a 1.0.

## [0.35.1] - 2026-12-31

### Corregido

- **Plantilla oficial de Dokploy (`packaging/dokploy/`):**
  - Eliminada la creación automática de dominio (`sslip.io` / `[[config.domains]]`) en `template.toml` para evitar URLs rotas y la exposición accidental del panel a Internet.
  - Exposición solo por LAN por defecto publicando `BDR_PORT` (`8080`), `BDR_AGENT_PORT` (`8443`) y `BDR_KOPIA_PORT` (`51515`), con derivación automática de `BDR_PUBLIC_URL` (`http://$BDR_PUBLIC_HOST:$BDR_PORT`) y `--trust-proxy` desactivado por defecto (`BDR_TRUST_PROXY=false`).
  - Documentada en `instructions.md` la configuración LAN y el procedimiento opcional (con variables exactas) para exponer BDR tras un dominio HTTPS en Dokploy.

## [0.35.0] - 2026-12-28

### Añadido

- **Redimensionado y adaptación de discos en restauración (Rescue ISO, Proxmox VE y VMware):**
  - Nuevos contratos compartidos en `packages/contracts/disk_resize.go` (`DiskResizeSpec`, estrategias `auto`, `expand-last`, `proportional` y `keep`) y validación en el servidor (`admin_proxmox.go`, `admin_vmware.go`, `admin_restore_cross.go`). En modo `in_place` se rechaza explícitamente el redimensionado; en restauración cruzada se añaden advertencias de compatibilidad.
  - Nuevo motor común en `apps/agent/internal/diskresize/` que reutiliza el planificador y ejecutor de particiones (con `CloneModeAuto`), añade `StreamReaderAt` (verificación SHA-256, salto de segmentos `Zero` y caché LRU acotada), capa Copy-on-Write temporal en bloques de 64 KiB (`CoWBlockDevice`) y servidor NBD en proceso para Linux (`nbd_linux.go`).
  - **ISO de Rescue (`scripts/build-rescue-iso.sh`, `baremetal_restore.go`, `rescue/tui.go`):** incluido módulo de kernel `nbd` en `BOOT_MODULES` y diagnóstico de arranque; el asistente permite elegir discos destino más pequeños que el original y pregunta la estrategia de adaptación/particionado (en `--disk-map` no interactivo usa `auto` cuando el destino es menor).
  - **Proxmox VE (`pve.go`, `pve_p2v.go`):** soporte de redimensionado en PVE→PVE, VMware→PVE y Físico→PVE (`mode=new`), actualizando `size=<N>G` en `targetCfg`, el pre-vuelo de espacio libre y usando `restoreDiskWithCoWResize` sobre `/dev/nbdY` (o `writeStreams` + `sgdisk -e` al ampliar con `keep`).
  - **VMware ESXi/vCenter (`vmware_restore.go`):** soporte de ampliación en streaming con relleno de ceros (`wrapZeroPadReader`) en cualquier OS y de reducción / expansión de particiones en agentes Linux mediante staging temporal sparse con `losetup --partscan` y `restoreDiskWithCoWResize`.
  - **Panel Web (`apps/web/`):** nuevo componente reutilizable `DiskResizeFields.tsx` integrado en `CrossRestoreModal.tsx`, `proxmox/page.tsx` (restore VM `new` y P2V) y `vmware/page.tsx` (restore VM `new`).

## [0.34.0] - 2026-12-28

### Añadido

- **ISO de rescate — clonado disco a disco (Disco A → Disco B):**
  - Nueva opción `[6] Clone local disk to disk (Disk A -> Disk B)` en `bdr-agent rescue` (la consola de diagnóstico pasa a ser la opción `[7]`) y nuevo subcomando `bdr-agent clone --source /dev/sda --target /dev/sdb`.
  - Modos de dimensionado en `apps/agent/internal/rescue/clone_plan.go`: `keep` (1:1 bit a bit o copia raw si las particiones caben), `proportional` (ampliación/reducción con *floor clamping* respetando tamaños mínimos y particiones de sistema fijas), `expand-last` (expande la última partición redimensionable desplazando particiones fijas finales como Windows Recovery) y `custom` (ajuste manual interactivo por partición).
  - Ejecución e inspección en `apps/agent/internal/rescue/clone_exec.go`: lectura con `lsblk` y uso mínimo (`ntfsresize --info`, `dumpe2fs -h`, `df -B1`), recreación de tablas GPT (`sgdisk`) y MBR (`sfdisk` + copia de boot code), redimensionado en crecimiento, encogido Linux por copia de ficheros (`shrink-file-copy`) y NTFS con confirmación explícita (`AllowSourceShrink`), verificación SHA-256 omitible con `ESC` y helper UEFI `jobs.FixUEFIBootForDisk`.
  - Añadidas al overlay de `scripts/build-rescue-iso.sh`: `sfdisk`, `e2fsprogs`, `e2fsprogs-extra`, `ntfs-3g-progs`, `xfsprogs`, `dosfstools` y `rsync`, junto con checks en `99-bdr-ready.start`.
- **Panel Web (`apps/web/`):**
  - Nuevo hook `usePolling` (`apps/web/lib/usePolling.ts`) con pausa en pestaña oculta, refresco inmediato al volver y guard in-flight (adoptado en `Shell.tsx`, dashboard, agentes, detalle de agente, jobs, alertas y puntos de restauración).
  - Redirección global al login en HTTP `401` mediante el evento `bdr:unauthorized` (`api.ts`, `providers.tsx`).
  - Carga diferida (`next/dynamic`, `ssr: false`) de `TerminalConsole` y `ScreenViewer` en `AgentDetailView.tsx`.
  - Accesibilidad: cierre con `Escape` en `ExplorerDrawer` y `role="dialog" aria-modal="true"` en los modales de terminal y pantalla.

### Corregido

- **Seguridad y fiabilidad (Go backend, agente y almacenamiento):**
  - `Segmenter.Run`: escribe el segmento antes de registrarlo en el journal, valida lecturas cortas y reutiliza el buffer.
  - Protección contra *Tar-Slip* y límite de 256 MiB descomprimidos en restauración Proxmox (`pve_host_age.go`, `pve_host.go`) y validación de contención con `filepath.Rel` en `integrity.VerifyDirectory`.
  - Restauración en cadena SQL Server (`internal/restore/restore.go`): distinción entre `full`, diferencial y `.trn` (`RESTORE LOG`).
  - `scheduler.go`: los jobs con lease caducado e intentos disponibles vuelven a `JobPending` limpiando `LeaseUntil`.
  - Rate-limit IPv6 en login (`server.go`): `clientIP` usa `net.SplitHostPort`.
  - Protección nil-pointer en `KopiaControl.Status` y llamada a `cancel()` antes de `cmd.Wait()` en `objectReader.Close`/`cmdReadCloser.Close`.
  - Validación de contención en `localTransferer` y `smbTransferer`, verificación de error en `out.Close()` y combinación de prefijo en `s3Transferer.List`.
  - SMTP sin STARTTLS unificado con `net.DialTimeout` y `SetDeadline`; descargas ZIP de snapshots sin `WriteTimeout` fijo y con `io.LimitReader`; DSN PostgreSQL construido con `url.URL` y `net.JoinHostPort`.
- **Concurrencia y rendimiento (Go):**
  - Reducción de contención en el Store (`View` antes de `Update` y `UpdateLazy` en logs), copias fuera de `Store.View`, cierre correcto de WebSockets y streams NFC, `writeMu` separado en sesiones remotas, cabecera `uint32` (soporta portapapeles > 64 KiB) y reutilización de buffers en `tileengine.go`/`vmdk_stream.go`/`writer.go`, `RtlMoveMemory` en `clipboard_windows.go`, y backoff exponencial en reconexión SSE.
- **Panel Web (`apps/web/`):**
  - Corrección de autenticación por cookie (`!token`) en `storage`, `proxmox`, `vmware`, `sql`, `pg` y `agents`.
  - Cancelación de polling y carreras en `JobDetailModal`, `TerminalConsole`, `ScreenViewer` y `Shell.tsx` (`UpdateBanner` cuando `restarting: false` en Windows).

## [0.33.0] - 2026-12-19

### Añadido

- **Motor nativo Proxmox VE (`internal/proxmox/`) y CLI `bdr-agent pve` (`apps/agent/cmd/bdr-agent/pve.go`):**
  - `bdr-agent pve scan`: inventario tipado (`--json`) de `/etc/pve/storage.cfg`, `pvesm status` (omitiendo storages inactivos sin error fatal), datasets ZFS independientes vs volúmenes PVE (`subvol-*`, `vm-*`), volúmenes LVM-Thin, guests QEMU/LXC (ignorando secciones `[snapshot]` y CD-ROM, detectando bind-mounts `mpN:`) y detección de volúmenes huérfanos.
  - `bdr-agent pve backup`: motor ProxSave híbrido (embebido `third_party/proxsave/engine` por defecto + override externo `--proxsave-bin`/`--proxsave-config`, cifrado `age` opcional), snapshots ZFS `@bdr-*` con `zfs send` completo e incremental (`-i`), limpieza garantizada en `defer` y rotación; backends LVM-Thin (`vzdump --stdout` + `lvcreate -s` para LVs sueltos) y `dir` (índice SHA-256 incremental); manifiesto unificado `manifest.json` sellado con SHA-256 y soporte de destinos locales, `smb://` y `s3://`.
  - `bdr-agent pve move`: planificación `--dry-run` con validación de espacio libre (`Avail > Used * 1.15`) y aviso de bind-mounts LXC, transferencia ZFS en dos fases (`@bdr-move-1` + delta `-i` `@bdr-move-2`) local o por SSH (`--remote`), `qm disk move`/`pct move-volume`, cambio de `mountpoint` con rollback automático ante error y borrado de origen solo bajo `--delete-source` tras verificación.
  - `bdr-agent pve restore`: restauración DR en 4 etapas (configuración de host con tarball de rollback y `--skip-network`, datasets ZFS con `--pool-map`, VMs/LXCs con `--storage-map` y validación post-restauración `Scan()` vs `manifest.json`), con verificación previa de SHA-256 y `--dry-run`.
  - Guardrails de concurrencia (`/var/lock/bdr-pve.lock` con `flock` en Unix) y cancelación segura ante `SIGINT`/`SIGTERM`.

## [0.32.0] - 2026-12-19

### Añadido

- **Panel Web — banner de comunidad (`apps/web/components/Shell.tsx`):**
  franja superior bilingüe (EN/ES) que invita a dar una ⭐ estrella al repositorio en GitHub, abrir issues (bug/feature) y enviar PRs, con enlace a `CONTRIBUTING.md`. Pensada para instalaciones nuevas y para las que ya están: el cierre se guarda en `localStorage` **claveado por la versión del servidor** (`/healthz`), de modo que cada actualización vuelve a mostrar el banner hasta que el administrador lo cierra de nuevo en esa versión. Con la API sin responder no se muestra (no hay versión estable para clavear el despido) y con `localStorage` bloqueado es siempre visible. No es fijo (`fixed`): fluye al inicio de la página para no tapar el header móvil ni el sidebar.

## [0.31.2] - 2026-12-18

### Corregido

- **Imagen Docker (`deploy/Dockerfile.server`):**
  añadido `COPY third_party ./third_party` en la fase `agents-build` (necesario para compilar `bdr-agent` con el motor ProxSave embebido) y copia de `third_party/proxsave/{LICENSE,NOTICE}` en `/opt/bdr/share/doc/bdr/proxsave/` dentro de la imagen final.

## [0.31.1] - 2026-12-18

### Corregido

- **Compilación cruzada `linux/arm` (`third_party/proxsave/internal/backup/`):**
  conversión explícita a `int64(...)` de los campos `Sec`/`Nsec` de `syscall.Timespec` (`Atim`/`Ctim`/`Mtim`) en `archiver.go` y `collector.go`, corrigiendo el error de compilación en arquitecturas de 32 bits (`GOOS=linux GOARCH=arm GOARM=7`) dentro de la matriz de Release.

## [0.31.0] - 2026-12-18

### Añadido

- **Motor ProxSave embebido (`third_party/proxsave/`, MIT `tis24dev/proxsave` commit `a4354f6b5eeb790725c025690efab4a20bb0123c`):**
  integrado directamente en `bdr-agent` (Linux) para backup de configuración de host Proxmox VE / PBS (`config.db`, `/etc/pve`, red, ZFS/LVM, SSH/TLS, cron, arranque) sin discos de VMs/LXC y sin requerir binarios externos (`proxsave` ni `zstd`).
- **Cifrado `age` y copia local 3-2-1 (`apps/agent/internal/jobs/pve_host_age.go`):**
  cifrado/descifrado opcional con `filippo.io/age v1.3.2` (clave pública X25519 `age1...` o *passphrase* scrypt), copia local 3-2-1 con sidecar `.sha256`, rutas personalizadas y patrones de exclusión.
- **Restauración de host en modo SAFE y redacción de claves (`apps/agent/internal/jobs/pve_host.go`):**
  restauración por capas con *Dry-Run*, *rollback* automático previo, merge seguro de storages remotos, normalización de rutas ProxSave y redacción automática de `age_secret_key` en vistas admin (`jobView`) entregando el payload íntegro al agente (`jobViewForAgent`).
- **Endpoints y planes programados por cron (`apps/server/internal/control/admin_proxmox_host.go`, `scheduler.go`):**
  nuevos endpoints `/api/v1/admin/proxmox/instances/{id}/host/backup`, `/host/restore-points`, `/api/v1/admin/proxmox/host/restore` y CRUD + ejecución manual de `/api/v1/admin/proxmox/host-plans` integrados en `runSchedulerTick`.
- **Panel Web (`/proxmox`):**
  añadidos **«Backup config Host (ProxSave)»**, **«Puntos Host»** (restauración SAFE + *Dry-Run*) y **«Planes programados de Host (ProxSave)»**.

### Cambiado

- **Panel Web (`/proxmox`):** retirada la UI de bundles multi-máquina y migración de host PVE completo; las VMs y contenedores LXC mantienen todas sus copias, restauraciones y migraciones individuales.

## [0.30.3] - 2026-12-18

### Corregido

- **Jobs (`redactSensitiveJSON` en `admin_jobs.go` y `handleAgentJobLease` en `agent_api.go`):**
  `redactSensitiveJSON` ya no sustituye flags booleanos (como `"include_secrets": true`
  en `BACKUP_PVE_HOST` / `MIGRATE_PVE_HOST_SEND`) por la cadena `"[REDACTED]"`,
  y el endpoint de lease al agente usa `jobViewForAgent` para entregar siempre
  el payload íntegro sin redactar. Corrige `E_PAYLOAD: invalid job payload` al
  ejecutar backups o migraciones de configuración de host PVE con secretos
  habilitados.

## [0.30.2] - 2026-12-18

### Corregido

- **Proxmox (`handleTargetRepoCredentials` en `agent_api.go`):** autorizados
  los jobs ad-hoc `BACKUP_PVE_HOST` y `RESTORE_PVE_HOST` para solicitar
  credenciales del destino de almacenamiento (`GET /api/v1/agent/repository-credentials?target=...`)
  mientras el job está activo, sin exigir que el agente del nodo PVE tenga un
  plan de archivos/imagen asignado sobre ese destino (corrige el error
  `403 E_FORBIDDEN` en backups y restauraciones de configuración de host PVE).

## [0.30.1] - 2026-12-18

### Añadido

- **PR automático al catálogo `Dokploy/templates` (`packaging-dokploy`):**
  plantillas canónicas en `packaging/dokploy/` y job en
  `.github/workflows/release.yml` que verifica la imagen en GHCR, valida el
  blueprint y mantiene actualizado un único PR reutilizable
  (`chore/bdr-template`) en cada release, además del selector `target` en
  `workflow_dispatch` (`all`, `choco`, `brew`, `dokploy`).

### Corregido

- **`packaging-dokploy`:** filtro `--head "$BRANCH" --author juansoler` en
  `gh pr list` para detectar correctamente el PR abierto existente y
  actualizarlo *in-place* en lugar de intentar abrir uno duplicado.

## [0.30.0] - 2026-12-18

### Añadido

- **Backup y restauración completa o selectiva de nodos Proxmox VE (`PVEBundle`):**
  - Captura y restauración por capas seguras de la configuración del host PVE
    (`BACKUP_PVE_HOST` / `RESTORE_PVE_HOST`, manifiesto `Kind: "pve_host"`,
    capacidad `pve:host-config:v1`): `/etc/pve` (datacenter, usuarios/ACLs,
    firewall, storages, SDN, jobs, configs de nodo/guests), ficheros de
    red/sistema y copia consistente de `/var/lib/pve-cluster/config.db` vía
    `sqlite3 .backup`.
  - Al restaurar sobre un PVE nuevo vacío: crea tarball de rollback previo en
    `/var/backups/`, aplica solo las capas seleccionadas (adaptando
    `nodes/<src>/host.fw` al nodo destino y `<vmid>.fw` según remapeo), realiza
    *merge* seguro de storages remotos (`nfs`, `cifs`, `pbs`, `iscsi`, … +
    `/etc/pve/priv/storage/*.pw`) sin tocar storages locales del destino, y
    deposita `/etc/network/interfaces`, `fstab` y `corosync.conf` en
    `/var/backups/bdr-pve-restore/<op-id>/` sin sobrescribir la red de gestión.
- **Migración directa PVE → PVE de nodo completo, VMs QEMU y contenedores LXC:**
  - Streaming directo de contenedores LXC (`MIGRATE_LXC_SEND` / `MIGRATE_LXC_RECV`,
    capacidad `migrate:lxc-pve:v1`) y de configuración del host
    (`MIGRATE_PVE_HOST_SEND` / `MIGRATE_PVE_HOST_RECV`) a través del
    `MigrateRelay` en memoria con verificación SHA-256.
  - Remapeo de storages por disco (`StorageMap`), remapeo de puentes de red
    (`BridgeMap`), desconexión opcional de NICs (`link_down=1`) y política de
    VMID (`preserve_or_auto` por defecto, `preserve_or_fail`, `auto`).
- **Orquestador multi-máquina (`PVEOperation`) y panel web (`/proxmox`):**
  - Nuevos endpoints `/api/v1/admin/proxmox/instances/{id}/backup-bundle`,
    `/bundles`, `/bundles/{id}/restore`, `/migrate`, `/network` y
    `/operations` (`cancel` / `retry-failed`) con ejecución secuencial y
    creación de sesiones de relay bajo demanda por paso.
  - Selección múltiple en la tabla de VMs/LXCs, asistentes de **Backup PVE…**,
    **Restaurar Bundle en PVE…** y **Migrar PVE…** (máquinas apagadas por
    defecto) y seguimiento en vivo de operaciones.

## [0.29.1] - 2026-12-18

### Corregido

- **VMware VMDK `streamOptimized` (`vmdk_stream.go`):** soporte de alineación
  a sector de 512 bytes en streams reales de ESXi/vCenter
  (`GDOffset = 0xFFFFFFFFFFFFFFFF`), descarte de marcadores intercalados de
  metadatos (`MARKER_GT=1`, `MARKER_GD=2`, `MARKER_FOOTER=3`) y error explícito
  (`CodeDisk`) si el stream se trunca antes de `MARKER_EOS`. Corrige el
  truncado silencioso tras el primer grain (64 KiB) en backups y migraciones
  VMware → Proxmox.
- **Proxmox (`sizeToG` y `buildNewVMCreatePlan` en `pve.go`):** corregido el
  parseo de tamaños de un solo dígito sin sufijo (`"2"`..`"9"` GiB), que caía
  a `1G` al crear discos (como `scsi1` de 7 GiB), y ordenación numérica natural
  de `diskArgs` (`scsi0..scsi14`).

## [0.29.0] - 2026-12-18

### Añadido

- **Chocolatey y Homebrew para el agente y la CLI:** paquete
  `packaging/chocolatey/bdr-agent` (publicación automática a chocolatey.org
  desde el Release con checksum estricto del activo, enrolamiento por
  parámetros `/Server` `/Token` `/Fingerprint` y servicio Windows con
  recuperación del SCM, idéntico al instalador del panel) y fórmulas
  `packaging/homebrew/*.rb.template` renderizadas en el Release y publicadas
  en el tap `juansoler/homebrew-bdr` (`brew install juansoler/bdr/bdr-agent
  juansoler/bdr/bdrctl`). En ambos canales el binario se descarga de la
  release fijada por versión y se verifica contra su SHA256SUMS.
- **`bdr-agent run --no-selfupdate` / `BDR_NO_SELFUPDATE=1`:** desactiva la
  autoactualización del agente para instalaciones gestionadas por un gestor
  de paquetes (choco, brew, deb): la fuente de verdad de la versión pasa a
  ser el paquete (`choco upgrade` / `brew upgrade`), no el binario. El
  servicio creado por el paquete Chocolatey y el bloque `service` de la
  fórmula de Homebrew lo fijan vía entorno.
- **Deploy alineado con la plantilla de Dokploy (`blueprints/bdr`, PR #1403):**
  servicio one-shot `kopia-certs` que genera el certificado TLS del Kopia
  Repository Server y escribe su huella en `/data/krs.env` (validez 10 años,
  sin dependencia del hostname); el KRS crea su repositorio en el primer
  arranque (adiós al paso manual `kopia-init` en producción); healthchecks de
  `control` (`/healthz`) y de `kopia-server` (API de control con certificado
  validado); `depends_on` con condiciones (control espera al KRS sano, el KRS
  a los certificados); `stop_grace_period: 30s` en el control; wrapper de
  arranque que valida las variables obligatorias con un error claro; URL del
  KRS derivada de `BDR_PUBLIC_HOST:BDR_KOPIA_PORT` y `--public-url`
  explícito (`https://$BDR_DOMAIN`); credenciales del KRS por `environment`
  en vez de interpoladas en la línea de comando; `kopia-server` sobre la
  imagen del control (misma versión de Kopia + curl para el healthcheck).

### Modificado

- **Deploy:** `BDR_KOPIA_CONTROL_PASSWORD` pasa a obligatoria en el stack de
  producción; `BDR_KOPIA_SERVER_URL` y `BDR_KOPIA_SERVER_FP` pasan a
  opcionales (derivada y auto-generada respectivamente, conservan su papel de
  anulación manual). Runbook (`deploy/PRODUCTION.md`) y guía
  (`deploy/README.md`) actualizados al nuevo flujo de un solo `up -d`.

## [0.28.3] - 2026-12-18

### Corregido

- **Migraciones directas (`vmware_migrate_pve.go`, `pve_migrate_pve.go`,
  `image_migrate.go`):** cierre explícito de `pr` al terminar
  `PushMigrateStream` para evitar deadlocks indefinidos en `pw.Write` cuando
  el receptor o el relay fallan a mitad del stream.
- **VMware NFC (`NFCExport.Open`):** eliminado el límite global de 5 minutos
  (`http.Client.Timeout`) en descargas NFC mediante copia superficial del
  cliente con `Timeout = 0`, y cierre real del `res.Body` al finalizar cada
  disco (`nfcDiskReadCloser`).
- **Proxmox (`MigratePVERecv`):** keepalive de progreso cada 60 s durante
  `ReceiveAll` para evitar caducidades del lease de 10 min en pausas largas de
  ZFS o cambios de disco.
- **Servidor (`State.LeaseJobFor`):** los jobs con lease caducado que ya
  agotaron sus intentos (`Attempts >= MaxAttempts`) dejan de devolverse a
  `Pending` para que el scheduler los marque `Expired` (`E_LEASE_LOST`).

## [0.28.2] - 2026-12-18

### Corregido

- **Migración local en el mismo agente (`runLocalMigrationPair`):**
  propagación del error real del emisor en lugar de enmascararlo con
  `E_STREAM: invalid migration stream header: read preamble: io: read/write on closed pipe`
  (dejando de cerrar `pr` desde el emisor y guardando el primer error), además
  de reenviar el progreso del emisor previo al stream y sustituir el mensaje
  `waiting for source job` en migraciones locales.
- **VMware → Proxmox (`MigrateToPVESend`):** validación de topología/bus
  destino (`synthesizeVMwareToPVE`, incluyendo límites `sata` ≤ 6, `virtio` ≤ 16,
  `scsi` ≤ 31) antes de apagar la VM origen, crear snapshots o abrir el lease
  NFC.
- **VMware ESXi standalone (`NFCExport.DeviceForDisk`):** ordenación natural
  numérica de las claves del lease NFC (evitando que `:10`..`:15` se ordenen
  antes de `:2` en VMs con ≥ 10 discos) y filtrado de entradas no-disco
  (`Disk == false`).
- **Panel web (`/vmware`):** en el modal de migración directa a Proxmox,
  selección por defecto de `scsi` y bloqueo/deshabilitado de la opción `SATA`
  cuando la VM tiene más de 6 discos.

## [0.28.1] - 2026-12-17

### Corregido

- **Proxmox (`MigratePVERecv`): bloqueo `--lock migrate` después de adjuntar
  los discos** (`E_VM_CREATE: --scsi0=...: qm: VM is locked (migrate)`): el
  bloqueo `migrate` se aplicaba tras `qm create` pero antes de `qm set` para
  adjuntar los discos, impidiendo crear los volúmenes. Ahora `--lock migrate`
  se aplica tras adjuntar todos los discos y `qm unlock` se ejecuta antes de
  reaplicar `--boot=`.

## [0.28.0] - 2026-12-17

### Añadido

- **API REST pública (OpenAPI 3.1 + `/api/docs`):** especificación embebida en
  `/api/v1/openapi.json` y `/api/v1/openapi.yaml`, y visor HTML interactivo
  autohospedado en `/api/docs` (sin CDNs externos, con CSP estricta).
- **Tokens personales *self-service* (`/api/v1/auth/tokens`):** emisión, listado
  y revocación (`DELETE /api/v1/auth/tokens/{id}` y `current`) acotados al rol
  vigente del usuario autenticado, con revocación automática en cascada al
  deshabilitar o eliminar cuentas.
- **Panel web (*Ajustes → API y CLI*):** gestión de API tokens (admin y
  personales), comando listo para copiar `bdrctl login` y enlaces directos a
  `/api/docs`, `openapi.json` y `openapi.yaml`.
- **SDK Go (`packages/bdrclient`) y CLI multiplataforma `bdrctl` (`cmd/bdrctl`):**
  perfiles locales `0600`, login por token o interactivo (email + contraseña +
  TOTP), formatos `table`/`wide`/`json`/`yaml`/`-q`, seguimiento en vivo por
  SSE (`jobs watch`), terminal remota interactiva por WebSocket (`bdrctl
  shell`), comando genérico `bdrctl api` y autocompletado; integrado en el
  pipeline de releases para las 6 plataformas.

### Corregido

- **RBAC `viewer`:** `GET` en `/api/v1/admin/backup-plans`, `/admin/groups`,
  `/admin/vmware/instances` y `/admin/vmware/plans` pasa a exigir permiso
  `"read"` en lugar de `"operate"`.

## [0.27.7] - 2026-12-17

### Corregido

- **Proxmox (`nbdConnect`): activación automática de volúmenes LVM-thin
  inactivos** (`Could not open '/dev/pve/vm-102-disk-0': No such file or
  directory`): cuando una VM está apagada (o recién creada por `qm create`),
  Proxmox mantiene sus LVs desactivados. Ahora `nbdConnect` activa el LV con
  `lvchange -ay -Ky <vg>/<lv>` si `/dev/<vg>/<lv>` no existe, espera a que
  aparezca el nodo de dispositivo y lo desactiva (`lvchange -an`) al cerrar.

## [0.27.6] - 2026-12-17

### Corregido

- **Cross / VMware vTPM (`spec.vmProfile`):**
  - `VirtualMachineDefaultProfileSpec` selecciona la política por defecto del
    datastore (no cifrada), por lo que pasarla junto a `CryptoSpecEncrypt`
    sin dispositivo de seguridad provocaba el rechazo
    `A specified parameter was not correct: spec.vmProfile`.
  - Nuevo `AttachTPM` en tres etapas: (1) `AddTPMDevice` directo (flujo
    nativo de vCenter 7.0 U2+/8/9 que auto-cifra el VM Home sin requerir
    `"VM Encryption Policy"` ni licencia Enterprise Plus), (2) `ReconfigVM`
    combinado `CryptoSpecEncrypt` + `VirtualTPM`, y (3) `EncryptVM` con
    política SPBM resuelta dinámicamente (`VirtualMachineDefinedProfileSpec`
    vía `govmomi/pbm`) + `AddTPMDevice`.
  - `restoreNew` usa `AttachTPM` y en caso de fallo destruye la VM antes de
    limpiar el directorio del datastore.

## [0.27.5] - 2026-12-17

### Corregido

- **Proxmox (`nbdConnect`): acceso directo a volúmenes `raw` / LVM-thin / ZFS
  sin `qemu-nbd` ni `/dev/nbdN`** (`E_VM_NBD: no free /dev/nbdN`): cuando el
  volumen es un dispositivo de bloque `raw` (LVM-thin, ZFS zvol) o un fichero
  `.raw`, se abre directamente sin pasar por `qemu-nbd` ni requerir el módulo
  `nbd` del kernel (evitando también conflictos de file-lock de QEMU). Para
  `qcow2` u otros formatos que sí usan `qemu-nbd`, se verifica `/sys/block/nbdN/pid`,
  se aplica fallback `--image-opts ...,file.locking=off` en solo lectura si hay
  lock de QEMU y se propaga el error real de `qemu-nbd`.

## [0.27.4] - 2026-12-17

### Corregido

- **Migraciones directas: validación fail-fast de agente `offline` / `busy`**:
  antes de encolar cualquier migración (`pveVMMigrate`, `vmwareVMMigrate`,
  `agentMigrate`), el plano de control rechaza con `409 E_AGENT_OFFLINE` o
  `409 E_AGENT_BUSY` si el agente origen o destino está desconectado o ya
  tiene un job activo (evitando que el receptor quede esperando en `1%`).
- **Migraciones directas con un mismo agente (`srcAgent == dstAgent`)**:
  cuando origen y destino comparten agente (p. ej. VMware → Proxmox usando el
  propio agente PVE, o migración dentro del mismo Proxmox entre storages), se
  encola un **único job** (`CapabilityMigrateLocal`) con `io.Pipe` local en
  memoria en vez de dos jobs en cola que se bloqueaban entre sí.
- **Relay de migración (`bdr-control`) + Caddy**: `GET .../pull` espera al
  emisor con timeout explícito (`504 E_TIMEOUT` y cancelación del job si no
  llega), envía `Cache-Control: no-store, no-transform` y `Content-Encoding:
  identity`, y `deploy/Caddyfile` desactiva `encode`/`flush_interval` sobre
  `/api/v1/agent/migrate-streams/*`. Además `MIGRATE_PVE_RECV` emite progreso
  cada 30 s mientras espera al emisor para mantener vivo el lease.

## [0.27.3] - 2026-12-17

### Corregido

- **Cross: el requisito de perfil del ReconfigVM de cifrado era inválido**
  (`spec.vmProfile` persistente): el spec usaba el tipo BASE
  (`VirtualMachineProfileSpec` abstracto sin campos), que hostd no acepta.
  El subtipo correcto es **`VirtualMachineDefaultProfileSpec`** (aplicar la
  policy de VM predeterminada — la "VM Encryption Policy" creada
  automáticamente al habilitar el key provider). Existen además
  `VirtualMachineDefinedProfileSpec` (policy id explícito) y
  `VirtualMachineEmptyProfileSpec` en govmomi para futuros usos.

## [0.27.2] - 2026-12-17

### Corregido

- **Cross: el cifrado para el vTPM seguía rechazándose** (`spec.vmProfile`):
  el ReconfigVM de cifrado debe llevar además el requisito de perfil de la
  VM (`vmProfile` con un VirtualMachineProfileSpec vacío) — vCenter aplica
  entonces la "VM Encryption Policy" predeterminada que se crea
  automáticamente al habilitar el key provider. La combinación queda:
  `CryptoSpecEncrypt{KeyId: "", ProviderId: <predeterminado>}` +
  `vmProfile: [VirtualMachineProfileSpec{}]`.

## [0.27.1] - 2026-12-16

### Corregido

- **Cross: el cifrado para el vTPM fallaba con `spec.vmProfile`**: el
  `CryptoSpecEncrypt` llevaba el KeyId vacío pero SIN el `ProviderId` — con
  Native Key Providers el KeyId va vacío (vCenter deriva la clave en el
  momento del cifrado, como hace su UI) y el proveedor se indica en
  `ProviderId`. Ahora se resuelve el key provider PREDOMINANTE y se envía en
  el spec. Además el gofmt de los ficheros de migración (v0.26/v0.27) queda
  aplicado para el CI.

## [0.27.0] - 2026-12-16

### Añadido

- **Migración directa VMware (ESXi / vCenter) → Proxmox** sin pasar por el
  storage de backup (`MIGRATE_VMWARE_PVE_SEND` + `MIGRATE_PVE_RECV`,
  capacidad `migrate:vmware-pve:v1`): lee los discos vía NFC, sintetiza la
  topología Proxmox (`synthesizeVMwareToPVE`) y transmite en streaming
  comprimido (`zstd` + omisión de bloques a cero + SHA-256) por el relay en
  memoria de `bdr-control`. Incluye asistente **«Migrar a Proxmox»** en el
  panel de VMware.
- **Migración P2V directa desde equipos físicos (agente Windows/Linux) hacia
  Proxmox o VMware** sin pasar por el storage de backup
  (`MIGRATE_PHYSICAL_PVE_SEND` y `MIGRATE_PHYSICAL_VMWARE`, capacidades
  `migrate:physical-pve:v1` / `migrate:physical-vmware:v1`): captura los
  discos fijos en caliente (Windows VSS + bitmap NTFS; Linux block device),
  aplica el ajuste de arranque P2V (`finalizeP2VDiskBoot` para GPT/EFI) y
  crea la VM destino con las NICs desconectadas por defecto para evitar
  conflictos de IP. Incluye asistente **«Migrar (P2V)»** en la página de
  Equipos (`/agents`).

## [0.26.0] - 2026-12-16

### Añadido

- **Migración directa de VMs Proxmox → VMware (ESXi / vCenter)** sin pasar
  por el storage de backup (`MIGRATE_PVE_VMWARE`, capacidad
  `migrate:pve-vmware:v1`): el agente del nodo Proxmox origen lee los discos
  vía `qemu-nbd` y hace streaming directo al datastore HTTP destino con
  credenciales efímeras (`role=target`), cálculo de SHA-256 al vuelo, creación
  de la VM destino y limpieza automática del datastore ante fallo o cancelación.
- **Migración directa de VMs Proxmox → Proxmox** sin pasar por el storage de
  backup (`MIGRATE_PVE_SEND` / `MIGRATE_PVE_RECV`, capacidad
  `migrate:pve-pve:v1`): nuevo protocolo `packages/migratestream` con
  compresión `zstd`, omisión de bloques de ceros (preservando
  thin-provisioning) y verificación SHA-256 por disco, conectado a través de un
  relay en memoria en `bdr-control` (`io.Pipe`, 0 bytes en disco) con
  cancelación coordinada entre emisor y receptor.
- **Asistente de migración directa en el panel web de Proxmox**: permite
  migrar VMs QEMU hacia VMware o hacia otro Proxmox en modo frío (`shutdown`,
  dejando la VM origen apagada) o `snapshot` (clonación sin corte), sin
  eliminar nunca automáticamente la VM origen.

## [0.25.13] - 2026-12-16

### Corregido

- **Cross: el pre-vuelo del vTPM usaba `GenerateKey`, que NO aplica a Native
  Key Providers** (`A specified parameter was not correct: keyProvider.id` —
  y con el proveedor explícito, `Cannot generate keys with native key
  provider`): las claves de las VMs con vTPM sobre NKP las deriva vCenter
  internamente. Flujo corregido según el API de vSphere: pre-vuelo que
  comprueba que existe key provider PREDOMINANTE (GetDefaultKmsCluster) y,
  tras crear la VM, cifrado con `CryptoSpecEncrypt{KeyId: ""}` (vCenter
  deriva la clave del proveedor predeterminado — el mismo flujo que la UI de
  vCenter al añadir vTPM a una VM) y a continuación el ReconfigVM del
  dispositivo vTPM.

## [0.25.12] - 2026-12-16

### Corregido

- **Cross: el dispatch ya no lee el manifiesto del storage desde el
  servidor** (`no se pudo leer el manifiesto del punto: Service is unable to
  handle request` — algunos S3-compatibles rechazan los GET del plano de
  control aunque el agente acceda sin problema). El proveedor de origen se
  determina por CATÁLOGO (`rp.Kind`: vmware | vm | image | lxc) y el agente,
  que ya lee el manifiesto por su cuenta, sigue validando y emitiendo los
  avisos que dependen del contenido (SO invitado, RDM, firmware real) en el
  resultado del job.

## [0.25.11] - 2026-12-16

### Corregido

- **Cross: el pre-vuelo del vTPM pedía `GenerateKey` sin indicar el key
  provider** y los vCenter modernos exigen el proveedor EXPLÍCITO
  (`A specified parameter was not correct: keyProvider.id`). Ahora se usa el
  key provider marcado como PREDOMINANTE (GetDefaultKmsCluster); si no hay
  ninguno, el error pide marcarlo en el vCenter
  (Datastores → Key Management → Set as default).

## [0.25.10] - 2026-12-16

### Añadido

- **Panel VMware: editar y eliminar instancias**. Cada tarjeta de instancia
  muestra botones Editar/Eliminar (además del test de conexión). La edición
  prellena nombre/URL/usuario/agent/NFC, permite cambiar contraseña (vacía =
  conservar la sellada) y CA PEM (vacía = conservar la guardada). El borrado
  pide confirmación y avisa de que los puntos de restauración registrados
  permanecen en el catálogo aunque la instancia desaparezca.

## [0.25.9] - 2026-12-16

### Corregido

- **Cross: el pre-vuelo del vTPM contra un host ESXi gestionado por vCenter
  fallaba con un error críptico** (`The request refers to an unexpected or
  unknown type`): la generación de claves (`GenerateKey`) es un método del
  gestor KMIP del **vCenter** — el host gestionado no la expone en su propio
  /sdk aunque reciba las claves distribuidas. Ahora el pre-vuelo redirige con
  un mensaje claro: restaura a través de una instancia apuntada al vCenter
  (la VM se creará en uno de sus hosts) o desmarca el vTPM. Contra vCenter,
  el error del key provider también menciona su ubicación exacta (Datastores
  → Key Management → proveedor nativo por defecto + claves generadas).

## [0.25.8] - 2026-12-15

### Corregido

- **Cross: el vTPM fallaba tras subir los discos** (`The virtual machine must
  be encrypted in order to add a Trusted Platform Module`): el flujo correcto
  en ESXi standalone es crear la VM → **cifrarla** (`CryptoSpecEncrypt` con
  una clave del key provider) → añadir el vTPM por ReconfigVM. Ahora:
  - **Pre-vuelo ANTES de subir**: se genera la clave contra el gestor
    criptográfico del host; sin key provider operativo el job aborta en
    segundos con la remediación (antes moría tras horas de subida).
  - Secuencia post-creación: cifrar → añadir vTPM, con destrucción de la VM
    y limpieza del datastore en cualquier fallo.
  - Advertencia en el log si la VM origen tenía vTPM y no se pide
    (BitLocker puede pedir su clave de recuperación).
  Requisito del operador para vTPM: key provider nativo configurado y por
  defecto en el ESXi con claves generadas.

## [0.25.7] - 2026-12-15

### Corregido

- **CRÍTICO — restore VMware: los discos restaurados se registraban con 0 MB
  y la VM no arrancaba** (`No se pueden enumerar todos los discos` /
  `DiskLib_Check: The file specified is not a virtual disk (15)`): la
  plantilla del descriptor VMDK vmfs escribía el tipo de extent ENTRECOMILLADO
  (`RW n "vmfs" "<flat>"`) cuando el formato VMDK exige el token SIN comillas
  (`RW n VMFS "<flat>"`). DiskLib rechazaba el descriptor y hostd registraba
  discos de capacidad 0 aunque el flat se subiera byte-exacto. El formato
  canónico se ha tomado del generador de VMDK del propio govmomi
  (`RW n VMFS "<flat>"` + `ddb.virtualHWVersion` + geometría calculada con
  tope 16383 cilindros). Golden test del formato.
  Afecta a las tres vías que suben discos por datastore HTTP: restore new,
  restore in_place y cross (la fase 6 "validada E2E" no llegó a validar la
  enumeración de discos — detectado en el primer cross real con
  `vmkfstools -i` y `DiskLib_Check`).
- **Cross: la elección de firmware UEFI/BIOS del asistente se ignoraba**:
  `CreateVMFromManifest` leía el firmware de `RestoreHints` (vacío en
  manifiestos v1 de Proxmox) y caía a BIOS. Ahora el bloque vmware
  sintetizado manda sobre los hints.

## [0.25.6] - 2026-12-15

### Corregido

- **Cross: la VM restaurada no se creaba por una ruta de datastore inválida**
  (`Invalid datastore path '[] 105-vmw/105-vmw.vmx'`): al resolver el
  datastore por VALOR desnudo de MoRef (lo que envía el asistente desde el
  inventario), el objeto de govmomi quedaba sin `InventoryPath` y
  `ds.Path()` componía `[] ruta` — hostd lo rechaza. La subida de discos no
  fallaba porque `Datastore.Upload` usa un service ticket que resuelve por
  API. Ahora el resolver obtiene el nombre real por PropertyCollector y
  devuelve el objeto del FINDER (con `InventoryPath` correcto). Test sim que
  exige `Path() == "[<nombre>] ruta"`.
- **Metadatos de versión**: los binarios de v0.25.5 se auto-reportaban como
  0.25.4 (la etiqueta saltó sin bump de `packages/version`). Corregido aquí;
  tras actualizar a 0.25.6 la notificación de actualización desaparece.

## [0.25.5] - 2026-12-15

### Corregido

- **Cross: la subida de discos grandes moría con el timeout del cliente**
  (`Client.Timeout exceeded while awaiting headers` a los 5 min): el Timeout
  global del HTTP client de govmomi cubre el INTERCAMBIO COMPLETO —con el
  cuerpo—, así que un disco de 32 GiB no cabe en ningún timeout fijo. La
  subida al datastore desactiva el timeout durante la transferencia (se
  restaura al salir; la cancelación real viaja en el ctx y el flujo es
  secuencial).
- **Progreso del restore sin inundación**: el lector de blobs avisaba por
  MiB leído (cientos de eventos por disco). Ahora el ritmo está acotado
  (2 s / 64 MiB) sin afectar a la verificación SHA-256 por blob
  (`TestDiskBlobReaderThrottlesProgress`).

## [0.25.4] - 2026-12-15

### Corregido

- **Cross: el datastore destino de ESXi 9 no se resolvía** (`el datastore
  destino "6b200a04-…" no existe`): el inventario serializa el VALOR del
  MoRef y en ESXi 9 es un UUID sin el prefijo `Datastore:`; la resolución
  lo trataba como nombre. Ahora `datastoreByMoRef` resuelve MoRef completo,
  valor desnudo del MoRef (validando su existencia por PropertyCollector) y
  nombre de inventario como fallback — test contra vcsim
  `TestDatastoreByMoRefAndName`.
- **El asistente cross rechazaba UEFI** (`firmware inválido: "uefi"`): el
  servidor solo aceptaba `efi|bios` y el asistente envía `uefi`. Ahora se
  normaliza el alias en el dispatch.

## [0.25.3] - 2026-12-15

### Corregido

- **Restore cross: el sello del manifiesto fallaba siempre** (`E_VMWARE_VERIFY:
  el manifiesto ha sido alterado`): la vía cross mutaba el manifiesto
  (síntesis del bloque vmware) ANTES de verificar el sello SHA-256, así que
  la verificación se hacía sobre un manifiesto ya modificado y nunca
  cuadraba. Ahora la verificación de integridad y la validación van primero
  y la síntesis después (test de regresión `TestCrossManifestSealOrder`).
- **Selector de firmware en el asistente cross hacia VMware**: los
  manifiestos v1 de Proxmox no declaran firmware y caían a BIOS, de modo que
  el vTPM se rechazaba siempre (`el vTPM exige firmware EFI`) sin forma de
  elegir UEFI. Ahora el asistente pregunta UEFI/BIOS (por defecto UEFI), el
  servidor lo valida y lo traspasa al agente, que lo aplica en la síntesis;
  activar el vTPM sube automáticamente a UEFI y con BIOS el vTPM queda
  deshabilitado.

## [0.25.2] - 2026-12-15

### Añadido

- **Panel Proxmox: selector de storage/volumen al restaurar en modo new**
  (VM y LXC): elige dónde se crean los discos —y efidisk0/tpmstate0—,
  poblado con los storages del nodo y su espacio libre. Vacío = el storage
  original del manifiesto (comportamiento anterior). El backend ya remapeaba
  todos los discos al storage elegido (`buildNewVMCreatePlan`); ahora es
  alcanzable desde el panel, con pre-vuelo de espacio sobre el storage
  elegido.

## [0.25.1] - 2026-12-15

### Corregido

- **Panel: el botón «Cruce» faltaba en los puntos de VM de Proxmox** (`kind
  "vm"`): la restauración cross estaba cableada solo para puntos de imagen y
  VMware, y los puntos Proxmox —el caso de uso principal VMware→Proxmox—
  mostraban únicamente el enlace "restaurar en Proxmox". Ahora el botón
  aparece junto a él (LXC sigue excluido del cross).

## [0.25.0] - 2026-12-15

### Añadido

- **Restauración cross-hipervisor: VMware ↔ Proxmox ↔ físico (fase C1-C3)**.
  Los tres proveedores capturan contenido de disco raw, así que la
  restauración cruzada comparte la vía de escritura y sintetiza la topología:
  - **VMware → Proxmox**: `RESTORE_VM` en el agente del nodo PVE acepta
    manifiestos v2 de VMware y sintetiza el bloque `VM` (firmware
    EFI/SeaBIOS con efidisk0, Secure Boot pre-cargado, vTPM opcional,
    bus sata/scsi/virtio, NICs con `link_down`, orden de arranque).
  - **Proxmox → VMware** y **imagen física/VSS → VMware**: `RESTORE_VMWARE`
    acepta manifiestos v1 (`kind=vm` con su `qm config`, y `kind=image` con
    restore hints) y sintetiza el bloque vmware (controladora elegida por el
    operador — LSI Logic SAS / Paravirtual / SATA, con soporte real de
    `pvscsi` en el ConfigSpec —, NICs con MACs nuevas desconectadas, vTPM
    opcional bajo EFI) reutilizando íntegra la vía restore-new (datastore
    HTTP + `CreateVM_Task`).
  - **Endpoint unificado `POST /api/v1/admin/restore/cross`**: el servidor
    lee el manifiesto del punto, valida la combinación origen→destino
    (rechazo explícito de LXC y del `in_place` entre proveedores), genera
    advertencias de compatibilidad (drivers, vTPM/BitLocker, NVRAM/EFI,
    activación de Windows, discos RDM excluidos) y despacha el job. El
    payload VMware usa como instancia el DESTINO (credenciales por rol sin
    cambios).
  - **Asistente unificado en el panel** (*Puntos de restauración → «Cruce»*):
    elige destino (instancia VMware o PVE), pregunta controladora/bus de
    disco con recomendaciones según el SO invitado, selector de
    **datastore** (del inventario VMware, con espacio libre) y de
    **storage/volumen** (de `pvesm` del nodo), y muestra las advertencias
    antes de lanzar y las del servidor al confirmar.
  - Tests: síntesis en ambos sentidos con manifiestos sintéticos, rechazos
    y despacho del endpoint (incluye advertencias y campos del payload).

## [0.24.1] - 2026-12-14

### Añadido

- **Atribución legal del proveedor VMware**: `THIRD_PARTY_NOTICES.md` cubre
  **govmomi v0.56.2** (Apache-2.0, con la nota de que la licencia no concede
  derechos de marca) y `NOTICE` lista VMware ESXi/vCenter como software usado
  mediante API, junto a un aviso de marcas (uso nominal descriptivo, sin
  afiliación ni aval). `docs/vmware.md` añade la sección «Licencias y marcas»
  con las reglas de uso de los nombres. README y web pública actualizados con
  el proveedor VMware. Verificado por `scripts/check-third-party-notices.sh`
  en CI (RNF-12): una dependencia nueva sin aviso no llega a release.

### Corregido

- **Panel VMware: el campo CA PEM aparecía invertido** — se mostraba solo
  cuando la validación TLS estaba DESMARCADA (donde no sirve de nada) y se
  ocultaba cuando estaba activada (donde es necesaria). Ahora la CA se pide
  con la validación activada, y al desmarcar la validación se advierte
  explícitamente de que la conexión no verificará el certificado (modo
  laboratorio).
- **Placeholder del panel restaurado**: los commits de fase 9/0.24.x habían
  sobrescrito `apps/server/internal/webui/out/index.html` (que en el repo
  debe ser un placeholder mínimo, nunca un export compilado de Next) con el
  export compilado, que referencia chunks `/_next/` inexistentes en un
  checkout limpio — el test `TestPlaceholderNotCompiledExport` lo detectó en
  CI. Además, gofmt aplicado a los ficheros del proveedor VMware con deriva
  acumulada de las fases 2-8.

## [0.24.0] - 2026-12-14

### Añadido

- **Proveedores VMware (fases 1-7/10 - ESXi standalone y vCenter vía govmomi)**:
  - Nuevo cliente vSphere en el agente (`apps/agent/internal/jobs/vmware`):
    conexión HTTPS con verificación TLS por defecto y CA privada opcional,
    detección del tipo de instancia (`esxi` | `vcenter`), cierre de sesión
    garantizado, semáforo NFC por host (`max_concurrent_nfc`, defecto 2) y
    catálogo de errores `E_VMWARE_*` con detección explícita del ESXi
    gratuito (`E_VMWARE_LICENSE_RESTRICTED`).
  - Nuevos tipos de job `VMWARE_TEST` / `VMWARE_INVENTORY` /
    `BACKUP_VMWARE` / `RESTORE_VMWARE` (los agentes sin el proveedor
    responden `E_JOB_TYPE` como el resto de motores). Fase 1 cablea
    `VMWARE_TEST` de punta a punta.
  - **Negociación de capacidades**: el agente anuncia sus motores en el
    heartbeat (`capabilities`, p. ej. `vmware:v1`); el servidor rechaza
    asignar jobs VMware a agentes sin la capacidad (y consume con
    `E_AGENT_CAPABILITY` el job ya encolado, como red de seguridad).
  - **Credenciales efímeras**: las contraseñas de VMware no viajan en los
    payloads (se persisten selladas con secrets.Box); el agente las obtiene
    por `GET /agent/jobs/{job_id}/vmware-credentials?role=source|target`,
    vinculado al job activo del agente autenticado (rol `target` solo para
    el restore, preparación cross-vCenter).
  - **API de administración** `/api/v1/admin/vmware/instances`: CRUD de
    conexiones (HTTPS obligatorio salvo loopback, CA PEM opcional,
    `verify_tls`, agente vinculado) y disparo de la prueba de conexión;
    el resultado del `VMWARE_TEST` actualiza el estado y la ficha del
    producto de la instancia.
  - **Inventario completo (fase 2)**: job `VMWARE_INVENTORY` vía
    PropertyCollector — datacenters, clústeres (HA/DRS), hosts, VMs
    (MoRef/UUIDs, hardware, firmware, Secure Boot, vTPM, CBT, VMware Tools,
    discos con backing/thin/RDM/mode, controladoras, NICs con dvpg resuelto
    por UUID de switch, snapshots existentes), datastores y redes. El
    inventario viaja gzip+base64 en el resultado del job y queda cacheado
    por instancia (`GET /admin/vmware/instances/{id}/inventory`). Los
    discos no respaldables (RDM, raw) se marcan `supported=false` con su
    motivo: nunca se ignoran en silencio.
  - **Manifiesto v2 (fase 3)**: `schema_version: 2` con `provider: vmware`,
    metadatos completos de la VM (identidad MoRef/UUIDs, hardware,
    firmware/Secure Boot/vTPM/cifrado, origen, controladoras, redes, discos
    con su backing) y estructura de cadena incremental CBT (`backup_type`,
    `chain`, `changed_ranges`, `change_ids`). La v1 queda inmutable: sigue
    validando igual y los lectores antiguos rechazan la v2 por
    `schema_version`. Esquema JSON `docs/esquemas/manifest-v2.schema.json`
    con test de cobertura de campos.
  - **Mapeo inventario→manifiesto** (`vmware/mapping.go`): conversión pura
    de `VMwareVM` a manifiesto v2, con discos respaldables índice a índice y
    exclusión explícita de los no respaldados.
  - **Backup completo de VM apagada (fase 4)**: job `BACKUP_VMWARE` vía
    lease NFC de exportación (`ExportVm`) con semáforo por host
    (`max_concurrent_nfc`), renovación periódica del lease, liberación
    garantizada (Complete/Abort) y flujo streaming de punta a punta:
    NFC → decodificador VMDK `streamOptimized` (grains zlib con memoria
    acotada y huecos rellenados a cero) o raw → motor común de segmentación
    (runs dispersos, ceros, SHA-256) → destino S3/filesystem/SMB →
    manifiesto v2 sellado. Reanudación incremental y prefijo de limpieza en
    fallo heredados del motor. La VM debe estar apagada (el backup en
    caliente llega en fase 5) y la identidad se valida contra el
    `instance_uuid` del payload. El resultado registra el restore point
    kind `vmware` con sus metadatos (borrado y verificación en reposo
    soportados). Los tests E2E usan fixtures `streamOptimized` reales
    (writer oficial de govmomi); el checkpoint en laboratorio ESXi real
    queda pendiente antes de dar por validada la ruta NFC (Fase 0).
- **Checkpoint de laboratorio ESXi real (Fase 0/4, validado contra ESXi
  9.1.0 standalone)** con hallazgos que ya están corregidos en el producto:
  - `SessionIsActive` de govmomi no funciona contra ESXi standalone
    (solo vCenter): el reuso de conexión usaba `currentSession` (fiable en
    ambos) — antes, un segundo `Connect` cerraba y reconectaba la sesión
    invalidando los objetos govmomi capturados (`NotAuthenticated`).
  - Certificados autofirmados de ESXi sin IP SANs: la conexión por IP
    verifica TLS por **pinning de huella** (`thumbprint` en la instancia y
    en las credenciales efímeras, SHA-1/SHA-256, sin desactivar la
    verificación).
  - El lease NFC en ESXi standalone no expone el device key numérico (usa
    rutas tipo `/5/ParaVirtualSCSIController0:0`): el mapeo disco↔dispositivo
    se hace por orden de device keys de la VM.
  - Las URLs NFC traen host comodín (`https://*/ha-nfc/…`): se sustituye por
    el host real antes de descargar.
  - **Confirmado**: ESXi sirve el disco de una VM apagada por NFC en formato
    **raw** (tamaño virtual exacto); el decodificador `streamOptimized`
    cubre el caso con snapshots (validado con roundtrip).
  - Tests de laboratorio opt-in (`BDR_VMWARE_LAB_*`) con credenciales solo
    por entorno, nunca en el repositorio: conexión, inventario, probe NFC y
    **backup E2E real** (GetVM → manifiesto v2 → NFC → segmentación →
    destino filesystem → sello y verificación de blobs).
  - **Backup de VM en producción (fase 5)** — modos de consistencia explícitos:
    `cold` (VM apagada), `shutdown` (apagado limpio con VMware Tools →
    captura → arranque, con política `on_shutdown_fail=poweroff` que
    declara crash_consistent si no hay Tools), `snapshot` (encendida,
    snapshot BDR crash-consistent) y `quiesce` (encendida, quiescing →
    filesystem_consistent, con política `on_quiesce_fail`). Nivel de
    consistencia REAL estampado en el manifiesto — nunca se presumen.
  - **Ciclo de vida de snapshots BDR** (`vmware/snapshot.go`): prefijo
    `bdr-vmware-snap-*`, eliminación garantizada con consolidación,
    detector de huérfanos de intentos caídos (con margen de gracia para no
    tocar jobs en curso) y NUNCA se alteran snapshots ajenos. El borrado es
    por MoRef del snapshot (el nombre puede resolver duplicados).
  - **Hallazgos de lab incorporados**: `ExportSnapshot` y el export NFC de
    VMs encendidas no están soportados en ESXi standalone — el flujo hot
    standalone es el modo `shutdown`; `snapshot`/`quiesce` quedan para
    vCenter (con fallback documentado). El error de VMware Tools ausente se
    mapea a `E_VMWARE_QUIESCE`.
  - **Restore new (fase 6, validado E2E contra ESXi real)**: job
    `RESTORE_VMWARE` modo `new` — los discos se suben al datastore por la
    **API HTTP del datastore** (descriptor vmfs + flat en streaming directo
    desde los blobs del destino, sin OvfManager — degradado en standalone —
    y sin ficheros temporales locales) y la VM se crea con `CreateVM_Task`
    aplicando la topología REAL del manifiesto en un solo spec: controladoras
    originales con sus buses, discos en su unidad, CPU/RAM, firmware y NICs
    con MAC nuevas y desconectadas por defecto. Verificación post-restore
    opcional (relectura por NFC, duplica el RTO) y limpieza garantizada:
    restore idempotente por nombre (destruye VM y directorio del datastore
    de un restore anterior), fallo → destruye la VM parcial. Confirmado en
    lab: ciclo completo backup 2 GiB → restore → VM verificada (4 min).
  - **Restore in_place (fase 7)**: `RESTORE_VMWARE` modo `in_place`
    sobrescribe los discos de una VM **existente** conservando su identidad
    (MoRef, hardware, NICs, MAC). Los VMDK restaurados se suben en streaming
    al mismo datastore y directorio de cada disco original (nombres
    `bdr-restore-*`) y se aplican en **una única `ReconfigVM_Task` atómica**:
    detach de los discos actuales conservando sus ficheros + attach de los
    nuevos con la misma controladora y unidad. Si la reconfiguración falla,
    la VM queda intacta (rollback verificado) y se limpian los ficheros
    nuevos; al éxito se borran los VMDK antiguos (descriptor + `-flat`) y,
    opcionalmente, se verifica y se enciende. Requisitos explícitos:
    `confirm_destructive=true`, misma topología de discos, `target_vmid`
    válido y **sin snapshots** (una cadena referenciada no se puede
    sustituir sin corromperla: se pide consolidar). Los discos no
    respaldables (RDM/raw) no se tocan. Reintento idempotente por disco
    (limpia restos previos). Además, **bloqueo anti-concurrencia**: el
    servidor rechaza con `E_VALIDATION` un backup/restore mientras otro job
    VMware opera sobre la misma VM.
  - **Backup incremental CBT (fase 8)**: job `BACKUP_VMWARE` con
    `backup_type=incremental` encadenado al último punto de la VM en el
    MISMO destino.
    - `QueryChangedDiskAreas` con el ChangeId persistido en el manifiesto
      padre (vía `methods.QueryChangedDiskAreas`, sin exigir un snapshot
      base vivo) y rangos alineados a frontera de segmento (16 MiB).
    - El incremental **cubre cada disco completo**: los segmentos no
      modificados heredan stream y blob del padre; los modificados se
      re-capturan. `VerifyStructure` y el restore funcionan por punto sin
      reconstruir cadenas; `changed_ranges` documenta los rangos nuevos y
      `chain` declara base/padre/secuencia (profundidad máx. 64, sin ciclos).
    - ChangeIds del nuevo punto leídos de la config congelada del snapshot
      BDR activo; con VM apagada, snapshot temporal solo-lectura si hace
      falta. Guardas de identidad (instance/bios UUID), topología (device
      keys y tamaños) y ChangeIds del padre.
    - **Degradaciones declaradas, nunca silenciosas**: sin CBT posible
      (licencia, hardware, snapshots ajenos), sin snapshot de referencia,
      padre sin ChangeIds o con ChangeId reseteado → backup full con
      `cbt_fallback=<motivo>` en el resultado y el panel. Los errores de
      conexión/auth abortan; un fallo CBT degrada.
    - Ahorro honesto y documentado: solo subida/espacio (por NFC el disco
      se lee entero; el SHA-256 lineal por disco se recalcula siempre).
    - **Protección de cadena**: borrar un punto base/padre con
      descendientes se rechaza (`E_VALIDATION`); borrar un incremental solo
      libera sus blobs exclusivos (los de `changed_ranges` no referenciados
      por otros puntos), y sin certeza se borra solo el manifiesto (los
      blobs quedan como huérfanos seguros antes que romper otra cadena).
  - **Clasificación de faults tipados (fase 8)**: el detalle SOAP de ESXi
    trae el fault como valor (no puntero) y el switch de tipos de govmomi no
    estrecha la variable — la clasificación se normaliza con reflect:
    `ManagedObjectNotFound` → `E_VMWARE_VM_NOT_FOUND` (un moref borrado no
    es un problema de conexión), `InvalidLogin` → auth, `RestrictedVersion`
    → licencia. Antes caían en `E_VMWARE_CONNECTION` por texto.
  - **Endpoint de backup VMware reparado (fase 9)**: la ruta
    `POST /admin/vmware/instances/{id}/vms/{moref}/backup` existía con una
    discrepancia router/handler (4 vs 3 segmentos) que la dejaba en 404
    desde la fase 4; ahora el moref llega por ruta (con soporte de barras
    para vCenter) o por cuerpo (`vm_moref`). Cubierto con test E2E.
  - **Planes programados y RPO (fase 9)**: `VMwarePlan` (modelo plano como
    SQL: cron, timezone, ventana, `backup_type` full/incremental,
    consistencia, retención, `rpo_hours`) con API
    `/admin/vmware/plans` (CRUD + run now), lanzamiento por el programador
    con bloqueo anti-concurrencia y alertas `rpo_breached` por VM con
    auto-resolución. `buildVMwareBackupPayload` comparte la resolución de la
    cadena incremental entre el disparo manual y el programado.
  - **Panel VMware (fase 9)**: página `/vmware` — instancias (alta, prueba,
    inventario), VMs con estado/discos/CBT, backup manual (full/incremental,
    consistencia, retención), planes programados (run now, borrado), puntos
    de restauración VMware con badges de cadena (full/incremental #n,
    consistencia, verificación) y asistente de restauración (VM nueva o
    in situ con confirmación destructiva).
  - **Cross-vCenter y Break-Glass (fase 10)**: restore cross-instancia
    documentado y validado en contrato; `DiscoverStorageManifests` incluye
    el namespace `vm/` (los puntos VMware ya son descubribles por la ISO de
    rescate sin plano de control, con deduplicación entre namespaces).
    Nueva documentación `docs/vmware.md` (alcance, consistencia, CBT y sus
    límites honestos, restore, retención de cadena, break-glass,
    limitaciones y fase 11 futura).
  - **Suite de laboratorio opt-in (fase 10)**:
    `TestLabVMwareIncrementalBackup` (full con ChangeIds → incremental
    encadenado o degradación declarada), `TestLabCBTEnable`,
    `TestLabCBTQueryChangedAreas` — se activan solo con
    `BDR_VMWARE_LAB_*` y se saltan en CI.

## [0.23.2] — 2026-12-14

### Corregido

- **Re-login con OTP fallaba con 403 E_CSRF**: tras cerrar sesión, el
  nuevo login de una cuenta con TOTP pedía el código pero el POST
  `/auth/mfa` iba sin la cabecera `X-CSRF-Token` — el CSRF de la sesión
  recién creada solo se persistía al FINAL del flujo, después del
  segundo factor. Ahora se guarda al entrar en el paso OTP y se envía
  en la verificación. Verificado end-to-end con Playwright: alta TOTP →
  consola → logout → re-login con OTP → consola (4/4 PASS).

## [0.23.1] — 2026-12-14

### Corregido

- **Un usuario nuevo sin TOTP configurado no podía entrar**: el login por
  cuenta mostraba el paso de verificación OTP a TODA sesión recién creada
  (todas nacen con `mfa_passed=false`, tengan o no segundo factor) — el
  usuario quedaba bloqueado pidiéndole un código que no podía tener.
  El paso OTP ahora solo aplica a cuentas que YA tienen TOTP activado.

### Añadido

- **Alta obligatoria de TOTP en el primer login**: una cuenta sin segundo
  factor entra, pero antes de la consola el panel le fuerza la
  configuración — secreto/URI para la app de autenticación, verificación
  del código de 6 dígitos y códigos de recuperación (se muestran una
  sola vez). El servidor ya señalaba el estado (`mfa_setup_required`);
  ahora el panel lo honra también al restaurar una sesión recargada.
  Verificado end-to-end con Playwright: alta → verificación → códigos →
  consola, y re-login pidiendo el código de la app.

## [0.23.0] — 2026-12-14

### Añadido

- **Gestión de usuarios en el panel** (Ajustes → Usuarios y acceso): el
  backend lo soportaba desde la primera versión pero no había interfaz.
  Ahora, desde el panel y con rol admin: alta de cuentas con rol
  (Administrador / Operador / Lector), cambio de rol en línea,
  habilitar/deshabilitar cuentas, **reset de contraseña** y borrado con
  confirmación. Protecciones: no puedes cambiar el rol, deshabilitar ni
  borrar tu propia cuenta desde la fila propia.
- **Reset de contraseña por el admin en la API**
  (`PATCH /admin/users/{id}` con `password`): valida la política,
  actualiza el hash y **revoca las sesiones activas de esa cuenta**
  (mismo criterio que el borrado), con evento de auditoría
  `user.password_reset` diferenciado de `user.updated`.

## [0.22.0] — 2026-12-14

### Añadido

- **Panel 100 % bilingüe**: completada la traducción al español de todas
  las pantallas y modales que faltaban — alertas (~22 cadenas),
  almacenamiento (~43), puntos de restauración y sus 5 modales (~149),
  Proxmox/P2V (~97), SQL Server (~105), tarjeta de inventario del
  detalle de equipo, tarjeta de limpieza de jobs incompletos (con
  corrección del spanglish «el reattempt»), visor de escritorio remoto
  y consola de terminal. Total: ~470 cadenas nuevas.
- **Website público en inglés** (`juansoler.github.io/bdr/en/`):
  traducción completa de la página, conmutador ES/EN en la barra,
  alternates hreflang en ambos idiomas y en el `sitemap.xml`, y pulido
  de accesibilidad: estado `aria-current` en la navegación, cierre del
  menú móvil con Escape/clic fuera, anuncios `aria-live` al copiar,
  `woff2` con `tech("variations")`, enlace a GitHub y versión visibles
  también en el drawer móvil, JSON-LD con `softwareVersion` y chips del
  og-image actualizadas (imágenes VSS, Proxmox/P2V, ISO de rescate).
- **Gobernanza bilingüe con inglés canónico**: `SECURITY.md`,
  `CONTRIBUTING.md` y `CODE_OF_CONDUCT.md` en inglés; versiones españolas
  en `*.es.md` enlazadas (con la errata «Especies de credenciales»
  corregida a «Exposición de credenciales»).
- **Capturas de pantalla del panel** en el README (dashboard, equipos,
  detalle con inventario, vista móvil), generadas del panel real.

## [0.21.4] — 2026-12-14

### Añadido

- **Selector de idioma EN/ES en el header móvil**: hasta ahora solo vivía
  en el sidebar de escritorio (oculto en móvil/tablet) — no había forma
  de cambiar el idioma desde un móvil.
- **ESLint en el panel y en CI** (flat config con `next/core-web-vitals`,
  script `npm run lint`, paso nuevo en el job Panel). Con la primera
  pasada se corrigieron: dos apóstrofes sin escapar en JSX y seis
  dependencias faltantes en hooks (`exhaustive-deps`) — entre ellas,
  los mensajes de error de Settings/SQL/PostgreSQL que quedaban en el
  idioma anterior tras cambiar de idioma.

### Corregido

- Versión del paquete del panel (`apps/web/package.json`) sincronizada
  con el producto (iba 0.20.7).

## [0.21.3] — 2026-12-14

### Añadido

- **Gestión de actualizaciones con paridad en móvil**: hasta ahora, desde
  un móvil no había forma de ver ni instalar una versión nueva — el
  banner solo existía arriba (fuera del header sticky móvil) y el botón
  «Comprobar» vivía en el sidebar de escritorio. Ahora:
  - el header móvil sticky incluye una **fila compacta de actualización**
    (versión nueva + botón «Actualizar») visible incluso con scroll;
  - el **footer** muestra el estado del canal y un botón «Comprobar» en
    todas las vistas (escritorio lo tiene en el sidebar, que se oculta en
    móvil);
  - el banner superior queda solo para escritorio (sin duplicado en
    móvil).

## [0.21.2] — 2026-12-14

### Corregido

- **Test flaky en CI por dos data races en el fake S3** (`upload_s3_test.go`,
  código de test — producción no afectada): la inicialización perezosa de
  los mapas del servidor falso se hacía sin mutex (dos peticiones
  concurrentes al arranque las escribían a la vez) y el handler de partes
  respondía tras leer solo 1 MiB del cuerpo, de modo que minio-go podía
  devolver con el stream aún en vuelo y reintentarlo mientras el test
  mutaba el buffer compartido. Bajo `-race` y con pocos vCPU el detector
  lo marcaba esporádicamente y tiraba el job `go test` de Linux (los
  fallos intermitentes de `f74473d` y `404f90d`). El fake ahora
  inicializa bajo mutex y drena el cuerpo completo antes de responder,
  y el test usa un buffer propio por llamada. Cazado con iteraciones
  `-race` limitadas a 2 vCPU; fix verificado con 40 repeticiones.

## [0.21.1] — 2026-12-14

### Corregido

- **El panel no arrancaba con la CSP de 0.21.0 (regresión)**: la directiva
  `script-src 'self'` bloqueaba los scripts inline de hidratación de
  Next.js — el HTML cargaba pero la aplicación moría con «Connection
  closed». La CSP ahora se genera al arranque con un hash `sha256-…` por
  cada script inline del export compilado (índice y todas las rutas):
  sigue sin aceptar inline arbitrario ('unsafe-inline' solo en estilos),
  y con el placeholder sin compilar queda `script-src 'self'` estricto.
  El Caddyfile ya no fija una CSP estática (pisaba la dinámica del
  control); el propio binario la envía.

## [0.21.0] — 2026-12-13

### Añadido

- **Login por cuenta en el panel (cookie HttpOnly + CSRF + TOTP)**: junto
  al token de administración hay un modo *Cuenta de usuario* contra la
  API de sesiones ya existente (`/auth/login`, `/auth/mfa`,
  `/auth/logout`). La credencial ya no vive en `sessionStorage` — viaja
  en una cookie HttpOnly que el JS no puede leer, las mutaciones llevan
  `X-CSRF-Token` y el segundo factor TOTP (o código de recuperación) se
  pide en el propio panel. El bearer de administración sigue disponible
  para quien prefiera ese flujo.
- **Plantillas de comunidad**: plantillas de issue (bug con versión/
  componente/área y checklist de secretos, feature request), `config.yml`
  que deriva vulnerabilidades a Security Advisories y preguntas a
  Discussions, y plantilla de PR con checklist de pruebas + recordatorio
  DCO.

### Corregido

- **govulncheck en rojo por la stdlib de Go 1.26.11** (3 vulnerabilidades
  de `net/http`, GO-2026-xxxx con arreglo en 1.26.12): `go.mod` pasa a
  `go 1.26.12`; CI compila con la versión fijada.
- **El job Docker de CI agotaba el disco del runner**: la exportación de
  la etapa `agents` copiaba también la caché de compilación de Go
  (1.66 GB). La etapa ahora es un `scratch` solo con los 5 binarios
  (77 MB), con el compilado en un builder previo.
- **README**: el snippet de recuperación con `gh` descargaba `v0.8.1` y
  ejecutaba un fichero con otro nombre (`install.sh` vs
  `install-linux.sh`); `make build` no exportaba el panel sin
  `make web-build` previo (documentado en ambos idiomas, con pasos
  ordenados); añadidas secciones de **puertos por defecto** y de
  **verificación de releases** (SHA256SUMS, firma Ed25519 del canal y
  `gh attestation verify`).
- **Website público**: el `404.html` usaba rutas relativas (en cualquier
  URL anidada de Pages servía sin CSS y el enlace al inicio daba 404 —
  ahora rutas absolutas `/bdr/…`); el mockup mostraba una IP privada
  (ahora RFC 5737); el instalador de ejemplo de macOS apuntaba a
  `install-linux.sh`; la nota de Caddy aclara que por defecto emite
  certificado interno (`tls internal`); roadmap reordenado (1 → 1.5 →
  2 → 2b → 3 → 4) sin jerga interna de requisitos y con la fase 4
  presente; el paso de acceso al panel menciona las cuentas de usuario
  con TOTP.
- **Documentación**: `docs/README.md` ya no dice «implementación no
  iniciada» (marca la especificación como diseño vigente y remite al
  README para el estado real); `DEVELOPMENT.md` indica que su estado
  original es el de la primera vertical slice y actualiza requisitos
  (Go ≥ 1.26, Kopia 0.23.1, Node ≥ 22); `AGENTS.md` aclara que la ruta
  del archivo histórico está fuera del repo.

## [0.20.8] — 2026-12-13

### Seguridad

- **X-Forwarded-For ya no se respeta por defecto** (nuevo flag
  `--trust-proxy`): cualquier cliente podía falsear la cabecera para
  saltarse el rate-limit del login y del modo rescate, y contaminar el
  registro de auditoría con IPs inventadas. La IP real (RemoteAddr) es la
  fuente por defecto; tras Caddy/nginx se activa el flag.
- **El bootstrap del primer admin exige el token de administración**
  (`Authorization: Bearer`, el mismo `BDR_ADMIN_TOKEN` de `bdr.env`):
  antes, cualquier cliente no autenticado podía reclamar la cuenta admin
  inicial en la ventana entre el primer arranque y el bootstrap legítimo.
  Sin token configurado (solo `--dev` local) queda abierto.
- **CSRF en MFA y logout**: los handlers que autenticaban con la cookie
  sin pasar por `authorize` no comprobaban `X-CSRF-Token` — un POST
  cruzado podía completar el MFA de una sesión o cerrarla.
- **Desactivar TOTP exige la contraseña actual**: una sesión activa (o un
  XSS momentáneo) ya no puede dejar la cuenta sin segundo factor con una
  sola petición.
- **`POST /api/v1/admin/config/restore` pasa de `operate` a `admin`**:
  sobrescribe ajustes globales (webhook/SMTP/sesiones), destinos de
  almacenamiento y agentes — no era operación de operador.
- **Cabeceras de seguridad en el panel embebido** también sin Caddy
  delante: CSP sin inline-JS, `X-Frame-Options: DENY`,
  `X-Content-Type-Options`, `Referrer-Policy` (webui.Handler) y CSP
  equivalente en el Caddyfile de producción.
- **WebSockets de terminal y pantalla verifican la propiedad de la
  sesión**: un agente comprometido ya no puede inyectar frames de salida,
  error o cierre en sesiones de otros agentes (Manager y ScreenManager).
- **La URL de una instancia Proxmox en PATCH se valida igual que en
  create** (solo `https://`, `http` únicamente para bucle local): el
  update permitía degradarla a `http://` arbitrario manteniendo el token
  de API adjunto.

### Corregido

- **Instalador del servidor (`install.sh` / `install-linux.sh`)**:
  - `--public-host` ya no lo pisaba la variable `BDR_PUBLIC_HOST`
    (el argumento CLI se ignoraba);
  - `mkdir -p /etc/bdr` ahora precede a la copia de LICENCIAS (la
    instalación fresca abortaba con `set -e`);
  - los agentes se descargan de la MISMA versión que el control
    (`$DL`/tag fijado), no de la última del canal;
  - verificación SHA-256 con `sha256sum` de respaldo cuando no hay
    `shasum` (Debian minimal, PVE).
- **`scripts/build-agents.sh` abortaba siempre** con `set -e` (`[ x ] && y`
  y `$( [ x ] && echo z )`): reescrito con if/fi.
- **`scripts/package-deb.sh` producía .deb inválidos**: el miembro
  `control` se empaquetaba como directorio (`dpkg` lo rechaza), los docs
  caían en `/share/doc` en vez de `/usr/share/doc` y el campo mode del ar
  llevaba el decimal 420 en vez del octal 100644.
- **`deploy/agent/linux`**: binario instalado en `/usr/bin` (lo que
  ejecuta la unit), `useradd --user-group` (el flag `--group` es de
  adduser y no existe), `bdr-agent register` acepta `BDR_ENROLL_TOKEN`
  por entorno (los instaladores lo pasan así para no exponerlo en `ps`)
  y la unit systemd ya no usa el sandbox estricto que impedía leer discos
  crudos, `/home` o restaurar fuera del data-dir.
- **Compose**: `kopia/kopia` fijado a `0.23.1` (en vez de `latest`, que
  podía traer formatos de repo incompatibles con el Kopia embebido) y el
  job `db-backup` descarta el dump vacío cuando `pg_dump` falla (14
  fallos seguidos borraban por rotación TODOS los backups buenos).
- **Panel**: el modal de enrolamiento/reconexión generaba URLs con el
  puerto `:8080` fijo (rotas detrás de Caddy/HTTPS o en puertos no
  estándar) — ahora mismo origen; terminal y pantalla remota usan
  `API_BASE` en sus fetch/WebSocket (en desarrollo nunca llegaban al
  servidor); el banner de actualización ya no tapa el header móvil ni el
  sidebar (pasa a flujo normal); el filtro de severidad del dashboard
  (`/alerts?severidad=`) ahora se aplica; el atajo P2V conserva el punto
  de restauración (`/proxmox?restore_image=…`); la pista
  `dev-admin-token` desaparece de la pantalla de login; `v0.4`
  hardcodeado fuera del sidebar y `package.json` del panel sincronizado;
  `@horario` → `@hourly` en la ayuda cron en español (era una expresión
  inválida que rompía planes) y cabeceras «Red»/«Grupos» traducidas.

## [0.20.7] — 2026-12-13

### Corregido

- **Los planes de archivo/imagen programados nunca se ejecutaban**: `recomputeSchedule`
  —la única función que rellena `st.Schedule`— era código muerto: ningún
  tick del programador la llamaba, así que ningún plan con cron lanzaba
  jobs por sí solo. Ahora el tick recalcula las entradas de programación
  en cada ciclo (como decía su comentario), y el avance de `NextRunAt`
  para planes fuera de ventana horaria se mueve a un `Update` posterior
  (mutarlo bajo el `RLock` del `View` era una carrera con los writers).

- **Deadlock permanente del servidor al cambiar el destino de un plan**:
  `PATCH /api/v1/admin/backup-plans/{id}` con `storage_target_id` llamaba a
  `Store.View` (RLock) dentro de `Store.Update` (Lock) a través de
  `validatePlanRequest` — el `sync.RWMutex` global quedaba bloqueado para
  siempre y el proceso dejaba de responder a todo. La validación ahora
  consulta el estado de la transacción en curso.

- **El login con TOTP rechazaba todo código (y el step-up también)**:
  `handleAuthMFA` y `handleAuthStepUp` verificaban el TOTP contra el
  secreto CIFRADO (`v1:…`) en vez del secreto descifrado con la caja de
  secretos — cualquier usuario con 2FA quedaba bloqueado salvo códigos de
  recuperación, y el step-up nunca completaba.

- **Crash irrecuperable («concurrent map iteration and map write») en la
  exportación DR**: el bundle copiaba el estado con `cp := *st` (copia
  superficial que comparte los 24 mapas con el store vivo) y serializaba
  fuera del lock. Ahora se serializa DENTRO del `View` y se deserializa
  fuera; además el restore DR normaliza mapas ausentes, el decrypt
  valida la longitud del nonce (panic en `gcm.Open` con bundles
  corruptos) y `handleProxmoxStorage` ya no dereferencia un error nil con
  la API de Proxmox en error HTTP.

- **Truncado silencioso de backups de imagen ante errores de I/O o VSS**:
  cualquier error de lectura a mitad de disco (sombra VSS invalidada por
  falta de espacio, dispositivo caído) recortaba la imagen al offset del
  fallo, la sellaba como completa y el job terminaba en verde con un
  punto de restauración incompleto. La cola ilegible solo se tolera
  ahora en los últimos 16 MiB del disco (redondeo del tamaño reportado
  por Windows); cualquier otro error aborta con `E_IMAGE_CAPTURE`.

- **Corrupción de capturas VSS/NTFS con exclusiones y clúster ≠ 4 KiB**:
  si la consulta de geometría NTFS fallaba, se aplicaban las exclusiones
  por LCN asumiendo clústeres de 4 KiB — en volúmenes con clústeres
  mayores (64 KiB en discos de datos/SQL) el put a cero caía en archivos
  arbitrarios o en la MFT. Sin geometría fiable se captura el volumen
  completo sin exclusiones (máscara conservadora), como ya documentaba
  el llamador.

- **La enumeración de discos Linux no pedía metadatos de partición**:
  `lsblk -o` sin `PARTTYPE/FSTYPE/LABEL/UUID/MOUNTPOINT` hacía que
  `roleFromGUID` nunca viera el GUID ESP — ningún bare-metal restore ni
  P2V de Linux reparaba el arranque UEFI. Se piden las columnas (con
  degradación al conjunto básico en util-linux < 2.23).

- **El pegado remoto tumbaba el helper de pantalla en Windows**:
  `inputDrainSource` se construía sin asignar `clip`, de modo que el
  primer `msgClipboardSet` dereferenciaba nil y mataba `screenhelper`.

- **El bridge RFB pedía updates con la geometría desplazada 2 bytes**:
  `FramebufferUpdateRequest` escribía el ancho en `y` y el alto en
  `width`, dejando `height = 0` — Screen Sharing de macOS y el fallback
  `x11vnc` no recibían actualizaciones coherentes.

- **La comparación de versiones trataba las pre-releases como 0.0.0**:
  `selfupdate.splitVer` retornaba `[0,0,0]` para cualquier versión con
  sufijo (`-rc1`, `+build`) — el `return` saltaba antes de parsear el
  triple. Rompía los checks de actualización y provocaba `E_AGENT_OLD`
  contra agentes pre-release.

- **Las alertas por email con STARTTLS fallaban siempre y las cabeceras
  no se sanitizaban**: `c.StartTLS(nil)` falla siempre en Go (sin
  `ServerName`) y el `EHLO` enviaba `github.com/juansoler/bdr` (inválido
  por RFC 5321). Ahora: TLS con `ServerName` del host, `EHLO` derivado
  del dominio del remitente, `STARTTLS` obligatorio cuando se pide (sin
  downgrade a texto plano), dial con timeout y cabeceras `From`/`To`/
  `Subject` sanitizadas contra inyección de `\r\n`.

- **Las contraseñas de custodia de certificados SQL se exponían por la
  API de jobs**: los payloads y resultados de jobs se redactan
  (`[REDACTED]`) en las claves `*password*`/`*secret*`/`*token*` antes
  de servirlos — el listado y el detalle son legibles por el rol viewer
  y el job de custodia llevaba la contraseña de la clave privada en
  claro.

### Seguridad

- **Inyección de comandos en los instaladores generados vía cabecera
  `Host`**: sin `--public-url`, la URL del servidor se interpolaba desde
  `r.Host` tal cual dentro de comillas dobles de scripts bash/PowerShell
  que el cliente ejecuta como root/Administrator; Go acepta `$()` y
  amigos en esa cabecera. Ahora el host se valida contra un conjunto
  seguro (hostname/IP:puerto) y los valores se interpolan entre comillas
  simples con escape específico de sh/PowerShell.

- **Los secretos del servidor en Windows ya no viven en variables de
  entorno de máquina** (legibles por cualquier usuario local): el
  servicio carga `bdr.env` —con ACL restringida a SYSTEM y
  administradores mediante SID conocido (`*S-1-5-32-544`, válido en
  Windows no inglés)— con el nuevo flag `--env-file`; la instalación
  limpia las variables de máquina que dejaran instalaciones previas.

- **El plist de launchd con los secretos ya no es world-readable**:
  0600 + root:wheel en las tres variantes del instalador (el heredoc
  POSIX además XML-escapa los valores y pasa `--kopia-binary`).

### Añadido

- **`bdr-control --env-file <ruta>`**: carga KEY=VALUE en el entorno del
  proceso antes de leer ninguna variable (equivalente a
  `EnvironmentFile` de systemd); lo usa el instalador de Windows.

### CI

- **Nueva fase Windows** en CI: `go vet -unsafeptr=false` (el analizador
  marca en falso el patrón sancionado de syscalls de Windows que usa
  también `golang.org/x/sys/windows`), `go build` y `go test` completos.
- **gofmt cubre `internal/` y `cmd/`** (antes solo apps/packages/tools) y
  el job Docker verifica con `file` que cada binario de agente de la
  imagen sea de su arquitectura (el `GOOS`/`GOARCH` ausente compilaba
  todo para el host: ELF linux empaquetados como `bdr-agent-*.exe`).
- **La imagen Docker inyecta la versión** (`-X …version.Version`) en
  bdr-control y los agentes (`BDR_VERSION` desde el tag).
- Fake de Kopia de los tests compilado con Go (multiplataforma) en vez
  de scripts `#!/bin/sh` que no ejecutaban en Windows; tests de permisos
  POSIX y rutas absolutas POSIX adaptados a Windows.

## [0.20.6] — 2026-12-12

### Corregido

- **Todo backup de VM Proxmox fallaba al sellar el manifiesto (0.20.5)**: el
  selector de consistencia introdujo los valores `cold_stopped`,
  `cold_shutdown`, `quiesced` y `live_unquiesced` en el manifiesto de imagen,
  pero `Manifest.Validate` seguía aceptando solo `crash_consistent`,
  `app_consistent` y `filesystem_consistent`. El rechazo llegaba en
  `E_IMAGE_MANIFEST` al final de la captura —después de subir todos los
  discos—, dejando el job fallido tras horas de subida (p. ej. `consistency
  inválido: "cold_shutdown"` tras 610 GiB). Ahora el conjunto cerrado admite
  los siete valores, también en la ruta de restauración y verificación, y el
  esquema JSON y la documentación reflejan el enumerado real.

## [0.20.5] — 2026-12-09

### Añadido

- **Selector de consistencia en backups de VMs Proxmox encendidas (`proxmox/page.tsx`, `admin_proxmox.go`, `pve.go`)**:
  - Al lanzar un backup de una VM en ejecución desde el panel, el operador puede
    elegir entre **Snapshot en caliente (`fsfreeze` + `qm snapshot`)** o
    **Apagar VM para backup en frío (`qm shutdown` → captura → `qm start`)**.
  - En modo snapshot, `BackupVM` limpia snapshots huérfanos `bdr-snap-*`,
    comprueba que el storage disponga de al menos `10 GiB` y `10%` libres antes
    de crear el snapshot, congela/descongela con QEMU Guest Agent (`fsfreeze`),
    lee desde el volumen del snapshot (LVM-thin / ZFS) y borra el snapshot al
    terminar; si el storage no soporta snapshots o no tiene margen suficiente,
    continúa con advertencia explícita (`live_unquiesced`).

### Corregido

- **Progreso en vivo y bloqueo de VM durante la verificación bit-a-bit en `RestoreVM` (`pve.go`)**:
  - `VerifyTargetDisk` ahora reporta avance continuo (`90%..99%` con `GiB / GiB`
    verificados cada 5 s) para evitar que la restauración parezca colgada.
  - La VM destino queda bloqueada en Proxmox (`qm set ... --lock restore`)
    durante la escritura y verificación de discos, impidiendo arranques manuales
    prematuros que corrompan los segmentos antes de terminar la comprobación.
  - `nbdConnect` usa `--cache=none` para evitar doble caché en el host PVE.

## [0.20.4] — 2026-12-05

### Corregido

- **Las VMs creadas desde imagen/VSS en Proxmox (P2V) ahora arrancan correctamente**:
  - **Tamaño real de los discos P2V (`pve.go`)**: `synthesizeP2VConfig` definía
    los volúmenes como `<storage>:<GiB>` (sin atributo `size=`), por lo que el
    constructor de `qm set` caía en el fallback de **`1 GiB`**, escribiendo solo
    el primer GiB (ESP + cabecera NTFS `$MFT`) y omitiendo en silencio el resto
    del sistema operativo. Ahora se extrae el tamaño real en GiB, se reaplica
    `--boot` tras adjuntar los discos y se aborta con error explícito si un
    volumen de datos es menor que el disco origen.
  - **Sincronización del cargador OVMF en `EFI/Boot` (`esp.go`, `pve_p2v.go`)**:
    como una VM nueva en Proxmox arranca con `efidisk0` vacío (sin entradas
    NVRAM previas), `finalizeESPForVM` ahora actualiza siempre
    `EFI/Boot/bootx64.efi` con el cargador principal real (`bootmgfw.efi` en
    Windows o `shimx64.efi` + `grubx64.efi` + `grub.cfg` en Linux) aunque ya
    existiera un fallback previo incompleto o desfasado, relee particiones y
    vuelca buffers NBD antes de `qm start`.
  - **Autodetección `UEFI` / `BIOS` y Secure Boot desactivado por defecto en P2V (`image_runner.go`, `pve_p2v.go`, `proxmox/page.tsx`)**:
    las imágenes MBR sin partición ESP fuerzan `seabios` automáticamente, la
    captura sella en el manifiesto el modo real de firmware/Secure Boot/TPM del
    equipo y el asistente P2V deja `Secure Boot` desmarcado por defecto
    (`pre-enrolled-keys=0`) para no bloquear cargadores sin firma Microsoft.

## [0.20.3] — 2026-12-04

### Corregido

- **Reanudación real al reintentar backups de imagen, VM y LXC aunque haya cambiado el día UTC**:
  - **Propagación de `resume_prefix` (`admin_jobs.go`, `contracts.go`, `upload.go`)**:
    cuando un backup falla o se cancela pasada la medianoche, pulsar *Reintentar*
    (o relanzar el plan de imagen sin haber limpiado los objetos previos) conserva
    la carpeta `dest_prefix` original (p. ej. `.../2026-12-03/image/`) en lugar de
    abrir una carpeta vacía con la fecha nueva (`.../2026-12-04/image/`).
  - **Reutilización por clave exacta y por `(tamaño, SHA-256)` (`upload.go`)**:
    todos los segmentos y runs dispersos de 4 MiB ya presentes en el destino se
    reutilizan sin volver a transferirlos, sellando al final el manifiesto sobre
    esa misma carpeta.
  - **Salto de lectura física en clústeres VSS libres o excluidos (`image_vss_composite.go`)**:
    los tramos íntegramente no asignados o excluidos se rellenan con ceros en
    memoria sin hacer E/S en disco, acelerando el barrido de reanudación.
  - **Porcentaje de progreso y desglose reutilizado/subido (`image_runner.go`, `pve.go`, `lxc.go`)**:
    corregido el cálculo del `%` de avance en `BACKUP_IMAGE` (que pasaba `total=0`
    y doblaba `BytesTotal`) y mostrado al arrancar cuántos objetos/GiB previos se
    han encontrado en el destino junto con el desglose `reused` vs `uploaded`.

## [0.20.2] — 2026-12-04

### Corregido

- **Backups de imagen/VSS en S3 (Hetzner Object Storage / Ceph RGW) lentos y abortados a las 24 h (`E_IMAGE_UPLOAD`)**:
  - **Reutilización de `s3ModeMultipart` en runs dispersos de 4 MiB (`upload.go`)**:
    los trozos dispersos (`captureRunSize = 4 MiB`, habituales en discos NTFS
    fragmentados o alrededor de carpetas excluidas con VSS) eran menores que
    `multipartPartSize` (8 MiB), por lo que reiniciaban cada vez a `put`,
    `put-sin-firma` y `put-md5` (12 peticiones rechazadas y ~54 s de espera por
    cada run de 4 MiB) antes de llegar a `multipart`. Ahora cualquier objeto no
    vacío fija y reutiliza el modo aceptado por el backend desde el primer
    segmento o run.
  - **Sin tope global de 24 h en capturas (`image_runner.go`, `pve.go`, `lxc.go`, `image_fetch.go`)**:
    eliminado `context.WithTimeout(..., 24*time.Hour)` para que los backups
    grandes o sobre enlaces WAN lentos solo se cancelen si el operador lo pide;
    cada intento individual de subida S3 queda acotado por `s3PutAttemptTimeout`
    (15 min) con cliente nuevo al reintentar, y la fecha de Object Lock se
    refresca en cada segmento.
  - **Aviso de desfase horario de S3 (`upload.go`)**: el mensaje de sincronizar
    el reloj local ya solo se añade ante `RequestTimeTooSkewed` o certificados
    TLS fuera de fecha, nunca ante `context deadline exceeded` ni errores de red
    ordinarios.

## [0.20.1] — 2026-12-03

### Corregido

- **El selector de idioma ahora traduce toda la interfaz, no solo unos pocos
  textos**: la barra de navegación, los menús, las páginas (resumen, equipos,
  planes, trabajos, puntos de recuperación, alertas, Proxmox, almacenamiento,
  SQL Server, PostgreSQL y sistema), los modales, los badges de estado y las
  fechas relativas se muestran en español al elegir *Español* y vuelven a
  inglés al elegir *English*. El inglés sigue siendo el idioma por defecto.

## [0.20.0] — 2026-12-03

### Añadido

- **Selector de idioma en el panel (English / Español), con inglés por
  defecto**: la preferencia se guarda en `localStorage` (`bdr_language`) y el
  selector vive en la barra lateral. Toda la interfaz del panel (navegación,
  agentes, trabajos, planes, almacenamiento, SQL, PostgreSQL, Proxmox, puntos
  de recuperación, ajustes, alertas, modales y mensajes de error) se ha
  traducido al inglés.

### Cambiado

- **CLI del agente y asistente de la ISO de rescate en inglés**: mensajes de
  `bdr-agent` (`enroll`, `run`, `rescue`, `image-fetch`, `image-write`,
  `renew-cert`, `status`), del asistente interactivo de la ISO y de los errores
  de jobs y restauración que se muestran en el panel, para que los diagnósticos
  sean coherentes con la interfaz.

## [0.19.4] — 2026-12-02

### Corregido

- **Exclusión de carpetas en imágenes VSS y poda NTFS en la ISO de rescate**:
  - **ISO de rescate (`build-rescue-iso.sh`) y `PruneExcludedPaths` (`prune.go`)**:
    cargados los módulos `fuse` y `ntfs3` en el arranque (`BOOT_MODULES`) y
    mediante `modprobe` antes de montar, añadido enlace `/sbin/mount.ntfs-3g` e
    invocación directa de `ntfs-3g` para que la poda post-restauración vacíe
    las carpetas excluidas en particiones NTFS desde la ISO.
  - **Agente Windows (`image_vss_windows.go`)**: reintento automático con
    `GENERIC_READ` en `excludeSingleStreamExtents` si `FSCTL_GET_RETRIEVAL_POINTERS`
    falla con `FILE_READ_ATTRIBUTES`, y registro explícito en el log del job
    (visible en el panel) del número de archivos, bytes omitidos y posibles
    avisos cuando una ruta no exista o no coincida con un volumen del disco.

## [0.19.3] — 2026-12-01

### Añadido

- **La ISO detecta el cargador EFI real de la ESP restaurada** y registra esa
  ruta en la NVRAM UEFI (`efibootmgr`) en lugar de asumir una ruta fija:
  - Monta la ESP restaurada (`losetup` + `mount`, en solo lectura) y busca el
    cargador que existe de verdad: `shimx64.efi` (prioritario, conserva la
    cadena de Secure Boot), `grubx64.efi`, `systemd-bootx64.efi`,
    `bootx64.efi` del vendor y `bootmgfw.efi` en Windows; `\EFI\BOOT\BOOTX64.EFI`
    queda como último recurso.
  - Búsqueda insensible a mayúsculas (FAT), etiqueta legible por distribución y
    desempate entre varias distros usando la versión del sistema origen.
  - No duplica la entrada si ya existe una que apunta a ese mismo cargador
    (antes se comparaba solo la etiqueta).
  - Si el disco no tenía ninguna entrada de arranque, la nueva se coloca la
    primera de `BootOrder`; si ya tenía, se respeta el orden existente.
  - En una imagen Linux sin cargador en la ESP se avisa con el comando exacto
    para registrarlo a mano (copiar grub rompería el `prefix` compilado y
    Secure Boot). Si el origen era UEFI y el equipo arrancó en BIOS/Legacy, se
    avisa explícitamente.
- **P2V de Proxmox**: la ESP de la VM recibe en `EFI/Boot` el cargador real
  (shim + su `grubx64.efi`, grub o `bootmgfw.efi`) para que OVMF arranque con un
  `efidisk0` nuevo sin NVRAM.

### Corregido

- La ISO monta las particiones con el `losetup`/`mount` de **busybox** (no
  admite `--sizelimit`/`--show` y separa `-o` de su valor): tanto la
  inspección de la ESP como la **poda de rutas excluidas** funcionan ahora en
  el entorno de rescate, no solo con util-linux. Antes la poda se omitía con
  un aviso y la entrada UEFI no llegaba a crearse.

## [0.19.2] — 2026-12-01

### Añadido

- **Omitir la verificación SHA-256 de la restauración con ESC**: en la ISO de
  rescate, tras confirmar `RESTAURAR` el asistente deja el terminal en modo no
  canónico y vigila la tecla ESC. Al pulsarla —durante la escritura o la propia
  verificación— se cancela la relectura física del disco en curso, la
  restauración continúa con la poda y la reparación de arranque, y el resumen
  final indica **«verificación SHA-256 omitida por el operador»** en lugar de
  «completada y verificada». El aviso aparece en cuanto se detecta la tecla.
  - La cancelación se atiende cada 100 ms y también dentro de cada bloque de
    4 MiB de la relectura, así que no hay que esperar a terminar un segmento.
  - Sigue disponible `--no-verify` para flujos desatendidos (sin TUI).
  - Se restaura el modo del terminal antes de cualquier prompt posterior.

## [0.19.1] — 2026-12-01

### Añadido

- **Restauración P2V directa a Proxmox desde backups de imagen completa / VSS**:
  - **Panel web (`/proxmox` y `/restore-points`)**: nuevo asistente
    **«Crear VM desde imagen (P2V)»** en cada instancia Proxmox con agente
    vinculado (y enlace directo desde los puntos de recuperación `kind=image`).
    Permite elegir el punto de recuperación, storage de imágenes en Proxmox
    (mostrando espacio libre), nombre/VMID, CPU/RAM (pre-rellenados desde el
    inventario del equipo origen), bus de disco (`SATA` recomendado para
    arrancar Windows físico sin drivers VirtIO previos, o `VirtIO SCSI`),
    bridge de red, aislamiento con cable desconectado (`link_down=1`), UEFI +
    vTPM 2.0, Secure Boot, verificación física `SHA-256` y arranque automático.
  - **Plano de control (`POST /api/v1/admin/proxmox/restore`)**: acepta puntos
    `kind=image` en modo `new`, hereda defaults razonables de CPU/RAM del
    inventario del agente origen y encola el job `RESTORE_VM` en el agente del
    nodo PVE; `GET /api/v1/admin/proxmox/instances` incluye ahora `agent_id`.
  - **Agente en nodo Proxmox (`RESTORE_VM` / `pve_p2v.go`)**: sintetiza la
    configuración de la VM (`q35`, `ovmf`/`seabios`, `efidisk0`, `tpmstate0`,
    discos `sataN`/`scsiN`), vuelca los discos sin pisar `efidisk0` ni
    `tpmstate0`, ejecuta `VerifyTargetDisk`, vacía las carpetas excluidas en
    capturas VSS (`PruneExcludedPaths`), recoloca GPT secundaria (`sgdisk -e`)
    y asegura el cargador fallback `\EFI\Boot\bootx64.efi` en la ESP.

## [0.19.0] — 2026-12-01

### Añadido

- **La ISO de rescate puede restaurar servidores alcanzables solo por NetBird**
  (panel en la malla, sin ruta desde la LAN de rescate):
  - **Opción 4 del asistente**: pide una *setup key* y une el entorno live a la
    malla antes de canjear el código. También se acepta
    `bdr.netbird_key=<clave>` en la línea de comandos del kernel y el flag
    `bdr-agent rescue --netbird-key`.
  - Se incluye el **binario oficial de NetBird v0.84.1** (BSD-3-Clause, SHA-256
    fijado y verificado en el build) con su única dependencia de ejecución,
    `openresolv` 3.13.2, en las rutas canónicas. El firewall usa nftables por
    netlink: no hacen falta `iptables`/`nft` en la ISO.
  - El daemon se arranca **bajo demanda** (`netbird service run`, sesión
    propia, salida en `/var/log/netbird/daemon.log`, visible con
    `bdr-netbird-log` desde la consola de diagnóstico) y la clave solo viaja
    al proceso por `NB_SETUP_KEY`.
  - Tras conectar se espera a que el nombre del servidor resuelva por la malla
    (NetBird gestiona `resolv.conf`); el hostname del live es único
    (`bdr-rescue-<4 hex>`) para no pisar el peer del equipo original.
  - El arranque BIOS/UEFI comprueba en el puerto serie el binario, openresolv y
    los módulos `wireguard`/`nf_tables` (`netbird=`, `resolvconf=`,
    `wireguard=`, `nf_tables=`).

### Corregido

- **La ISO de rescate fallaba al listar el destino con «The difference between
  the request time and the server's time is too large»**: S3/MinIO firma cada
  petición con la hora local y rechaza desfases de más de 15 minutos, y el
  entorno live arrancaba sin sincronizar el reloj (RTC de la VM o del equipo
  desviado). Ahora:
  - al arrancar, la ISO sincroniza en segundo plano contra `bdr.ntp=<servidor>`
    o `pool.ntp.org` (sin retrasar el banner);
  - antes de canjear el código, el asistente ajusta el reloj con la cabecera
    `Date` del propio servidor BDR (funciona en redes aisladas sin NTP);
  - nueva opción **5 «Sincronizar reloj»** (NTP, hora del servidor BDR o fecha
    manual); la consola de diagnóstico pasa a la opción 6;
  - el error de S3 por desfase añade el diagnóstico y el comando para corregirlo.

## [0.18.2] — 2026-12-01

### Corregido

- **La ISO de rescate rechazaba toda imagen con «manifiesto inválido: manifest_id,
  run_id y agent_id son obligatorios»** (0.18.0–0.18.1):
  - **Causa raíz**: los runners de captura (`BACKUP_IMAGE`, `BACKUP_VM` y
    `BACKUP_LXC`) sellaban el manifiesto **sin `agent_id`** (ni `host`), y
    `finishCapture` lo subía sin validar. La ISO parsea el manifiesto con
    `UnManifest`, que exige los tres identificadores, así que ningún punto de
    recuperación era rescatable. El modo *Break-Glass* descartaba además esos
    manifiestos en silencio («no se encontraron manifiestos»).
  - **Captura (`bdr-agent`)**: los tres runners sellan ahora `agent_id` (la
    identidad del agente) y `host` (hostname, familia y versión de SO,
    arquitectura del equipo capturado; `ostype` de la VM/CT en Proxmox).
    `finishCapture` valida el manifiesto **antes de sellarlo y subirlo** y
    falla con `E_IMAGE_MANIFEST` si falta algún identificador, en lugar de
    producir una imagen irrestaurable.
  - **Canje del código (`bdr-control`, `POST /api/v1/rescue/session`)**: el
    manifiesto se **valida antes de consumir el código de un solo uso**. Un
    manifiesto irrecuperable responde `502 E_MANIFEST` y el código sigue
    siendo válido para un reintento; antes la ISO descubría el fallo con el
    código ya gastado. Para los manifiestos capturados por agentes ≤ 0.18.1 el
    servidor **rellena `agent_id` desde el punto de recuperación y vuelve a
    sellar** la copia entregada (el objeto almacenado no se modifica), de modo
    que la ISO 0.18.0/0.18.1 ya grabada los restaura **sin re-grabar la ISO**:
    basta con actualizar el servidor.
  - **ISO (`bdr-agent rescue`)**: el asistente y el modo *Break-Glass* usan el
    nuevo `image.UnManifestForRestore`, que admite `agent_id` vacío en
    manifiestos almacenados (y solo eso: `manifest_id` y `run_id` siguen siendo
    obligatorios). `Validate`/`UnManifest` permanecen estrictos para la ruta de
    captura.
  - **Tests**: se reproducen el manifiesto legado sin `agent_id` (servidor,
    Break-Glass y paquete `image`), el sello consistente tras rellenarlo, el
    código no consumido ante un manifiesto inválido y el rechazo de una captura
    sin `agent_id`. El test anterior construía el manifiesto a mano con
    `agent_id` y no detectaba el fallo.

## [0.18.1] — 2026-12-01

### Corregido

- **Arranque BIOS y UEFI de la ISO oficial (`bdr-rescue-amd64.iso`)**:
  - **Empaquetado ISO9660 híbrido de sesión única**: `scripts/build-rescue-iso.sh`
    extrae ahora el árbol completo de Alpine y genera una imagen limpia desde el
    sector 0 con `xorriso -as mkisofs` (MBR `isohybrid` + El Torito BIOS + El
    Torito/GPT EFI) preservando el `Volume ID` exacto requerido por
    `bootx64.efi`, en lugar de añadir una segunda sesión óptica (`pvd_lba=48`)
    con `-indev`/`-outdev` que impedía el arranque en firmwares BIOS y UEFI.
  - **Aislamiento del overlay `apkovl` y descompresión `.apk` multimiembro**:
    las utilidades auxiliares (`lsblk`, `sgdisk`, `gptfdisk`, `efibootmgr`,
    `ntfs-3g`, `parted`) y sus librerías compartidas se instalan aisladas bajo
    `/opt/bdr/{bin,lib}` (descomprimiendo cada miembro gzip del paquete `.apk`
    por separado), evitando cualquier colisión de ficheros con `alpine-base`
    durante `apk add --overlay-from-stdin` en el `initramfs`.
  - **Verificación automática de arranque real en CI (`scripts/test-rescue-iso-boot.sh`)**:
    el workflow `release.yml` arranca `bdr-rescue-amd64.iso` en QEMU bajo tres
    modos (**BIOS CD-ROM**, **UEFI CD-ROM** y **UEFI USB híbrido**) y verifica
    que el sistema alcanza OpenRC con `bdr-agent` y las utilidades de disco
    operativas antes de firmar y publicar la release.

## [0.18.0] — 2026-12-01

### Añadido

- **ISO oficial de rescate bare-metal (`bdr-rescue-amd64.iso`, RF-18 / RF-23)**:
  - **Medio arrancable híbrido BIOS + UEFI**: nuevo constructor reproducible
    `scripts/build-rescue-iso.sh` basado en Alpine Linux Standard 3.21.3
    (`linux-lts` con soporte NVMe, SATA, RAID, VirtIO y NICs físicas, más
    `lsblk`, `sgdisk`, `efibootmgr`, `ntfs-3g` y `parted`) que arranca
    directamente el asistente interactivo `BDR Rescue` en `tty1`. Se publica en
    GitHub Releases, se incluye en `SHA256SUMS` y `latest.json` firmado con
    Ed25519 (`rescue_iso`), y puede servirse en red local desde
    `--downloads-dir` (`/api/v1/download/rescue-iso` con soporte `HTTP Range` y
    redirección automática 302 a la release oficial cuando no reside en disco).
  - **Códigos de rescate de un solo uso y auditoría (`bdr-control`)**: nuevos
    endpoints `POST /api/v1/admin/restores/bare-metal/tokens`,
    `POST /api/v1/rescue/session`, `POST /api/v1/rescue/complete` y
    `GET /api/v1/admin/rescue-iso/info`. Emiten códigos legibles
    `BDR-XXXX-XXXX-XXXX` (Crockford Base32 sin caracteres ambiguos, caducidad
    configurable y un solo canje) que entregan el manifiesto sellado y
    credenciales efímeras del destino sin teclear secretos S3/SMB en consola,
    registrando el resultado en la auditoría encadenada (`baremetal.restored`).
  - **Motor bare-metal en streaming multi-disco y modo Break-Glass (`bdr-agent rescue`)**:
    subcomando interactivo y automatizable (también por parámetros de kernel
    `bdr.server`, `bdr.code`, `bdr.disk_map`) que restaura directamente desde
    S3, SMB2 o carpeta/USB local a uno o varios discos físicos sin necesitar
    directorio de staging intermedio, protege los discos montados / medio de
    rescate, ejecuta relectura física `SHA-256` sin caché (`VerifyTargetDisk`),
    poda carpetas excluidas (`PruneExcludedPaths`), reubica cabeceras GPT
    secundarias en discos mayores (`sgdisk -e`) y ofrece modo autónomo
    *Break-Glass* escaneando `manifest-*.json` sin plano de control.
  - **Panel web (`/restore-points`, `/agents` y `/settings`)**: nuevo modal de
    restauración de equipo completo para puntos `kind=image` (descarga de ISO +
    generación del código de rescate + enlaces directos para puntos `pg`, `vm` y
    `lxc`), botón **«Medio de rescate (ISO)»** en Equipos y tarjeta fija en
    Sistema → Copia para preparar el USB de emergencia con antelación.

### Corregido

- **`bdr-agent image-write`**: resuelve tanto claves relativas completas de
  segmentos como nombres planos descargados por `image-fetch` e incorpora
  `--disk` para manifiestos con múltiples discos, evitando volcar más de un
  disco sobre un único dispositivo destino.

## [0.17.2] — 2026-12-01

### Añadido

- **Backup de imagen Windows con VSS y exclusión de carpetas (`vss_volumes`)**:
  - **Agente Windows (`bdr-agent`)**: captura consistente de volúmenes NTFS y
    ReFS mediante instantáneas `Win32_ShadowCopy` (CIM) combinadas con lectura
    cruda de la tabla de particiones GPT/MBR, `ESP`, `MSR` y `Recovery` en
    `compositeDiskReader` (con alineación de sector a 4 KiB y limpieza
    automática de sombras huérfanas al iniciar).
  - **Exclusión de carpetas, archivos temporales y espacio libre NTFS**: mapa
    de clústeres sobre la instantánea (`FSCTL_GET_VOLUME_BITMAP` +
    `FSCTL_GET_RETRIEVAL_POINTERS` con `SeBackupPrivilege` sin seguir reparse
    points) que convierte en streams `Zero` los bloques libres, `pagefile.sys`,
    `hiberfil.sys`, `swapfile.sys` y cualquier carpeta excluida en el plan
    (p. ej. `C:\DATA`), evitando subir sus datos sin tocar el sistema en vivo.
  - **Plano de control y panel web (`/plans`)**: los planes `kind=image`
    aceptan ahora `excludes` (rutas absolutas de carpeta), bloquean la
    exclusión accidental de rutas críticas de arranque del SO (`C:\Windows`,
    `System32`, `WinSxS`, `EFI`, `Boot`) y propagan `excludes` a
    `ImageJobPayload` y al manifiesto v1 (`Partition.ExcludedPaths`).
  - **Poda segura post-restauración (`image-write` y `RESTORE_VM`)**: tras
    superar la verificación física `SHA-256` bit a bit (`VerifyTargetDisk`), se
    vacía el contenido de las carpetas excluidas conservando la carpeta raíz
    vacía con sus permisos originales y protección frente a escape por symlinks.

## [0.17.1] — 2026-11-30

### Añadido

- **Verificabilidad criptográfica bit a bit (carpetas, imagen, VM y LXC)**:
  - **Carpetas (`BACKUP_FILE` / `RESTORE_FILE`)**: nuevo paquete
    `packages/integrity` que genera un manifiesto `manifest.json` (árbol
    Merkle `RootSHA256`, symlinks y directorios vacíos) y un `SHA256SUMS`
    estándar auditable con `sha256sum -c` / `shasum -a 256 -c`, custodiados
    como snapshot compañero en Kopia (con detección de archivos mutados en
    caliente vía `kopia show`). En cada restauración (activa por defecto,
    desactivable en emergencias de RTO) el agente invalida la caché del SO y
    relee físicamente del disco destino verificando SHA-256 bit a bit
    (`E_RESTORE_VERIFY` ante cualquier discrepancia).
  - **Imagen, Proxmox VM/LXC y bare-metal**: `Disk.SHA256` lineal completo,
    `LXC.ArchiveSHA256` y manifiesto sellado (`Manifest.Seal()` /
    `VerifyStructure()`). `RESTORE_VM`, `RESTORE_LXC`, `image-fetch` e
    `image-write` validan el manifiesto y realizan relectura física sin caché
    en disco destino (siempre antes de `qm start` / `pct start`).
  - **Verificación en reposo multi-destino y panel web**: `POST
    /api/v1/admin/restore-points/{id}/verify` unificado para `file` (repo
    central y destinos Kopia dedicados), `image`, `vm` y `lxc` sobre S3,
    filesystem local y SMB (`bit_exact_ok` al 100 %); nuevo endpoint `GET
    /api/v1/admin/restore-points/{id}/sha256sums`; registro automático de
    puntos de recuperación `image`; y controles de verificación en
    `/restore-points`, `/proxmox` y detalle de jobs.

## [0.17.0] — 2026-11-29

### Añadido

- **Retención automática del histórico de jobs**: `State.PruneJobs` purga
  periódicamente (cada hora desde el programador) los jobs terminados que
  superan la antigüedad máxima (`--job-retention`, por defecto 90 días) o el
  límite por equipo (`--jobs-per-agent`, por defecto 500), conservando siempre
  los jobs activos y el último resultado de cada combinación agente/plan/tipo,
  y limpiando los `job_events` asociados.
- **Tests y CI**: test unitario de validación de clave Ed25519 en
  `packages/updatekey` y detector de carreras (`go test -race`) activado en
  el workflow de CI.
- **Cumplimiento real de RPO y modo mantenimiento**: `Plan.RPOHours` ahora se
  evalúa en el resumen de protección (`agents_protected`, `rpo_breached`) y en
  el programador (`evaluateRPOAlerts`, con auto-resolución al entrar un
  snapshot válido). Nuevo modo mantenimiento por equipo o grupo
  (`POST /api/v1/admin/agents/{id}/maintenance` y
  `POST /api/v1/admin/groups/{id}/maintenance`) con herencia de grupo que
  suprime alertas y ejecuciones automáticas durante la ventana.
- **Notificaciones nativas**: `Settings.WebhookFormat` soporta `generic`,
  `slack`, `discord`, `telegram`, `teams` y `ntfy`.
- **Panel web — Sección Sistema (`/settings`)**: nueva vista para gestionar
  ajustes/canales (con prueba de envío), consultar y verificar la cadena de
  auditoría SHA-256, y exportar/restaurar la copia de configuración global.
- **Kit DR cifrado del servidor (`bdr-control`)**: nuevos endpoints
  `POST /api/v1/admin/system/dr-export` y
  `POST /api/v1/admin/system/dr-restore` con cifrado Argon2id + AES-256-GCM
  que incluyen el estado completo y el par de claves de la CA mTLS para
  restaurar en un servidor limpio sin reenrolar agentes.
- **Escudo Anti-Ransomware**: detección automática de anomalías en snapshots
  (caída >40 % de archivos o salto >3x de tamaño respecto a la mediana de los
  últimos puntos sanos) con alerta crítica `backup_anomaly` y bloqueo de
  retención (`PinProtected`) sobre los últimos 5 snapshots sanos previos.

## [0.16.61] — 2026-11-29

### Corregido

- **Restaurar desde Hetzner Object Storage**: se elimina el timeout global
  de 24 h de `RestoreVM` y `RestoreLXC` (el job se cancela solo si lo pide el
  administrador, no por un límite de pared). Cada intento de descarga de
  segmento pasa a tener su propio timeout (`restoreSegmentTimeout = 5 min`) y
  el error `context deadline exceeded` se considera **retryable**, de modo que
  una descarga lenta o saturada de S3 reintenta el segmento en vez de matar el
  restore completo.

## [0.16.60] — 2026-11-27

### Seguridad

- **Corregidos los avisos de Dependabot (21: 8 críticos, 5 altos, 8
  moderados)**. `govulncheck` ya daba 0 sobre el código del binario (ninguna
  función vulnerable era alcanzable), pero Dependabot escanea todos los
  `go.mod` del repo y avisa por módulo, no por símbolo:
  - **`labs/g10-sql-server/sql-probe`**: tenía `golang.org/x/crypto` v0.24.0,
    de donde salían los 8 avisos críticos (todos de `ssh`: bypass de
    autorización con `PublicKeyCallback`, `knownhosts`, agente…). Sube a
    v0.59.0 junto con `x/text` (v0.44.0) y `x/sys` (v0.50.0). Es un probe de
    laboratorio que no se publica, pero es código del repo.
  - **`labs/g01-vss/probe`**: `golang.org/x/sys` v0.34.0 → v0.50.0
    (desbordamiento en `NewNTUnicodeString`).
  - **Binario**: `golang.org/x/net` v0.60.0 → v0.63.0 (GO-2026-6860,
    GO-2026-6866, en `html`) y `golang.org/x/crypto` v0.57.0 → v0.59.0
    (GO-2026-5932, `openpgp` sin mantenimiento). Arrastra `x/sync` v0.25.0,
    `x/sys` v0.50.0 y `x/text` v0.44.0; `THIRD_PARTY_NOTICES.md` actualizado.
  - **Panel**: `next` 15.5.29 fija `postcss` 8.4.31, vulnerable a lectura
    arbitraria de ficheros `.map` vía `sourceMappingURL` (GHSA-6g55-p6wh-862q,
    GHSA-r28c-9q8g-f849, GHSA-fxqj-rqcc-2cmp, GHSA-qx2v-qp2m-jg93). Se
    resuelve con un `overrides` de npm que fuerza `postcss` 8.5.34 dentro de
    `next`, sin saltar a Next 16. El CSS exportado no cambia (misma huella
    de contenido `51823b47ba6eb99b.css`). `npm audit`: 0.

### Añadido

- **`.github/dependabot.yml`**: Dependabot propone semanalmente las
  actualizaciones como PR para `gomod` (raíz y los módulos de `labs/` con
  `go.sum`), `npm` (`apps/web`) y las actions de los workflows. Hasta ahora
  las dependencias se revisaban solo a mano.

## [0.16.59] — 2026-11-26

### Corregido

- **Faltaba `github.com/jezek/xgb` (BSD-3-Clause) en el inventario de
  terceros**: solo se enlaza en las compilaciones Linux, por lo que la
  comprobación de deriva en CI lo detectó al ejecutarse en Linux. Se añade con
  su copyright y el check pasa a calcular la unión de todas las plataformas
  publicadas (linux/amd64, linux/arm64, darwin/amd64, darwin/arm64,
  windows/amd64) para que ningún módulo específico de una plataforma se quede
  fuera.

## [0.16.58] — 2026-11-26

### Añadido

- **Textos completos de licencia en los avisos de terceros**: MIT,
  BSD-2-Clause, BSD-3-Clause, ISC y SIL OFL 1.1 quedan reproducidos íntegros
  en `THIRD_PARTY_NOTICES.md`, con la tabla de componentes, versiones y
  titulares del copyright. Antes solo figuraba el identificador SPDX, que no
  satisface la obligación de reproducir el aviso y el disclaimer de MIT/BSD.
- **Runtime de Go** incluido como componente BSD-3-Clause (va embebido en
  todos los binarios).
- **Avisos `NOTICE` de MinIO y `go.yaml.in/yaml/v3`** reproducidos por la
  cláusula 4(d) de la Apache-2.0.
- **Comprobación de deriva en CI**: `scripts/check-third-party-notices.sh`
  falla si una dependencia Go enlazada no aparece en los avisos, para que una
  dependencia nueva no llegue a un release sin licencia.

### Corregido

- **Fuentes sin texto OFL en los artefactos**: los avisos remitían a
  `apps/web/fonts/OFL-*.txt`, que no viaja en bundles, `.deb` ni imagen. El
  texto completo de la OFL-1.1 y los copyright de Barlow/IBM Plex van ahora en
  `THIRD_PARTY_NOTICES.md`, que sí se distribuye.
- **Años de copyright de las fuentes**: corregidos a 2017 (Barlow e IBM Plex)
  según los ficheros OFL originales.
- **Componentes que no se usan fuera de los avisos**: se retiran UrBackup y
  Duplicacy de `README.md` y de los avisos; solo se nombra lo que se
  redistribuye o se usa por API.

## [0.16.57] — 2026-11-26

### Añadido

- **Avisos de terceros completos** (`THIRD_PARTY_NOTICES.md`): inventario de
  los componentes redistribuidos y sus licencias — Kopia (Apache-2.0), las 40
  dependencias Go enlazadas en `bdr-control`/`bdr-agent`/`bdr-sql` (MIT, BSD,
  ISC, MPL-2.0 y Apache-2.0), Next.js/React/xterm (MIT) y las fuentes
  autoalojadas (OFL-1.1) — más el software usado solo por API (Proxmox).
  El fichero viaja ya dentro de los bundles de servidor, lo instalan los
  instaladores en `/etc/bdr`, lo incluye la imagen Docker en
  `/opt/bdr/share/doc/bdr/` y se publica como asset de la release junto a
  `LICENSE` y `NOTICE` (los binarios de agente se descargan sueltos, así que
  la licencia debe acompañarlos como asset).

### Corregido

- **El `.deb` del agente se publicaba con la licencia sin definir**:
  `share/doc/bdr-agent/copyright` contenía el placeholder «Licencia del
  producto: definir antes de distribución externa». Ahora el paquete incluye
  `LICENSE`, `NOTICE` y `THIRD_PARTY_NOTICES.md` completos y un copyright real.
- **La imagen Docker no llevaba licencias**: al ser una redistribución, la
  Apache-2.0 exige acompañar la copia de la licencia y el NOTICE. Se copian a
  `/opt/bdr/share/doc/bdr/` en la imagen.

## [0.16.56] — 2026-11-25

### Corregido

- **Re-enrolar un equipo en un servidor nuevo abortaba sin más remedio**: los
  instaladores («Añadir equipo») detectaban la config existente y se salían
  para no crear un equipo duplicado, aunque la intención fuera mover el
  equipo a otro servidor. Ahora, con terminal interactiva, **preguntan**
  «olvidar el servidor antiguo y enrolar este equipo en \<servidor\>? [s/N]»:
  al confirmar, borran la config y la identidad mTLS anteriores
  (`agent.json`, `agent.key`, `agent.crt` y `ca.crt` — imprescindible porque
  `register` solo reescribe la identidad si el nuevo servidor emite
  certificado) y el equipo se enrola como nuevo en este servidor. Ante
  respuesta negativa (o Enter) o entrada no interactiva se conserva el
  comportamiento anterior: aborta para no crear un equipo duplicado, y
  `BDR_FORCE_REENROLL=1` sigue forzando sin preguntar. La acción
  «Reconectar» del panel sigue siendo la vía para reenlazar conservando
  identidad, grupos y planes (su instalador no pregunta). Afecta a los tres
  instaladores: Linux, macOS y Windows.

## [0.16.55] — 2026-11-25

### Corregido

- **Un solo corte de la descarga fallaba una restauración de VM completa**
  (`E_IMAGE_UPLOAD: segmento disk1-seg0341: escribir: unexpected EOF`): al
  reescribir los discos, cada segmento de 16 MiB se descargaba del destino
  con un único intento, así que una conexión cerrada a mitad de objeto
  tumbaba el job. Además el mensaje atribuía el fallo a la escritura cuando
  ocurría en la descarga. Ahora un fallo de descarga reintenta el segmento
  hasta 7 veces con espera creciente (unos 2 min en total), reescribiéndolo
  desde el principio: es seguro porque el segmento ocupa un rango fijo y se
  verifica con SHA-256. Los fallos al escribir en el volumen no se reintentan
  (el dispositivo NBD no se recupera solo), el mensaje indica el lado real
  (`descargar:` o `escribir:`) y cada reintento queda en el registro del job.
  La descarga del dump en la restauración de LXC usa el mismo reintento.
- **Reintentar una restauración fallida como *VM nueva* dejaba la VM
  corrupta con el job marcado como correcto**: el estado de reanudación
  (segmentos ya escritos) sobrevivía al fallo aunque la VM creada se
  destruyera, y el reintento escribía sobre un volumen vacío saltándose
  esos segmentos. La reanudación ahora solo aplica a la restauración *en
  situ* (allí el volumen destino persiste entre intentos) y su estado se
  separa por VM destino. Los estados de agentes anteriores no se reutilizan:
  un reintento *en situ* de una restauración que falló con una versión
  anterior vuelve a empezar los discos desde el principio.
- **El progreso de la restauración de una VM se quedaba clavado** (36 % con
  343 de 39 113 segmentos): al empezar cada disco se calculaba el porcentaje
  con el número de segmentos escritos como si fuera el índice del disco.

## [0.16.54] — 2026-11-24

### Cambiado

- **Los backups de SQL Server se ordenan por máquina/instancia/fecha en el
  destino**: antes los medios caían en la raíz del almacenamiento configurado
  (directamente bajo el prefijo del destino, p. ej.
  `sql/app_FULL_20261124_020000.bak`); ahora el agente los transfiere a
  `<prefijo>/<máquina-agente>/<instancia>/<AAAA-MM-DD>/<fichero>`, p. ej.
  `sql/SRV-SQL01/MSSQLSERVER/2026-11-24/app_FULL_20261124_020000.bak`. La
  máquina es el hostname del agente (host SQL) y la instancia la del plan,
  normalizada a `MSSQLSERVER` cuando apunta a la predeterminada. La custodia
  de certificados (`SQL_CERTBACKUP`) usa la misma jerarquía. Los medios ya
  subidos conservan sus URIs y siguen restaurables; solo los nuevos usan el
  layout nuevo. Añadido `Transferer.TransferTo` (backends local, S3 y SMB)
  con `Transfer` como atajo de nombre plano: sin cambios para el motor
  PostgreSQL ni el CLI de laboratorio.

## [0.16.53] — 2026-11-24

### Corregido

- **«Confirmar limpieza» de un backup fallido respondía HTTP 405**: el
  endpoint `POST /api/v1/admin/jobs/{id}/cleanup-incomplete` validaba el
  método con dos llamadas independientes a `allowMethod` (GET y POST); en un
  POST la primera escribía el 405 en la respuesta antes de que la segunda
  acertara, así que el panel mostraba «Error HTTP 405» aunque el borrado se
  ejecutaba igualmente en el servidor (los objetos se borraban y el job
  quedaba marcado como limpiado). Ahora la validación es única y variádica
  (`allowMethod(w, r, GET, POST)`) y hay test de regresión que cubre la
  vista previa (GET), el borrado (POST) y el marcado del job.

## [0.16.52] — 2026-11-24

### Añadido

- **Copia de seguridad y restauración de configuración del plano** (migración):
  `GET /api/v1/admin/config/backup` exporta ajustes, agentes enrolados, planes,
  grupos, destinos de almacenamiento, credenciales de repositorio y el estado de
  los planes SQL a un snapshot JSON (schema v1); `POST /api/v1/admin/config/restore`
  lo aplica sobre otro servidor ya instalado. El panel `/sql` añade **Exportar
  configuración** (descarga el snapshot) y **Restaurar desde fichero** (modal
  destructivo), para migrar de un servidor a otro sin reconfigurar nada. Los
  secretos de runtime (webhook, SMTP, passwords cifrados) no viajan en el backup.

## [0.16.51] — 2026-11-24

### Añadido

- **Edición de planes programados de SQL desde el panel**: el listado de
  `/sql` ahora ofrece la acción **Editar** en cada plan, que abre un modal
  con tipo, horario (cron), zona horaria, destino de almacenamiento,
  retención y verificación programada (`verify_cron`). El guardado emite
  `PUT /api/v1/admin/sql/plans/{id}` (ya soportado por el backend, que
  recalcula la próxima ejecución al cambiar horario/zona). Antes solo existía
  crear, pausar y eliminar.

## [0.16.50] — 2026-11-24

### Corregido

- **La carrera de Ceph RGW en el cierre de multipart tiraba backups enteros**:
  si el `CompleteMultipartUpload` tardaba más de 60 s, el cliente cortaba por
  timeout de cabecera y minio-go reenviaba el POST (cuerpo re-encaminable);
  Ceph rechazaba el duplicado con 500 *"This multipart completion is already
  in progress"* y el SDK lo reintentaba hasta 10 veces, siempre con el mismo
  resultado. Pasó de verdad en un backup de 38 GB (segmento 2446). Ahora:
  el timeout de cabecera del transporte es de 10 minutos (el primer complete
  tiene tiempo de terminar y responder), y si el complete falla igualmente
  se comprueba el objeto (`HeadObject`): la clave es dirección de contenido
  (lleva el SHA-256), así que si el objeto existe con el tamaño esperado la
  subida se da por buena — Ceph materializa el objeto aunque la respuesta se
  pierda. Si el abort de limpieza también falla, el error lo dice
  explícitamente (puede quedar un multipart huérfano en el bucket).

## [0.16.49] — 2026-11-24

### Añadido

- **«Reconectar» en la ficha del equipo**: nuevo endpoint
  `POST /admin/agents/{id}/reconnect-token` que genera un token de un solo
  uso (15 minutos) ligado al agente existente. El enrolamiento con ese token
  **reenlaza el mismo agente** —mismo ID, grupos, planes e historial
  intactos, API key rotada y certificado mTLS reemitido— en lugar de crear
  un equipo nuevo. Útil tras reinstalar un equipo o perder su identidad
  local. El botón aparece cuando el equipo está offline.

### Corregido

- **Agente que queda offline por drift de endpoint no se recuperaba solo**:
  si el endpoint configurado (p. ej. `https://nombre:8443`) deja de
  resolverse o es inalcanzable (el servidor cambió de URL o el DNS se rompió),
  el agente reintenta ahora el heartbeat contra su **URL de enrolamiento**
  tras 5 fallos seguidos; un heartbeat allí le devuelve la URL vigente y la
  adopta automáticamente. Antes reiniciar el servicio no servía de nada y
  solo quedaba re-enrolar a mano.
- **El instalador ya no crea equipos duplicados por accidente**: si el
  data-dir ya contiene un agente enrolado, el instalador (Windows/Linux/
  macOS) aborta con instrucciones claras. Para crear un equipo nuevo a
  propósito hay que definir `BDR_FORCE_REENROLL=1`; los tokens de
  reconexión generan un script sin ese guard.

## [0.16.48] — 2026-11-23

### Corregido

- **El diagnóstico del backend cabía fuera del panel**: el panel recorta los
  errores de job a 1000 caracteres, y con cuatro caminos probados el detalle
  del proveedor quedaba al final, cortado. Ahora el error abre con la
  respuesta del backend (cuerpo XML, headers enviados y `request-id`) y
  cierra con la lista compacta de caminos probados.

## [0.16.47] — 2026-11-23

### Corregido

- **El manifiesto del backup no subía a Hetzner Object Storage**: con 0.16.46
  los 85 segmentos (16 MiB) subieron correctamente, pero el manifiesto
  —un objeto de unos KB— fallaba con `400 InvalidRequest`. El destino
  recordaba el camino que necesitaron los segmentos y lo aplicaba al
  manifiesto; ahora **cada objeto escala por su cuenta** desde el camino más
  simple (PUT firmado → PUT sin firma de payload → PUT con `Content-MD5` →
  multipart de una parte), y los objetos grandes siguen reutilizando el que
  ya funcionó para no repetir rechazos por segmento.
- **Diagnóstico del backend en el error**: si ningún camino funciona, el
  error del panel incluye la respuesta HTTP del proveedor (código, cuerpo
  XML, `request-id`) y los headers enviados (tamaño, checksums, Object Lock),
  sin la firma. Con Ceph/Hetzner el cuerpo de la respuesta es la única pista
  cuando el mensaje llega vacío.

## [0.16.46] — 2026-11-23

### Corregido

- **Hetzner Object Storage rechaza los PUT directos grandes**: con el PUT
  único de 0.16.45 el primer segmento de 64 MiB fallaba al instante con
  `400 InvalidRequest`, mientras el backend sí había aceptado partes
  multipart de 16 MiB. Los segmentos pasan a **16 MiB** (cada uno en un PUT
  único) y, si el backend rechaza el PUT único de un objeto, la subida cae
  automáticamente a **multipart con partes de 8 MiB** para el resto del
  backup.
- Aplica a backups LXC, VM e imagen completa (misma tubería de segmentos).

## [0.16.45] — 2026-11-23

### Corregido

- **La subida a Hetzner Object Storage moría siempre en el segmento 22
  (~1,3 GB)** con `400 InvalidRequest` y mensaje vacío, también con cliente
  y conexión nuevos y tras 4 reintentos. El ciclo multipart de Ceph RGW
  (cada segmento de 64 MiB se partía en 4 partes de 16 MiB) es el que falla:
  los segmentos se suben ahora como **PUT único** (`DisableMultipart`),
  muy por debajo del límite de 5 GiB por PUT del proveedor.
- El error de subida incluye ahora el nombre del objeto y su tamaño para
  localizar el segmento que falla.

## [0.16.44] — 2026-11-23

### Corregido

- **El instalador Linux endurecido no dejaba escritura para el auto-update** —
  el unit del servicio (`ProtectSystem=strict` + `ReadWritePaths=/var/lib/bdr`)
  ponía en solo lectura del namespace de systemd los directorios donde el
  auto-updater opera (`/tmp` y, con el fix de la v0.16.37, el propio
  `/opt/bdr/bin`). El unit del instalador ahora permite escritura en
  `/opt/bdr` además del directorio de datos (`ReadWritePaths=/var/lib/bdr
  /opt/bdr`).
- **La colocación de agentes del auto-update fallaba con permission denied** —
  el destino (`/opt/bdr/agents/<binario>`) podía existir con un dueño previo
  ajeno al usuario del servicio (p. ej. ficheros root de una instalación
  previa); truncar un fichero existente exige permiso de escritura sobre el
  propio fichero y falla, así que ahora se elimina el destino antes de escribir
  el binario nuevo.

## [0.16.43] — 2026-11-23

### Corregido

- **El reintento de subida S3 nunca disparaba en el fallo flaky del segmento
  21**: `esRetryableS3` excluía `InvalidRequest` solo cuando el `RequestID`
  estaba vacío, pero S3 siempre asigna RequestID — el fallo esporádico de
  Hetzner Object Storage/Ceph trae el código con **mensaje vacío**. Ahora se
  reintenta cualquier `InvalidRequest` sin mensaje (el PUT es idempotente).
- El error final de subida ahora incluye el mensaje del backend además del
  HTTP code/RequestID para diagnóstico.

## [0.16.42] — 2026-11-23

### Corregido

- **Reintentos de subida S3 con conexión nueva** — el backup seguía
  fallando siempre en el segmento 21-22 (~1,3 GB / ~3 min, patrón
  determinista): reintentar sobre la misma conexión keep-alive envenenada
  (NAT/proxy/front sobrecargado) heredaba el fallo. Cada reintento de `putObject`
  ahora crea un cliente S3 nuevo (misma configuración) y el error final
  incluye código HTTP y RequestID del backend para diagnóstico.
- **Limpieza de backups incompletos endurecida** — el handler del panel
  (GET/POST `/api/v1/admin/jobs/{id}/cleanup-incomplete`) normaliza el
  prefijo (sin borde de barra), lista y borra solo los objetos no
  referenciados por manifiestos de restore points ya registrados, y se
  rechaza la limpieza si hay un backup hacia el mismo destino en curso.

## [0.16.41] — 2026-11-23

### Corregido

- **Los desinstaladores no se publicaban como assets de la release** — el
  paso «Publicar release» de `release.yml` usa una lista fija de globs y
  `dist/uninstall-*` no figuraba en ella: `make-release.sh` copiaba los
  scripts a `dist/` y los sumaba a `SHA256SUMS`, pero la subida los
  saltaba. Resultado en 0.16.40: `curl …/uninstall-agent.sh` devolvía 404
  y su `SHA256SUMS` referenciaba 4 ficheros inexistentes. Se añade el glob
  `dist/uninstall-*` a la subida y a las attestations de procedencia.
- Workaround mientras sale 0.16.41: los scripts están en el repositorio —
  `curl -fsSL https://raw.githubusercontent.com/juansoler/bdr/main/deploy/uninstall/uninstall-agent.sh -o /tmp/uninstall-agent.sh`.

## [0.16.40] — 2026-11-23

### Añadido

- **Desinstaladores oficiales para bdr-agent y bdr-control en los tres
  sistemas operativos** (`deploy/uninstall/`, publicados como assets de la
  release con su suma en `SHA256SUMS`, igual que los instaladores):
  - `uninstall-agent.sh` / `uninstall-agent.ps1` — Linux (systemd), macOS
    (launchd) y Windows (servicio SCM del panel **y** tarea programada del
    instalador de `deploy/agent/windows`).
  - `uninstall-control.sh` / `uninstall-control.ps1` — Linux, macOS y
    Windows (servicio, secretos de máquina, firewall y binarios).
  - Por defecto solo detienen el servicio y eliminan binarios: el estado,
    los secretos (`/etc/bdr`, `bdr.env`) y el repositorio Kopia con las
    copias **se conservan**. `--purge` / `-Purge` borra todo con
    confirmación explícita (y nunca toca repositorios externos NAS/S3).
  - El agente detecta instalaciones vía `.deb` (dpkg) y deriva el binario y
    la unidad al gestor de paquetes; en macOS/Windows purga solo los
    ficheros del agente en los data-dirs compartidos con el control.
- **Documentación de desinstalación** (`deploy/uninstall/README.md`):
  procedimiento por SO con comandos manuales equivalentes, orden recomendado
  (revocar agentes → desinstalar agente → desinstalar control → limpiar
  repositorio externo), teardown de Compose (`down -v`) y qué conserva cada
  modo. Enlazada desde el README y `deploy/README.md`.

## [0.16.39] — 2026-11-23

### Cambiado

- **El backup LXC vuelve a subir directamente al destino** — se elimina el
  archivo de staging local del agente (introducido en 0.16.33):
  `vzdump --stdout` se comprime con zstd en vuelo y se sube por segmentos
  al bucket sin escribir nada en el disco del nodo PVE. Motivo: el staging
  ocupaba en el nodo el tamaño comprimido del CT y un intento fallido lo
  dejaba completo en el root del PVE hasta el reintento o 48 h (riesgo de
  llenar el disco del hipervisor). El agente elimina al arrancar un backup
  los restos del staging antiguo (`DataDir/lxc-staging/`).
  - A cambio, un backup LXC interrumpido **ya no se reanuda**: el reintento
    regenera el archivo desde cero (un stream tar no es reproducible byte a
    byte, así que una subida a medias no es reanudable). Los objetos
    incompletos del intento se limpian desde el panel (0.16.35). La
    restauración LXC y los backups de VM/imagen/ficheros/SQL conservan su
    reanudación.
  - De paso, el registro de eventos del panel deja de inundarse durante la
    fase de vzdump: el progreso se reporta por segmento subido (64 MiB) y
    no por cada bloque leído.

### Corregido

- **Los backups LXC tomados con agentes 0.16.33–0.16.38 salieron
  doble-comprimidos** — el archivo de staging ya era zstd y la subida lo
  volvía a comprimir: los segmentos del destino contenían
  zstd(zstd(tar)) y `pct restore` solo descomprime una capa. La subida
  directa vuelve a un solo frame zstd; además, la restauración normaliza
  los dumps legacy: si tras descomprimir una capa aparece otro frame
  zstd, re-escribe el dump con una sola antes de llamar a `pct restore`,
  de modo que los backups de esa ventana de versiones vuelven a ser
  restaurables.

## [0.16.38] — 2026-11-23

### Corregido

- **El instalador Linux no reiniciaba el servicio al actualizar** —
  `systemctl enable --now` no toca un servicio ya activo: tras una
  actualización, el control seguía corriendo el binario viejo aunque
  `/opt/bdr/bin` ya tuviera el nuevo (y el panel seguía pidiendo la
  actualización que ya estaba instalada). Ahora, si el servicio está
  activo, el instalador lo reinicia; si no, lo arranca como siempre.

## [0.16.37] — 2026-11-23

### Corregido

- **El auto-actualizador del control fallaba en despliegues con /tmp de
  solo lectura** — `open /tmp/bdr-bundle-*.tar.gz: read-only file system`
  (ProtectSystem=strict o contenedor con root read-only). El bundle y el
  staging de la actualización se crean ahora junto al binario del control
  (directorio que el propio self-update ya usa para renombrar), con
  fallback al /tmp del sistema si aquel no fuera escribible.

## [0.16.36] — 2026-11-23

### Corregido

- **El staging de backups LXC fallaba en la primera ejecución** —
  `E_LXC_BACKUP: crear el archivo local de staging: … no such file or
  directory`: el directorio `DataDir/lxc-staging/` no se creaba antes de
  escribir el temporal. Ahora se crea antes de generar el archivo (y con
  test de regresión que cubre el fallo de arranque de vzdump).

## [0.16.35] — 2026-11-23

### Añadido

- **Limpieza de backups incompletos desde el panel** — cuando un backup de
  VM/LXC/imagen falla (o se cancela) después de haber subido objetos, el
  agente reporta en el resultado del fallo la carpeta del destino donde
  quedaron a medias (`dest_prefix`). El detalle del job en el panel
  muestra una tarjeta de limpieza: «Comprobar cuánto ocupa» (lista los
  objetos y su tamaño en S3, ruta física o SMB) y «Confirmar limpieza»
  (borra los objetos con respeto a Object Lock, con bypass si las
  credenciales lo permiten). El botón desaparece al limpiar y avisa de
  que **no conviene limpiar si se va a reintentar** (el reintento
  reutiliza esos objetos). La limpieza se audita.
- Depuración de dumps de restauración LXC abandonados de más de 48 h en
  el agente (solo reanudan los recientes).

## [0.16.34] — 2026-11-23

### Añadido

- **Candado de versión en backups de VM/LXC/imagen** — los agentes
  anteriores a 0.16.29 guardan esos backups sin la estructura
  `backup/<máquina>/<fecha>/` (y sin el nivel de nodo de 0.16.31). El
  plano de control ya no leva esos jobs para agentes desactualizados: el
  job falla en el momento con
  `E_AGENT_OLD: el agente (<versión>) es anterior a 0.16.29 y guardaría
  el backup sin la estructura backup/<máquina>/<fecha>/; actualiza el
  agente y reintenta`, en vez de almacenar en silencio un layout que ya
  no es el del producto. Actualiza el agente desde el panel (forzar
  actualización) o reinstalándolo en el nodo, y vuelve a lanzar el
  backup; los backups anteriores siguen restaurándose igual.

## [0.16.33] — 2026-11-23

### Añadido

- **Reanudación real de backups y restauraciones en todos los tipos** —
  un job que falla a mitad continúa en el siguiente intento donde quedó,
  en vez de empezar de cero:
  - **Backup LXC**: el archivo vzdump+zstd se guarda primero en un staging
    local del agente (`DataDir/lxc-staging/`, atómico por renombrado); si
    la subida falla, el reintento reutiliza ese archivo y solo sube los
    segmentos que faltan (los subidos se deduplican por clave de
    contenido). El staging se elimina al completar el backup y los restos
    de más de 48 h se depuran; la huella del config evita reutilizar el
    archivo de un CT destruido y recreado con el mismo VMID.
  - **Backup VM/imagen**: los segmentos van direccionados por contenido
    (SHA-256 en la clave) y a offsets fijos: el reintento re-lee la fuente
    y re-sube solo las regiones que cambiaron entre intentos (en un disco
    en reposo, casi nada). Ficheros (kopia) ya reanudaba nativamente.
  - **Restore VM (Proxmox)**: los streams escritos y verificados se
    registran en `DataDir/restore-state/` y el reintento se salta lo ya
    escrito; el estado se elimina al terminar bien.
  - **Restore LXC**: el dump de la restauración usa un nombre
    determinista por manifiesto y un estado por segmento; el reintento
    re-verifica los rangos ya descargados leyéndolos del fichero local
    (sin re-descargar) y descarga solo los que faltan o estén corruptos.
  - **image-fetch (bare-metal)**: los segmentos ya presentes en el
    directorio con el SHA-256 correcto no se descargan de nuevo.
  - **PG_DUMP**: si un intento anterior dejó un dump que verifica
    (`pg_restore --list`), el reintento lo reutiliza (mismo nombre único,
    misma URI estable) en vez de repetir el pg_dump; se conserva en fallo,
    se elimina al transferir y se depuran restos de más de 48 h.

## [0.16.32] — 2026-11-23

### Corregido

- **Subidas S3 reintentan fallos transitorios del backend** — Hetzner
  Object Storage (backend Ceph RGW) devuelve de forma esporádica un
  `400 InvalidRequest` sin mensaje ni RequestID durante subidas de gran
  volumen (mismo caso documentado en clientes WAL-G y Terraform); el
  FAQ de Hetzner pide reintentar en el cliente. El agente reintentaba
  solo con el reintento del job (que re-empezaba y paraba en el mismo
  punto por suerte del backend). Ahora `putSegment`/`putRaw` del destino
  S3 reintentan hasta 3 veces con espera creciente (3/6/9 s) ante:
  fallos de transporte, errores 5xx, `SlowDown`/`InternalError`/
  `ServiceUnavailable`/`RequestTimeout` y los `InvalidRequest` sin
  mensaje ni RequestID de esos backends. Los PUT son idempotentes (clave
  y contenido fijos): reintentar no duplica ni corrompe objetos. Los 400
  con detalle (firma, argumentos, checksums) siguen fallando rápido.

## [0.16.31] — 2026-11-23

### Cambiado

- **Estructura de backups de VM y LXC con nivel de nodo Proxmox** — los
  objetos se organizan ahora como
  `backup/<nodo-proxmox>/<vm-o-ct>/<fecha>/<namespace>/` (p. ej.
  `backup/pve1/web-105/2026-11-23/lxc/ct105-seg0000-abc123`), agrupando por
  servidor Proxmox y por guest dentro de él. El nodo lo aporta el servidor
  al despachar el job (inventario de Proxmox); si no viniera, la ruta
  conserva solo el nivel del guest. Los backups de imagen (máquinas físicas,
  sin Proxmox) siguen como `backup/<plan>/<fecha>/image/`.
- La reanudación incremental sigue apuntando exactamente a la carpeta del
  día del guest; restauración y borrado usan las claves completas del
  catálogo, por lo que los puntos creados con la estructura anterior
  siguen restaurándose y borrándose sin cambios.

## [0.16.30] — 2026-11-23

### Corregido

- **Servidores Linux no podían aprovisionar el repo Kopia de un destino S3**
  (`E_REPO_PROVISION: kopia: error: unknown long flag '--no-use-keychain'`)
  — el CLI de kopia registra las flags del keychain únicamente en builds de
  macOS (`setupOSSpecificKeychainFlags` en `cli/app.go`), y bdr las pasaba
  incondicionalmente desde la 0.11.4. Ahora un helper compartido
  (`packages/kopiacli.CredentialFlags`) añade `--no-use-keychain` solo en
  darwin y deja `--no-persist-credentials` (global) en todos los sistemas.
  Afecta a: aprovisionamiento/conexión de repositorios de destinos
  (servidor, `storageEnsureRepo`), réplica `repository sync-to s3` y las
  conexiones kopia del agente. Hetzner Object Storage vuelve a funcionar
  sin pasos manuales tras actualizar el servidor.

## [0.16.29] — 2026-11-23

### Añadido

- **Estructura de backups por máquina y fecha en el destino** — los
  backups de imagen completa, VM (Proxmox) y LXC se organizan ahora en el
  bucket S3, la ruta física o el recurso SMB como
  `backup/<máquina>/<fecha>/<namespace>/…` (p. ej.
  `backup/servidor-01/2026-11-23/image/disk0-seg0000-abc123` y
  `…/manifest-<id>.json`), sin mezclar objetos de equipos distintos en el
  mismo nivel del bucket.
  - Máquina: nombre del plan (imagen), de la VM (`qm config`) o del
    contenedor (`pct config`); se normaliza con `sanitizeMachine` y, si el
    nombre viene vacío, cae a `unnamed` / `vm<VMID>` / `ct<VMID>`.
  - Fecha: `YYYY-MM-DD` en UTC; cada ejecución de un día repite carpeta, y
    la reanudación incremental reutiliza exactamente los segmentos de esa
    misma carpeta (el listing del destino S3 ahora apunta al prefijo de la
    máquina/fecha del día, antes listaba todo el namespace).
  - El prefijo del destino (`creds.Prefix`) se respeta delante de
    `backup/` en destinos S3 con prefijo configurado.
  - Compatibilidad total: restauración (`RestoreVM`/`RestoreLXC`),
    `image-fetch`, `image-write` y el borrado de puntos de restauración
    siguen usando las claves completas guardadas en el catálogo y en el
    manifiesto — los backups anteriores a esta versión siguen
    restaurándose y borrándose igual.

## [0.16.28] — 2026-11-23

### Añadido

- **Terminal remota real en Windows con ConPTY** — hasta ahora era un stub
  («ConPTY no implementado en Fase 1») y «Abrir consola» fallaba siempre en
  Windows. Implementación completa: `CreatePseudoConsole` + shell atado por
  atributo de proceso (`PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE`), pipes de
  entrada/salida bombeadas por el canal de terminal, resize en vivo
  (`ResizePseudoConsole`) y código de salida del shell.
  - Shell por defecto en Windows: **PowerShell** (`powershell -NoLogo`);
    `cmd` también disponible (el gestor de shells del servidor lo publica).
  - La terminal corre como SYSTEM en la sesión del servicio (equivalente al
    shell root de los agentes Linux — operación administrativa por diseño).
  - Refactor de la sesión de terminal (PTYSession con In/Out/Resize/
    WaitExit/Terminate neutros por plataforma): unix sin cambios de
    comportamiento, Windows con ConPTY nativo.

## [0.16.27] — 2026-11-23

### Corregido

- **Windows: el teclado no llegaba a los consolas (cmd/PowerShell elevados)**
  — las teclas iban por `KEYEVENTF_UNICODE` (VK_PACKET), que los consolas
  no procesan de forma fiable, y las teclas especiales viajaban con
  scancode 0. Ahora el teclado es **híbrido**: teclas especiales y ASCII
  imprimible (letras, dígitos, espacio) se inyectan como **VK real +
  scancode** (`MapVirtualKeyW`); el resto de caracteres (acentos, símbolos)
  sigue por UNICODE — independiente del layout. Los consolas reciben el
  teclado con el mismo camino que el teclado físico.

### Añadido

- **Portapapeles bidireccional con el equipo remoto** (Windows):
  - Local → equipo: cajón «Portapapeles» en el visor — pegas el texto
    (Ctrl+V nativo del navegador, funciona incluso por HTTP), botón
    «→ Enviar al equipo» y Ctrl+V en la app remota lo pega.
  - Equipo → local: el helper vigila el portapapeles remoto
    (`GetClipboardSequenceNumber`) y publica el texto al visor cuando
    cambia; se muestra en el cajón y se intenta copiar al portapapeles
    local (`navigator.clipboard` si el contexto es seguro; si no, botón
    «← Copiar» con selección).
  - Protocolo de tiles: `msgClipboardText` (0x05, equipo→visor) y
    `msgClipboardSet` (0x14, visor→equipo), texto UTF-8 acotado a 400 KB,
    sin eco del cambio que produce el propio helper.

## [0.16.26] — 2026-11-22

### Corregido

- **Windows: las ventanas elevadas (admin) bloqueaban el control en
  silencio** — el token de `WTSQueryUserToken` es el **filtrado de UAC**
  (integridad media): UIPI descarta la entrada de SendInput hacia ventanas
  de integridad superior *sin fallar*. Ahora el helper usa el **token
  completo del usuario** (TokenLinkedToken cuando existe): mismo usuario,
  sin escalar privilegios (el servicio ya es SYSTEM), pero con integridad
  suficiente para controlar también ventanas de administrador. Si el
  usuario es estándar (sin token partido), sigue como antes.
- **Panel: parpadeo por zonas en el refresco** — el handler de
  `screen_info` borraba el canvas entero en CADA frame (`canvas.width = w`
  reinicia el bitmap) antes de que llegaran los tiles: cuadros que se
  apagaban y encendían. Ahora solo redimensiona y limpia cuando el tamaño
  del escritorio cambia de verdad.

## [0.16.25] — 2026-11-22

### Añadido

- **Información de red en los equipos**: la barra lateral ya recoge interfaces
  del inventario del agente, pero el panel no las mostraba.
  - Tabla de «Equipos»: nueva columna «Red» con la IP primaria y cuántas
    interfaces están activas; la búsqueda también filtra por IP o MAC.
  - Ficha del equipo: IP primaria e interfaces en «Contacto», nuevas
    baldosas «IP primaria» e «Interfaces» y sección «Interfaces de red» con
    nombre, estado (up/down), MAC y direcciones de cada interfaz (la IP
    primaria resaltada).

### Corregido

- **Barra lateral inalcanzable en pantallas bajas**: el contenido del menú
  (~950 px con 10 secciones y pie) desborda los `h-screen` del elemento
  sticky, y al estar fijado el scroll de la página nunca lo revela — los
  últimos enlaces y el pie (estado de API, «Comprobar», «Salir») quedaban
  fuera del alcance. Ahora la barra se desplaza dentro de sí misma con el
  scrollbar fino y su contenido se compacta (menos paddings) para caber en
  las resoluciones habituales.

## [0.16.24] — 2026-11-22

### Añadido

- **Cursor remoto visible en el panel** (Windows): `BitBlt` nunca captura el
  cursor — lo dibuja la pipeline de vídeo por encima del escritorio. Con la
  0.16.22 la entrada YA se inyectaba con éxito (`primera entrada inyectada
  con éxito` en el log del helper), pero el operador no veía dónde apuntaba
  y percibía «no responde». El helper envía ahora la posición del cursor
  (`GetCursorPos`, solo cuando cambia; mensaje `msgCursor` del protocolo de
  tiles — el mismo truco que MeshCentral con `MNG_KVM_MOUSE_CURSOR`) y el
  visor la dibuja como flecha SVG escalada sobre el canvas.

## [0.16.23] — 2026-11-22

### Añadido

- **Detección automática de instancias al elegir el agente** (SQL Server y
  PostgreSQL): un job de discovery con polling corto rellena el formulario
  del panel sin que el operador escriba nada.
  - **SQL Server**: job `SQL_DISCOVER` que explota el discovery por
    registro de Windows (`connector.Discover`, existente desde el primer
    día) — rellena servidor/instancia con la instancia por defecto y
    muestra las detectadas. Solo Windows (SQL Server en Linux queda
    manual).
  - **PostgreSQL**: job `PG_DISCOVER` con heurística por SO — claves de
    servicio `postgresql-*` del registro de Windows (versión deducida del
    `ImagePath`), `pg_lsclusters` en Debian/Ubuntu y `systemctl` como
    fallback; rellena el puerto sugerido.
  - API: `POST /api/v1/admin/{sql,pg}/discover`. Best-effort: si no hay
    instancias o el SO no las detecta, la operativa manual sigue intacta.

## [0.16.22] — 2026-11-22

### Corregido

- **Windows: SendInput nunca inyectaba nada** (ratón y teclado muertos con
  la pantalla visible) — los argumentos estaban invertidos: se pasaba el
  puntero al INPUT como `cInputs` y `1` como `pInputs` → Windows leía la
  dirección 0x1 y devolvía `ERROR_NOACCESS` («acceso no válido a la
  ubicación de memoria») en el primer evento. El log de la 0.16.21 lo
  delató (`rc=0` + ese mensaje exacto). Orden canónico restaurado:
  `SendInput(cInputs=1, pInputs, cbSize)`.
- **Instalador del servidor en sistemas sin `sudo`** (Debian minimal, PVE):
  la inicialización del repositorio Kopia usaba `sudo -u bdr` y moría con
  `sudo: command not found`, dejando la instalación a medias. Ahora se
  inicializa como root (el instalador ya lo exige) y se transfiere al
  usuario del servicio con `chown` — mismo resultado, cero dependencia de
  sudo. Aplica a `install-linux.sh`, `install-macos.sh` y a la copia raíz
  `install.sh`.
- **Instalador manual del agente Linux**: mismo problema con
  `sudo -u bdr-agent` en el enrolamiento — ahora root + `chown` del
  data-dir.

## [0.16.21] — 2026-11-22

### Corregido

- **Windows: la entrada del operador no se inyectaba** (pantalla visible,
  sin control) — SendInput corría en la goroutine del stdin, sin el hilo
  bloqueado ni el binding de escritorio de la captura. Ahora la inyección
  la hace el **mismo hilo bloqueado que captura**: el goroutine de stdin
  solo encola los eventos y el bucle de captura los drena antes de cada
  frame (mismo patrón que el mainloop de MeshCentral).
- **DPI-awareness del helper**: sin `SetProcessDPIAware`, Windows
  virtualiza las métricas en pantallas escaladas (125/150 %) — la captura
  salía reescalada y las coordenadas de entrada no coincidían. Ahora el
  helper es DPI-aware y captura a resolución física.

### Añadido

- **Windows Server Core / Nano Server detectados y rechazados con error
  claro**: no tienen escritorio gráfico que compartir — el fallo GDI
  («BitBlt: handle invalid») solo confundía. Detección por
  `InstallationType` del registro; el visor muestra el mensaje honesto.
- El helper registra en su log los fallos de `SendInput` (con código) y
  la primera entrada inyectada con éxito — separa «la entrada no llega»
  de «SendInput la rechaza».

## [0.16.20] — 2026-11-22

### Añadido

- **Motor PostgreSQL (pg_dump/pg_restore)** con paridad sobre la
  infraestructura común (jobs, transferencia SMB/S3, catálogo, panel):
  - **Jobs del agente**: `PG_DUMP` (formato custom comprimido, con
    verificación `pg_restore --list` tras cada dump), `PG_RESTORE`
    (createdb opcional para motores limpios y `--clean --if-exists` para
    reemplazo, destino en otra máquina incluido), `PG_VERIFY` e
    `PG_INVENTORY` (bases con owner, template y si son volcables).
    Errores accionables si falta el cliente PostgreSQL en el host.
  - **API**: `POST /api/v1/admin/pg/{dump,restore,verify,inventory}` y
    `GET /api/v1/admin/pg/restore-points`. Ingesta de los dumps como
    puntos de restauración Kind `pg`. Restore destructivo con
    `confirm=true`.
  - **Panel**: pestaña PostgreSQL con dump manual, inventario de bases,
    puntos y asistente de restauración.
  - Las contraseñas no viajan por la API: el agente usa la variable de
    entorno `BDR_PG_PASSWORD` de su servicio (o `.pgpass`), igual que el
    motor SQL usa SSPI.
  - Fase 2 (posterior): PITR físico con `pg_basebackup` + archivado WAL.

## [0.16.19] — 2026-11-22

### Corregido

- **Restauración SMB: URIs de configuraciones anteriores** (hallazgo del
  lab): la URI del catálogo se generó con la configuración del destino de
  entonces; si la ruta o el prefijo del destino cambian después, el
  segmento del subdirectorio sobra o falta al descargar y el restore
  falla con «file does not exist». El Fetch SMB prueba ahora la ruta tal
  cual y, si no existe, con/sin el segmento del subdirectorio — siempre
  dentro del share — y el error final lista las rutas probadas.

## [0.16.18] — 2026-11-22

### Corregido

- **SQL Server: el job de restauración llegaba al agente sin destino de
  almacenamiento** (hallazgo del lab): sin él, el agente no puede
  descargar la cadena del repo y el job fallaba con «el job SQL requiere
  un destino de almacenamiento». Ahora el eslabón de la cadena calculada
  expone el `target_id`, el panel lo envía y el control lo deriva del
  catálogo si la petición no lo trae.

## [0.16.17] — 2026-11-22

### Corregido

- **Panel: el asistente de restauración SQL fallaba con 400** (hallazgo
  del lab): el checkbox de confirmación recogía el visto bueno del
  operador pero el cuerpo del POST no incluía `confirm: true`, que la API
  exige para el restore destructivo. Ahora se envía.
- **Panel: tamaños menores de 1 GiB se mostraban como «0 GiB»** — ahora
  en MB con un decimal.

## [0.16.16] — 2026-11-22

### Añadido

- **SQL Server: restauración desde el catálogo con asistente (RF-42)**:
  - Constructor de la cadena mínima FULL → DIFF → LOG desde los puntos
    del catálogo, con continuidad de LSN (comparación big.Int), corte
    temporal opcional (STOPAT) y detección de huecos con error explícito.
    Base = último FULL no COPY_ONLY; un DIFF es válido si hereda el
    `database_backup_lsn` del FULL base.
  - Endpoint `POST /api/v1/admin/sql/restore-chain` que devuelve la
    cadena ordenada (URIs en orden de aplicación) o `valid=false` con el
    motivo (falta un FULL, hueco de logs…).
  - **Asistente en el panel**: botón Restaurar en los puntos SQL → modal
    con base destino (in situ u otro nombre con aviso de MOVE), punto en
    el tiempo, cadena calculada visible (tipo, fin, LSN, tamaño) y
    confirmación destructiva obligatoria antes de lanzar el job.
  - **Restauración en otra instancia**: el asistente permite elegir el
    agente/servidor/instancia de destino — la cadena se calcula sobre los
    puntos del origen y el job se ejecuta en el agente destino. Motor
    limpio: mismo nombre de base sin MOVE; destino existente: WITH
    REPLACE.

### Corregido

- **Puntos de recuperación (general)**: los puntos SQL ya no muestran el
  botón de restauración de ficheros (abría el flujo RESTORE_FILE y
  fallaba con «el destino debe ser una ruta absoluta», hallazgo del
  lab); en su lugar enlazan a la pestaña SQL Server.

## [0.16.15] — 2026-11-22

### Mejorado

- **SQL Server: el error 262 de `RESTORE VERIFYONLY` se traduce a la acción
  concreta** (hallazgo del lab P-25): VERIFYONLY crea internamente una
  base temporal y exige el rol de servidor `dbcreator` para el login del
  agente. Cuando falta, el mensaje del job explica el permiso requerido y
  la sentencia exacta `ALTER SERVER ROLE dbcreator ADD MEMBER [...]`
  en vez del error T-SQL crudo.

## [0.16.14] — 2026-11-22

### Corregido

- **SQL Server: la captura de LSNs fallaba tras un backup correcto**
  (hallazgo del lab P-26 en real): los LSN de `msdb.dbo.backupset` son
  `numeric(25,0)` — hasta 25 dígitos — y un LSN real de 21 dígitos
  (`338420000000652000001`) desborda `uint64`, matando el job con
  «value out of range» **después** de haber transferido el backup al
  repositorio. El tipo interno `connector.LSN` pasa a texto decimal
  validado con comparación `big.Int` (la validación de cadenas por LSN
  sigue siendo numérica), el catálogo PostgreSQL inserta con cast
  explícito a `numeric(25,0)` y los resultados de jobs ya los llevaban
  como texto. Sin cambio de contrato externo.

## [0.16.13] — 2026-11-22

### Corregido

- **SQL Server: el staging se pregunta a la propia instancia** — el acceso
  directo al registro de Windows (0.16.12) falló en el host de laboratorio
  (las claves `MSSQL<n>.<instancia>` no estaban donde se esperaban). Vía
  canónica e independiente de versión/instancia: `xp_instance_regread`
  sobre `BackupDirectory` ejecutado contra la instancia, con fallback a la
  ruta de datos por defecto (`SERVERPROPERTY('InstanceDefaultDataPath')`).
  Resolución final: `BDR_SQL_STAGING` → directorio reportado por la
  instancia → temp del proceso. Restore, verify y custodia usan la misma
  resolución.

## [0.16.12] — 2026-11-22

### Corregido

- **SQL Server: staging escribible por la cuenta del servicio SQL**
  (hallazgo del lab P-24): el staging por defecto caía en el temp del
  agente (`C:\WINDOWS\SystemTemp`), que la cuenta del servicio de SQL
  Server no puede escribir — el BACKUP moría con error 3201/OS 5
  «Acceso denegado». Ahora el default en Windows es el `BackupDirectory`
  de la instancia, leído del registro (`MSSQL<n>.<instancia>`), donde SQL
  escribe por definición y el agente (SYSTEM) lee sin problema.
  `BDR_SQL_STAGING` conserva la prioridad; fuera de Windows sigue el temp
  de lab. El progreso del job muestra el staging elegido.

## [0.16.11] — 2026-11-22

### Corregido

- **SQL Server: el backup fallaba con error 102 de T-SQL** (hallazgo del
  lab P-28, primer backup real contra SQL Server 2022): el motor generaba
  `BACKUP DATABASE N'nombre'`, pero el nombre de base en
  `BACKUP/RESTORE DATABASE|LOG` es un **identificador**, no un literal de
  cadena. Ahora se genera `[nombre]` con escape de corchetes (`]` doblado);
  los apóstrofos son legales dentro de los corchetes. `MOVE`, `STOPAT` y
  `DISK` siguen siendo literales (posición correcta en la sintaxis).

## [0.16.10] — 2026-11-22

### Corregido

- **Panel: el auto-inventario de SQL Server se disparaba por cada tecla**
  (hallazgo del laboratorio): al escribir `LOCALHOST` en el campo
  servidor, el efecto lanzaba un job `SQL_INVENTORY` por letra (`L`,
  `LO`, `LOC`…), fallando contra hostnames inexistentes y ensuciando el
  histórico de trabajos. Ahora espera 700 ms tras dejar de escribir y
  cada tecla cancela el intento anterior; el valor se recorta antes de
  usarse. Un job por nodo, no por tecla.

## [0.16.9] — 2026-11-22

### Añadido

- **SQL Server: verificación programada y DBCC CHECKDB (RF-44)**: campo
  `verify_cron` opcional en los planes SQL — VERIFYONLY periódico del
  último backup del plan contra el destino, con deduplicación y
  reprogramación automática. Job nuevo `SQL_CHECKDB` que ejecuta
  `DBCC CHECKDB (…) WITH NO_INFOMSGS, ALL_ERRORMSGS`: base sana → OK;
  corrupción → el job falla con los mensajes de DBCC y el control plane
  levanta alerta. Endpoint `POST /api/v1/admin/sql/checkdb` y botón en el
  panel.
- **SQL Server: cifrado nativo y custodia de certificados (RF-45)**:
  `WITH ENCRYPTION` (AES_128/192/256 por certificado de master) en
  backups y planes (`encrypt_cert`, con validación dura: cifrar sin
  custodia → rechazado). Job `SQL_CERTBACKUP` custodia el `.cer` y el
  `.pvk` (cifrado con contraseña generada por el control y guardada
  sellada) en el destino de almacenamiento. Alerta crítica
  `sql_cert_missing` cuando un backup llega cifrado sin custodia
  registrada (medio irrecuperable); se resuelve sola al custodiar.
- **SQL Server: runbook de master (RF-46)**: `bdr-sql runbook-master`
  genera el procedimiento single-user exacto (NET STOP, sqlservr -m,
  RESTORE, arranque) con el orden de restauración de instancia completa.
- **Panel: inventario de bases automático**: al elegir agente+servidor en
  la pestaña SQL Server, el panel consulta la caché del control plane
  (`GET /api/v1/admin/sql/databases`) y si no existe dispara el job de
  inventario y espera el resultado para poblar el selector de bases
  (recovery model, estado, bases de sistema).

### Corregido

- **SQL Server: `MSSQLSERVER` es la instancia por defecto y no se nombra**
  (hallazgo del lab P-24): conectar a `host\MSSQLSERVER` falla con error
  87 del ODBC. El conector normaliza ahora la instancia por defecto fuera
  del DSN y también acepta `host\instancia` escrito en el campo servidor.
- Los puntos de restauración SQL heredan el `PlanID` del job (necesario
  para la verificación programada y la correlación en el panel).

## [0.16.8] — 2026-11-22

### Corregido

- **Windows: selección de sesión interactiva** — se enumeran las sesiones
  WTS y se elige la primera ACTIVA con usuario, con fallback a la de consola
  física. Cubre el caso RDP: `WTSGetActiveConsoleSessionId` solo mira la
  consola física, y en un equipo gestionado por RDP la sesión activa (la que
  tiene el escritorio) es otra — el helper nacía en la sesión equivocada y
  GDI fallaba con «handle invalid».
- **Motivo del fallo del helper sin etiquetas canned**: nuevo mensaje
  `msgHelperError` del protocolo interno — el helper envía por el pipe el
  texto real del fallo antes de salir (su stderr va a NUL) y el agente lo
  muestra verbatim en el panel y en su log. Los mensajes por exit code
  quedan solo como fallback; el falso «captura GDI no disponible» que
  ocultaba el error concreto desaparece.

## [0.16.7] — 2026-11-22

### Corregido

- **Windows: tras autoactualizarse, el agente tardaba minutos en volver (o
  parecía seguir en la versión antigua hasta reiniciar el servicio a mano)** —
  el reinicio salía con `exit(1)` y delegaba en la recuperación del SCM, que
  cuenta cada salida como FALLO del servicio: con `restart/5000, restart/
  10000, restart/300000` y `reset= 86400`, la tercera autoactualización del
  día caía en la ranura de 5 minutos. Síntomas observados: el binario nuevo
  quedaba en disco (`bdr-agent.exe`), el panel seguía mostrando la versión
  vieja y, al reiniciar a mano, aparecía la nueva. Además, si el operador
  re-lanzaba el instalador del panel mientras esperaba, el re-enrolamiento
  creaba fichas de equipo duplicadas (cada una con una versión distinta).
  Ahora el agente para **en limpio** (`SERVICE_STOPPED`, código 0 — no
  consume la recuperación del SCM, que queda para crashes reales, y no genera
  eventos 7031/7034) y un helper interno (`bdr-agent service-restart`) espera
  la salida del proceso y arranca el servicio vía SCM en 1-2 s con el binario
  nuevo. Nota de despliegue: el fix viaja en el binario nuevo, así que la
  actualización HACIA 0.16.7 puede seguir necesitando un reinicio manual del
  servicio; a partir de ella, las siguientes son automáticas.
- **El relevo en consola/tarea programada heredaba stdio inválido**: en
  procesos sin consola los handles estándar son NULL/muertos y `cmd.Start`
  falla con «The handle is invalid» — el agente quedaba vivo con el binario
  viejo mientras el nuevo ya estaba en disco. Ahora el hijo solo hereda
  stdio cuando es utilizable (`Stat` correcto) y arranca desacoplado
  (`CREATE_NO_WINDOW`).

## [0.16.6] — 2026-11-22

### Corregido

- **Windows: el helper no aterriza en la sesión interactiva del usuario** —
  el log de 0.16.5 lo acusa: «escritorio interactivo no abrible» +
  «BitBlt: The handle is invalid» con DC y DIB válidos. Lanzado con el
  token de WTSQueryUserToken, el proceso puede quedar en la sesión del
  servicio (0), donde WinSta0 no tiene escritorio real (GetDC «funciona»,
  BitBlt falla). Ahora se aplica el patrón canónico de «iniciar proceso
  interactivo desde un servicio»: `DuplicateTokenEx(TokenPrimary)` +
  **`SetTokenInformation(TokenSessionId)` explícito** con la sesión de
  consola antes del `CreateProcessAsUser`.

### Añadido

- El helper registra su contexto de seguridad en el log:
  sesión del proceso, window station, escritorio del hilo y usuario
  (DOMAIN\usuario) — el diagnóstico decisivo para este tipo de fallo;
  y el fallo de BitBlt incluye ahora también el oldBmp (detecta fallos
  de SelectObject).

## [0.16.5] — 2026-11-22

### Corregido

- **Windows: panic del helper 0.16.4 en el binding de escritorio** —
  `GetThreadDesktop` y `SetThreadDesktop` son funciones de **user32.dll**
  (los escritorios son objetos USER), no de kernel32. El log de
  diagnóstico de la 0.16.4 lo localizó con stack exacto
  («Failed to find GetThreadDesktop procedure in kernel32.dll»); se
  corrige la DLL y el helper continúa hasta la captura real.

## [0.16.4] — 2026-11-22

### Corregido

- **Windows: el helper 0.16.3 moría en silencio y el motivo se perdía por
  dos vías a la vez**:
  - El `recover` del helper estaba instalado DESPUÉS del binding de
    escritorio: un panic en esa fase (stderr→NUL) mataba el proceso sin
    dejar rastro — el log solo tenía «iniciado». Ahora el recover cubre
    todo el cuerpo y cada paso registra línea en
    `%ProgramData%\bdr\screenhelper.log` (LockOSThread, binding, GDI,
    primer frame, stdin).
  - **Carrera exit-code**: el EOF del pipe del helper llega antes de que
    `WaitForSingleObject` publique el código de salida — el agente leía
    «aún vivo» y reportaba un falso «finalizó (código 0)». Ahora espera
    acotada (3 s) al exit code antes de componer el motivo, y los motivos
    por código distinguen pánico (2) de fallo GDI (1) de canal cerrado (0).
- El agente registra ahora en su propio log el ciclo del helper
  («helper de sesión lanzado» / «helper terminó, reason=…») además del
  fichero del helper: dos fuentes independientes para diagnosticar.

## [0.16.3] — 2026-11-22

### Corregido

- **Windows: «BitBlt falló: The handle is invalid» en cada sesión** —
  los DC de `GetDC` y el binding de escritorio (`SetThreadDesktop`) son
  **estado por hilo**, y las goroutines de Go migran entre hilos del SO: el
  DC de pantalla creado en un hilo se usaba en otro. Diagnóstico confirmado
  con el log del helper (0.16.2). Solución canónica:
  - El helper bloquea su goroutine de captura a un único hilo
    (`runtime.LockOSThread`) y fija ahí el escritorio interactivo
    (`OpenInputDesktop` + `SetThreadDesktop`, con el nombre del escritorio
    en el log).
  - El DC de pantalla se adquiere **fresco en cada frame** y se libera al
    terminar — inmune a cambios de escritorio activo (UAC, bloqueo), el
    mismo motivo por el que MeshCentral re-adquiere el DC por captura.
  - `BitBlt` registra en el fallo los handles y la geometría (vx/vy/wxh)
    para diagnóstico inmediato.

## [0.16.2] — 2026-11-22

### Añadido

- **Log de diagnóstico del helper de sesión Windows**: `%ProgramData%\bdr\screenhelper.log`
  registra inicio (pid/versión), resultado de la inicialización GDI, primer
  frame capturado (dimensiones), fin del canal y panics con stack — el
  stderr del helper va a NUL para no contaminar el stream de tiles, así que
  sin este fichero los fallos internos eran invisibles.

### Documentado

- El acceso por pantalla comparte el **escritorio gráfico** del equipo
  gestionado: un host sin sesión gráfica (p. ej. Proxmox headless, servidores
  solo-TTY) no puede compartir pantalla — por diseño. La prueba debe hacerse
  en equipos con escritorio (Windows con usuario logado, Linux con X11).

## [0.16.1] — 2026-11-22

### Corregido

- **Windows: la captura GDI fallaba siempre** — `GetDIBits` se llamaba con el
  bitmap aún seleccionado en el DC (MSDN lo prohíbe: comportamiento
  indefinido). Ahora se usa `CreateDIBSection`: GDI entrega los píxeles
  directamente en memoria y el `BitBlt` escribe sobre ese buffer sin pasos
  intermedios. Era la causa del «finalizó (código 0)» en Windows.
- **Motivo real de terminación visible en el panel**: los backends (helper
  Windows, X11 nativo, bridge VNC) informan ahora la causa de la muerte —
  el agente la envía como `screen_error` y el visor la muestra tal cual
  (p. ej. «el helper falló: captura GDI no disponible», «la captura X11
  falló de forma persistente: …»). El agente también lo registra en su log.
- El helper de Windows ya no comparte el pipe de stdout con su stderr: un
  panic del helper no puede corromper el stream de tiles (stderr → NUL) y
  el agente reporta el código de salida del helper como motivo.
- Linux: si la profundidad del servidor X no entrega un framebuffer BGRA de
  24/32 bpp, la sesión falla con mensaje claro en vez de pintar basura.
- Panel: comprobación previa de protocolo — si el agente aún es 0.15.x
  (RFB/noVNC), el visor avisa «actualiza el agente a 0.16.0+» en vez de
  fallar con un error confuso tras el handshake.

## [0.16.0] — 2026-11-22

### Añadido

- **Escritorio remoto nativo con protocolo de tiles (estilo MeshCentral)** —
  ya no hay que instalar ningún servicio VNC de terceros. El agente captura
  el escritorio él mismo, divide en tiles de 64 px, detecta cambios por CRC
  y envía solo los tiles modificados codificados en JPEG (calidad y ritmo
  ajustables por el visor). El panel sustituye noVNC por un visor canvas
  propio con entrada de ratón/teclado en el mismo canal WebSocket.
  - **Windows**: el servicio (sesión 0) lanza `bdr-agent screenhelper`
    dentro de la sesión interactiva del usuario (`WTSQueryUserToken` +
    `CreateProcessAsUser` → WinSta0\Default, mismo patrón que el `--slave`
    de MeshCentral). El helper captura con GDI (`BitBlt`+`GetDIBits`,
    escritorio virtual completo multi-monitor) e inyecta entrada con
    `SendInput`. Sin CGO, sin VNC externo.
  - **Linux**: captura X11 nativa (`XGetImage` + XTEST vía jezek/xgb, sin
    CGO), con resolución de `XAUTHORITY` del usuario de consola; fallback
    automático a x11vnc bajo demanda (solo loopback) si X11 no es accesible.
  - **macOS**: bridge cliente VNC contra el «Compartir pantalla» integrado
    del sistema (toggle nativo, sin instalaciones); la captura CoreGraphics
    nativa queda como mejora futura (requeriría CGO o permisos TCC).
  - **Protocolo de tiles** documentado en contracts (screen_info, tile JPEG,
    mouse, key por keysym, quality, refresh); framing interno por stdio
    para el helper de Windows. El relay del servidor no cambia (bytes opacos).
  - Panel: canvas con escala automática manteniendo aspecto, Ctrl+Alt+Supr,
    refresco, pantalla completa, liberación de modificadores al perder foco.
  - Eliminada la dependencia `@novnc/novnc` (MPL) del panel.

### Cambiado

- El stream de la sesión de pantalla transporta el protocolo de tiles en
  lugar de RFB/VNC (el visor de la 0.15.0 no es compatible con agentes
  0.16.0 y viceversa: sesiones nuevas, mismo endpoint).

## [0.15.1] — 2026-11-22

### Cambiado

- **Backups de imagen y VM mucho más ligeros con discos dispersos** — la
  captura (`BACKUP_VM` y `BACKUP_IMAGE`) ahora segmenta de forma híbrida:
  el segmento de 64 MiB se escanea en runs de 4 MiB y
  - si está todo a ceros no se sube nada (como antes),
  - si la mitad o más del segmento tiene datos se sube entero (como antes,
    en una sola petición),
  - si está disperso **solo se suben los runs con datos** (4 MiB) y los
    huecos se coalescen en streams `Zero`.
  Un solo byte no nulo en un espacio libre fragmentado pasa de costar
  64 MiB subidos a costar 4 MiB. El manifiesto no cambia de formato
  (compatible con agentes y restores anteriores); el resultado del job
  añade `bytes_uploaded` para ver lo realmente transferido frente a los
  bytes leídos del disco.

### Corregido

- **`image-write` con streams a cero**: el despliegue bare-metal fallaba al
  intentar abrir un fichero inexistente para los segmentos marcados como
  cero en el manifiesto; ahora escribe ceros en su offset sin abrir nada.

## [0.15.0] — 2026-11-22

### Añadido

- **Acceso por pantalla (VNC) en el navegador** — gemelo del canal de terminal
  remota: mismo modelo de relay (agente conecta saliente, servidor solo
  autoriza y retransmite, cero puertos entrantes), visor **noVNC** embebido
  en el panel junto a xterm.js.
  - **API** (`screen:read/connect/terminate/audit`, aditiva): 
    `GET /api/v1/admin/agents/{id}/screen`,
    `POST /api/v1/admin/agents/{id}/screen/sessions`,
    `GET /api/v1/admin/screen/sessions[/{id}]`,
    `POST /api/v1/admin/screen/sessions/{id}/close`,
    `GET /api/v1/admin/screen/sessions/{id}/stream?ticket=…` (WebSocket RFB),
    `GET /api/v1/agent/screen/connect` (canal saliente del agente).
  - **Panel**: botón «Ver pantalla» en la vista de equipo, visor con escala
    automática, Ctrl+Alt+Supr y pantalla completa. La sesión se cierra al
    cerrar el visor (privacidad y ancho de banda).
  - **Agente**: atiende el escritorio local según plataforma:
    - **macOS**: «Compartir pantalla» nativo (VNC integrado del sistema).
    - **Linux**: lanza `x11vnc` bajo demanda (solo loopback, sin contraseña
      VNC — el canal agente-servidor ya autentica con mTLS + API key) o
      reutiliza un VNC existente en `127.0.0.1:5900`.
    - **Windows**: se conecta a un servidor VNC ya instalado y configurado
      para escuchar solo en localhost (TigerVNC/UltraVNC…). La integración
      de un helper propio (binario TNC embebido o servidor RFB en Go) queda
      en el backlog — ver docs/19-roadmap.md.
  - **Detalle de diseño**: el stream de pantalla transporta solo bytes RFB —
    noVNC interpreta cualquier frame de texto como datos corruptos, así que
    los estados de «sesión terminada» viajan en el frame de cierre de
    WebSocket (motivo legible para el operador), a diferencia de la terminal,
    que multiplexa mensajes de control JSON en el mismo canal.
  - Máximo de **2 sesiones de pantalla simultáneas por agente**; sesiones con
    TTL de 30 minutos y reaper propio; auditoría `screen.session.created/closed`.

## [0.14.3] — 2026-11-21

### Añadido

- **Panel: pestaña SQL Server (§23)** con la operativa completa del motor:
  - **Operaciones**: backup manual por agente/instancia/base (tipo
    FULL/DIFFERENTIAL/LOG/COPY_ONLY, destino de almacenamiento, retención
    Object Lock, verificación VERIFYONLY), inventario de bases y creación
    de planes programados.
  - **Planes**: tabla con próxima ejecución, pausar/activar y eliminar.
  - **Puntos de restauración**: fecha, base, tipo, tamaño, último LSN,
    estado de verificación y acción de verificación por punto (job
    SQL_VERIFY).
- La vista de puntos de restauración expone ahora los metadatos SQL
  (`sql`: instancia, base, tipo, LSNs como texto, verificación) — antes
  no llegaban al panel ni a la API de vistas.
- El restore destructivo sigue solo disponible por API (`confirm=true`);
  no se expone desde el panel por seguridad operativa.

## [0.14.2] — 2026-11-21

### Corregido

- **La imagen Docker llevaba agentes sin el motor SQL**: la etapa `agents`
  de `deploy/Dockerfile.server` copiaba rutas selectivas (`packages`,
  `apps/agent`) pero no el árbol `internal/`, donde viven los paquetes del
  motor que el runner SQL del agente importa (`internal/backup`,
  `internal/restore`, …). Por eso el push de la imagen fallaba en el
  release (0.14.0 y 0.14.1) y, de haberse publicado, sus agentes habrían
  respondido `E_JOB_TYPE` a los jobs SQL. Los assets de release **no**
  estaban afectados (la matriz del workflow compila desde el checkout
  completo); el problema era exclusivo de la imagen Docker.
- **CI**: nuevo job `docker-agents` que compila la etapa `agents` del
  Dockerfile en cada push — si el agente pasa a importar un árbol nuevo
  del módulo sin actualizar el COPY, ahora se detecta en CI y no en el
  release.

## [0.14.1] — 2026-11-21

### Añadido

- **Planes programados de backup SQL** (cierra la integración A-11): los
  backups SQL ya no son solo manuales.
  - `store.SQLPlan`: binding directo agente+instancia+base, cron con zona
    horaria, tipo (FULL/DIFFERENTIAL/LOG/COPY_ONLY), destino, retención y
    verificación.
  - API: `POST/GET /api/v1/admin/sql/plans` y `PUT/DELETE
    /api/v1/admin/sql/plans/{id}` con validación de agente, destino y
    expresión cron; el update es conservador (los campos ausentes heredan
    del plan existente).
  - Scheduler: cada tick lanza `SQL_BACKUP` de los planes vencidos con
    deduplicación (no solapa ejecuciones si el agente está ocupado o hay
    un job pendiente; reintenta sin avanzar la programación) y avanza
    `NextRunAt` tras cada lanzamiento.
  - Nota de distribución: esta release completa también la imagen Docker
    `ghcr.io/juansoler/bdr-control`, cuyo push falló de forma transitoria
    en la 0.14.0 (los binarios y el canal firmado de la 0.14.0 sí
    se publicaron correctamente).

## [0.14.0] — 2026-11-21

### Añadido

- **Motor SQL Server integrado en la plataforma (RF-41, A-11)**: los jobs
  del motor corren ahora dentro del agente instalado en el host SQL y el
  plano de control los orquesta y cataloga.
  - **Jobs del agente**: `SQL_BACKUP`, `SQL_RESTORE`, `SQL_VERIFY` y
    `SQL_INVENTORY` (tipos nuevos del contrato). El runner va embebido en
    el agente como los demás (imagen/VM/LXC); agentes sin soporte responden
    `E_JOB_TYPE`. El backup usa la identidad de la cuenta de servicio del
    host SQL (SSPI): nunca viajan contraseñas SQL en los payloads. El
    restore/verify descarga la cadena del destino al staging con streaming
    y la limpia al terminar. Staging configurable con `BDR_SQL_STAGING`.
  - **API del plano de control**: `POST /api/v1/admin/sql/{backup,restore,
    verify,inventory}` (patrón de los jobs ad-hoc de Proxmox; el restore
    es destructivo y exige `confirm=true`) y
    `GET /api/v1/admin/sql/restore-points`.
  - **Catálogo**: cada backup SQL exitoso se ingiere como punto de
    restauración `Kind "sql"` con metadatos propios (instancia, base,
    tipo, LSNs como texto, verificación) para reconstruir cadenas y PITR.
    Esquema PostgreSQL nuevo `sql_backups`/`sql_backup_chains` (migración
    `0002_sql_catalog.sql`; DDL idempotente también disponible para el lab
    con `metadata.PGCatalog.EnsureSchema`).
  - **Transferencia real al repositorio**: backend SMB nativo (`go-smb2`,
    NTLM, sin montaje; streaming y escritura atómica) y backend S3
    (`minio-go`, streaming, Object Lock GOVERNANCE por días) junto al
    local del lab. Los destinos usan el mismo contrato
    (`RepositoryCredentials`) que el resto de la plataforma. Nuevo `Fetch`
    (inverso de `Transfer`) para bajar ficheros del repo al staging.
  - **CLI de lab (`bdr-sql`)**: subcomando `chain` (lista y valida la
    cadena de msdb por LSN), flags `-target`
    (`s3://endpoint/bucket[/prefijo]`, `//host/recurso[/ruta]`, credenciales
    por entorno `BDR_S3_*`/`BDR_SMB_*`) y `-retain-days`.
  - Motor (ya publicado en 0.13.0) corregido: restauración real de cadenas
    (NORECOVERY/RECOVERY, `MOVE` con nombres lógicos de
    `RESTORE FILELISTONLY`, `STOPAT`, rechazo de `master`), contrato único
    de rutas staging/repositorio, captura de LSNs post-backup,
    `VerifyAfter` cableado y 27+ tests unitarios.

## [0.13.0] — 2026-11-21

### Añadido

- **Motor de backup para Microsoft SQL Server (RF-40, fase laboratorio)**:
  paquetes internos (`connector`, `backup`, `restore`, `metadata`,
  `orchestrator`, `storage`) y CLI `bdr-sql` con subcomandos `discover`,
  `inventory`, `backup`, `chain`, `restore` y `health`. La vía de producto
  (jobs del agente, catálogo PostgreSQL, transferencia SMB/S3, panel,
  scheduler) llegará en próximas versiones; esta fase habilita el lab
  (criterios P-24–P-29, requiere VM con SQL Server 2022).
  - Conector TDS (`go-mssqldb`): SQL Auth con DSN escapado (contraseñas
    con `@`/`:` no rompen la URL) y Windows Auth por SSPI; discovery de
    instancias por registro (solo Windows, build tags); inventario de
    bases que excluye `tempdb` (A-12) y cadenas desde `msdb.dbo.backupset`
    con LSNs reales (`numeric(25,0)` casteado a varchar y parseado en Go
    para no truncar).
  - Backups nativos FULL/DIFFERENTIAL/LOG/COPY_ONLY con `COMPRESSION`,
    `CHECKSUM` y `STATS`; verificación `RESTORE VERIFYONLY` tras cada
    backup (configurable con `-verify`, por defecto activada).
  - Restauración real de cadenas: `NORECOVERY` en todos los archivos
    salvo el último (que recupera), rechazo de `master` (exige single-user
    manual, ver RF-46), `WITH REPLACE`, `MOVE` con los nombres lógicos
    reales del backup (`RESTORE FILELISTONLY`, sin asumir el nombre de la
    base) y `STOPAT` para PITR solo en la restauración final; validación
    de continuidad de LSN (`ValidateChain`) y subcomando `chain` que
    lista y valida la cadena de msdb.
  - Captura de LSNs post-backup para el catálogo (antes quedaban a 0);
    contrato único de rutas staging/repositorio con nombres únicos.
  - `bdr-sql` se publica como asset por plataforma en la release, con
    attestations de procedencia y suma SHA-256 verificable.
  - 27 tests unitarios: builders T-SQL (backup/restore), ValidateChain,
    StagingManager, catálogo in-memory, parseo de LSNs y DSN.

## [0.12.10] — 2026-11-21

### Corregido

- **La CI de `main` fallaba siempre en `go test`**: el test del panel
  embebido exigía `out/agents.html`, que solo existe tras `make web-build`
  (en Git únicamente está el placeholder `index.html`). En un checkout
  limpio —como el runner de CI— el test moría con `export sin agents.html`.
  Ahora el test se salta honestamente (`t.Skip`) cuando el export no está
  compilado, y sigue verificando de verdad en los checkouts que sí lo
  tienen.
- **`govulncheck` reportaba 33 vulnerabilidades de stdlib**: la toolchain
  declarada en `go.mod` era `go 1.26.0`, cuya stdlib (`net/http`,
  `crypto/x509`, …) tiene vulnerabilidades conocidas parcheadas a partir
  de la 1.26.1. Bump a `go 1.26.11` (mínimo que las cubre todas). El
  workflow Release también usa `go-version-file: go.mod`, así que los
  binarios publicados a partir de esta versión se compilan con stdlib
  parcheada.
- **`go test` en CI usa `-count=1`**: evita que la caché de tests enmascare
  fallos de entorno.

## [0.12.9] — 2026-11-21

### Corregido

- **Los agentes Raspberry Pi (linux/arm) no se actualizaban**:
  `scripts/build-agents.sh` —el que alimenta el directorio de descargas del
  control— no compilaba `linux/arm`, así que `/opt/bdr/agents/
  bdr-agent-linux-arm` quedaba anclado a la última compilación manual y
  tanto reinstalaciones como ofertas de autoactualización entregaban esa
  versión vieja. Ahora el script compila arm con `GOARM=7` (igual que la
  matriz del release CI).

## [0.12.8] — 2026-11-21

### Corregido

- **Carrera al abrir la consola mientras el agente se reinicia**: si el
  operador creaba la sesión cuando el agente aún no tenía canal, el `open`
  nunca se enviaba y el navegador quedaba en «conectando» indefinidamente.
  Ahora, al conectar un canal de agente, el servidor reenvía la orden de
  apertura a sus sesiones pendientes (`resumePendingSessions`).
- **Las sesiones huérfanas no expiraban**: `ReapSessions` existía pero no
  estaba cableado a ningún bucle. Ahora el plano de control la ejecuta cada
  30 s: las pendientes sin respuesta fallan a los 60 s con error explícito
  y las expiradas se cierran, en vez de dejar el spinner eterno.

## [0.12.7] — 2026-11-21

### Corregido

- **La consola seguía en «Conectando…» con el canal del agente ya conectado**:
  el agente enviaba los mensajes de control con la clave `session`, pero el
  contrato canónico (`packages/contracts.TerminalMessage`) usa `session_id`,
  así que el servidor descartaba el `opened` del agente y el navegador nunca
  recibía la señal de sesión lista. Ahora el sobre del agente usa
  `session_id`, el `opened` incluye su payload, y el servidor acepta el ID
  desde el payload o el sobre.

## [0.12.6] — 2026-11-21

### Corregido

- **Todo handshake WebSocket respondía 501** («Unexpected response code: 501»):
  el middleware `logRequests` envuelve cada respuesta en `statusRecorder`,
  que no delegaba `http.Hijacker`, y `coder/websocket` rechaza el upgrade
  cuando el `ResponseWriter` no lo implementa. Ahora `statusRecorder` delega
  `Hijack()` y `Flush()`. Afectaba tanto al stream del navegador como —de
  forma crítica— al canal del agente (`/api/v1/agent/terminal/connect`),
  que nunca pudo establecerse por este motivo.
- Test de regresión del handshake (crear sesión → dial con ticket → 101;
  ticket inválido → 401).

## [0.12.5] — 2026-11-21

### Corregido

- **El WebSocket del stream fallaba con 401** («HTTP Authentication failed;
  no valid credentials available»): los WebSockets del navegador no pueden
  enviar la cabecera `Authorization`, y la sesión del panel va por Bearer.
  Ahora la creación de la sesión devuelve un **ticket de stream** impredecible
  (`stream_ticket`, 24 bytes aleatorios) y el endpoint `GET …/{id}/stream` lo
  acepta como credencial alternativa vía `?ticket=…` (comparación en tiempo
  constante, ligado a la sesión y destruido al cerrarla). La autenticación
  estándar (cookie/bearer) sigue válida para clientes con cabeceras.
- El panel adjunta el ticket a la URL del WebSocket.

## [0.12.4] — 2026-11-21

### Corregido

- **`POST …/terminal/sessions` con cuerpo vacío devolvía 400
  `E_VALIDATION`** («El cuerpo está vacío»): el handler exigía JSON válido,
  pero la petición tiene todos los campos opcionales. Ahora un cuerpo vacío
  equivale a los valores por defecto y el panel envía `{}` explícito.

## [0.12.3] — 2026-11-21

### Corregido

- **La consola remota se quedaba en «Conectando…»**:
  - Panel: el contenedor de xterm.js solo se montaba tras salir del estado
    «conectando», por lo que el efecto que abre la sesión nunca llegaba a
    ejecutarse (el `ref` era nulo en el primer render). Ahora el contenedor
    está siempre montado y los estados de espera/error son overlays.
  - Servidor: los handlers de terminal parseaban el ID con `pathID(prefijo)`,
    que devuelve el resto completo de la ruta (`{id}/terminal/sessions`),
    produciendo 404 en `POST …/agents/{id}/terminal/sessions`, en
    `GET …/agents/{id}/terminal` y en el WebSocket del stream
    (`{id}/stream`). Ahora leen el ID con `r.PathValue("id")` de las rutas
    con wildcard del mux.

## [0.12.2] — 2026-11-21

### Corregido

- **Compilación multiplataforma del agente** (fallaba el release para
  Windows): `terminal_unix.go` no tenía restricción de build y se compilaba
  también en Windows, chocando con el stub (`StartShell redeclared`), y
  `signalFromName` usaba señales inexistentes allí (`SIGUSR1`, `SIGUSR2`,
  `SIGKILL`, `SIGHUP`). Ahora la terminal Unix lleva `//go:build unix`, el
  stub de Windows declara sus propios imports y cada plataforma define su
  mapeo de señales (en Windows solo `INT` → `os.Interrupt`).
- `gofmt` en ficheros con formato desactualizado (Go 1.26).

## [0.12.1] — 2026-11-21

Correcciones del acceso remoto publicado en 0.12.0: el canal del agente no
llegaba a establecerse y el panel no incluía la consola.

### Corregido

- **Canal de terminal del agente**: el runtime de `remoteaccess` nunca se
  arrancaba desde el bucle del agente, por lo que el servidor nunca veía al
  agente conectado y toda sesión fallaba con `E_AGENT_OFFLINE`. Ahora el
  agente mantiene el canal WebSocket hacia `/api/v1/agent/terminal/connect`
  con reconexión automática (10 s entre intentos, 3 s tras pérdida).
- **Autenticación del dial WebSocket**: `ConnectTerminal` no enviaba el mTLS
  (CA del control + cert de cliente) ni la API key; ahora reutiliza el
  Transport del cliente HTTP del agente y envía `Authorization: Bearer`.
- **Bomba de salida PTY**: faltaba el bucle que lee el maestro de la
  pseudoterminal y lo envía al servidor (frames binarios multiplexados); la
  terminal se quedaba en blanco. Ahora también notifica `exit` con el código
  del shell y cierra las sesiones locales al perder el canal.
- **Panel embebido**: el binario 0.12.0 incluía el export del panel anterior
  al botón «Abrir consola» (el export nuevo no se había copiado a
  `apps/server/internal/webui/out` antes de compilar).

### Añadido

- **Consola web en la ficha del equipo**: botón «Abrir consola» que abre una
  terminal xterm.js conectada por WebSocket al stream de la sesión
  (`/api/v1/admin/terminal/sessions/{id}/stream`), con resize al cambiar de
  ventana y envío de teclas como frames binarios.

## [0.12.0] — 2026-11-21 — Acceso remoto

### Añadido

- **Acceso remoto a terminales (Remote Access, Phase 1)**: subsistema de
  administración remota vía agente con conexión saliente mTLS. El panel crea
  sesiones de terminal y el agente abre un PTY con shell (unix; ConPTY queda en
  fase posterior); el flujo de I/O multiplexa terminal con control vía WebSocket
  (control JSON en texto, datos binarios con prefijo de longitud).
- **RBAC extendido**: capacidades `terminal:read`, `terminal:connect`,
  `terminal:elevated`, `terminal:terminate`, `terminal:audit`; el rol admin
  admite elevación con TOTP como paso adicional de seguridad.
- **Documentación**: ADR `docs/adr/0012-remote-access.md` y spec técnica
  `docs/25-remote-access.md`.

## [0.11.4] — 2026-11-21

### Corregido

- Aprovisionamiento de repos: los errores de Kopia ya no se truncan a 3
  líneas antes de envolverse en el error, lo que ocultaba la causa real del
  fallo (credenciales, región SigV4, lock del proveedor, cuota, etc.).
  Ahora se propaga el detalle completo y el llamador aplica su límite (8).

### Añadido

- Detección automática de la región S3 del destino a partir del endpoint
  (Hetzner Object Storage, DigitalOcean Spaces, AWS S3, Wasabi, B2,
  Scaleway, Backblaze): se aplica a verify, sync-to, connect/create de
  repositorios S3 y a las credenciales entregadas al agente cuando el
  destino no tiene región registrada.

### Cambiado

- El plano de control ejecuta Kopia con `--no-use-keychain` /
  `--no-persist-credentials` (la contraseña del repo la gestiona el control
  vía env `KOPIA_PASSWORD`; keychain/persist eran no determinados en
  servicios con PATH mínimo).

## [0.11.10] — 2026-11-21

### Corregido

- **Auto-actualización del agente definitivamente arreglada**: la descarga
  del binario usaba el cliente HTTP por defecto, sin la CA del control ni el
  certificado de cliente; contra el listener mTLS de agentes fallaba con
  `tls: failed to verify certificate` y la oferta nunca se aplicaba (aunque
  llegara — así se veía en el log del agente). Ahora el agente descarga con
  su identidad mTLS (CA del control + cert de cliente), igual que en el
  heartbeat.
- La oferta apunta al listener público (`--public-url`) cuando existe: los
  agentes ya desplegados (con el cliente roto) pueden actualizarse solos
  esta última vez; la integridad queda garantizada por el SHA-256 que viaja
  en la oferta por el canal mTLS autenticado. Sin `--public-url`, la URL es
  relativa y la resuelve el agente contra su listener mTLS.

## [0.11.9] — 2026-11-21

### Añadido

- **Adoptar repositorio existente**: al crear/editar un destino se acepta la
  contraseña del repo Kopia (`repo_password`). Con ella, el control CONECTA
  al repositorio ya existente (creado por otra instancia) y nunca formatea:
  si la contraseña no corresponde, el error lo dice claro. Nuevo endpoint
  break-glass `GET /admin/storage/targets/{id}/repo-password` (admin,
  auditado) para custodiar la contraseña offline o adoptarla en otra
  instancia. Con esto, un control X perdido puede ser sucedido por uno Y
  sobre los mismos datos (bucket+prefijo+contraseña).
- **Forzar actualización de agente**: nuevo endpoint
  `POST /admin/agents/{id}/upgrade` y botón «Forzar actualización» en la
  ficha del equipo. El próximo heartbeat entrega la oferta marcada como
  forzada; el agente la aplica al quedar libre (no interrumpe un job) y el
  flag se consume al entregarla. La ficha muestra «solicitada hace…».
- Instaladores (macOS/Linux/Windows) copian `agents.json` junto al binario
  del control: sin él no había ofertas de autoactualización (causa raíz de
  «los agentes no se actualizan solos»).

### Corregido

- Ofertas de autoactualización sin `agents.json`: si el manifiesto local no
  existe, la oferta se construye desde el canal firmado (último
  `latest.json` verificado) comprobando el SHA-256 del binario servido —
  sin riesgo de bucles ni dependencia de `--public-url`.

## [0.11.8] — 2026-11-21

### Corregido

- Detección de actualizaciones del plano de control: la cadencia del chequeo
  del canal pasa de 6 h a 1 h — una release publicada minutos después de un
  chequeo tardaba hasta ~7 h en aparecer en el panel, lo que obligaba a
  reiniciar el servidor para forzarla.

### Añadido

- Chequeo de actualizaciones bajo demanda: nuevo endpoint
  `POST /api/v1/admin/system/update/check` (admin) que consulta el canal al
  instante y devuelve el estado fresco. El panel ahora fuerza un chequeo al
  abrirse y añade el botón «Comprobar» en el pie del menú (muestra "al día"
  con la hora o el error del canal).

## [0.11.7] — 2026-11-21

### Corregido

- Endpoints S3 con esquema y puerto (p. ej. `http://10.10.9.58:9000`): el
  puerto indicado se respeta en verificación, réplica (`sync-to`),
  aprovisionamiento y credenciales entregadas al agente. El esquema ya no
  llega a kopia (minio-go interno lo rechaza con "Endpoint url cannot have
  fully qualified paths"): se normaliza a host:puerto y el TLS lo decide
  `no_tls`/el esquema registrado.

## [0.11.6] — 2026-11-21

### Corregido

- Aprovisionamiento de repos S3: el plano de control (launchd/systemd) se
  ejecuta sin la variable HOME, lo que rompía la inicialización de
  repositorios Kopia (`unable to set up caching: unable to determine cache
  directory: $HOME is not defined`). Se fija HOME en el entorno del proceso
  de kopia; connect/create de repositorios S3 ahora pueden completar la
  inicialización.

## [0.11.5] — 2026-11-21

### Corregido

- Aprovisionamiento de repos: el error de Kopia ya no se trunca a 300
  caracteres (`firstLines`), de modo que el motivo real del fallo (conexión
  storage/SigV4, credenciales, lock del proveedor, cuota…) llega completo al
  error del job y a los logs.

### Añadido

- El heartbeat del agente adopta la `AgentURL` vigente del plano de control
  (campo `agent_url` en `HeartbeatResponse`): si el operador cambió el
  `--agent-url` (p. ej. de LAN a NetBird) tras un enrolamiento, el agente
  reconfigura su endpoint y persiste el cambio sin re-enrolarse.

## [0.9.5] — 2026-11-20

### Añadido

- Auto-actualización de agentes coherente de una vez: la oferta lleva URL
  RELATIVA (el agente la resuelve contra el servidor con el que ya hace
  heartbeat — NetBird, LAN — sin depender de --public-url) y el SHA-256 se
  toma de agents.json: el manifiesto de SHAs de los binarios de agente de
  ESTA versión del control, generado en el release, en el build de Docker y
  escrito por el propio self-update junto al binario. La oferta solo se
  emite si el fichero servido coincide con ese SHA — fin del bucle de
  binarios desincronizados.

## [0.10.8] — 2026-11-20

### Corregido

- Instalador de macOS: la plist de launchd se genera con plistlib (XML
  válido y valores de entorno escapados) en vez de heredoc+sed, y el
  arranque se verifica con healthz antes de dar el ok.

## [0.10.7] — 2026-11-20

### Corregido

- La conexión Kopia del control registra el error real
  (kopia repository status) en el aviso "sin conexión directa" — antes se
  tragaba y la depuración era a ciegas.

## [0.11.2] — 2026-11-21

### Corregido

- Aprovisionamiento de repos en S3: pasa --region=<región> del destino
  (la guía oficial de Hetzner la exige) — el verify y el sync-to ya la
  llevaban, el create/connect del aprovisionamiento no.

## [0.11.1] — 2026-11-21

### Corregido

- Aprovisionamiento de repos: el error del create muestra el detalle
  completo de kopia (8 líneas) — antes se truncaba a 2 y la causa real
  (quotas, lock del proveedor, región…) quedaba invisible.

## [0.11.0] — 2026-11-21

### Añadido

- **Autodetección de kopia junto al binario del control**: si `kopia` vive en
  el directorio del propio binario (layout /opt/bdr, Docker) se usa aunque
  launchd/systemd no lo vean en el PATH — el flag `--kopia-binary` queda
  como override explícito. Elimina la clase de fallos "sin conexión directa"
  por PATH mínimo de servicios.

## [0.10.6] — 2026-11-20

### Corregido

- Imagen Docker: layout unificado de verdad (control y kopia en
  /opt/bdr/bin con --kopia-binary en el ENTRYPOINT) — el paso agents.json
  fallaba escribiendo en un directorio inexistente y la imagen no llevaba
  el kopia-binary que las ofertas de auto-actualización necesitan.
- Instalador Linux: /opt/bdr/agents propiedad del usuario del servicio
  para que el self-update pueda refrescar los agentes.

## [0.10.5] — 2026-11-20

### Añadido

- Destinos S3: campo Región (opcional) — el verify la pasa al cliente
  MinIO y la réplica sync-to ya la incluía. Útil en proveedores que exigen
  la región en la firma (hel1 en Hetzner).
- Mensaje de fallo de escritura con pista accionable cuando el Object Lock
  es la causa (bucket creado sin lock — InvalidRequest en Hetzner).

## [0.10.4] — 2026-11-20

### Corregido

- Destinos S3: validación del nombre de bucket — un "/" o espacios son
  inválidos en S3 y la escritura de prueba falla con InvalidRequest sin
  pista (en S3 no hay carpetas: usa buckets distintos o el campo prefix).

## [0.10.3] — 2026-11-20

### Añadido

- Soporte de agentes en Raspberry Pi de 32 bits: plataforma linux/arm
  (GOARM 7) en la matriz de release, en el manifiesto de agentes y en el
  selector del panel.

## [0.10.2] — 2026-11-20

### Corregido

- Instalador de macOS: verifica que el servicio responde tras el arranque
  (bootstrap + load heredado) y FALLA con el log del daemon si no — antes
  imprimía éxito aunque el control viejo siguiera corriendo.

## [0.10.1] — 2026-11-20

> Publicada sobre la v0.10.0 y sustituye también a la v0.9.5 (misma fecha,
> numeración incorrecta — este es el contenido real del fix de
> auto-actualización de agentes).

### Añadido

- Auto-actualización de agentes coherente de una vez: la oferta lleva URL
  RELATIVA (el agente la resuelve contra el servidor con el que ya hace
  heartbeat — NetBird, LAN — sin depender de --public-url) y el SHA-256 se
  toma de agents.json: el manifiesto de SHAs de los binarios de agente de
  ESTA versión del control, generado en el release, en el build de Docker y
  escrito por el propio self-update junto al binario. La oferta solo se
  emite si el fichero servido coincide con ese SHA — fin del bucle de
  binarios desincronizados.

## [0.10.0] — 2026-11-20

### Añadido

- Instalador de servidor interactivo: pregunta en qué interfaz publicar el
  servicio (LAN, NetBird… detectadas automáticamente) y si usar IP, hostname
  o un nombre DNS propio. Prioridad: --public-host > BDR_PUBLIC_HOST >
  pregunta (solo con terminal; sin terminal publica el hostname con aviso).
- Instalador de Windows: parámetro -PublicHost equivalente, y ahora fija
  --public-url y --agent-tls-names coherentes.

## [0.9.4] — 2026-11-20

### Corregido

- Instaladores de agente: detienen el `bdr-agent` en marcha ANTES de
  descargar el binario — Linux prohíbe reescribir el binario de un proceso
  en ejecución (`ETXTBSY`) y el curl fallaba con (23) escribiendo sobre él.
- Mensaje del fallo de descarga de binario: menciona también las causas
  locales (disco lleno, permisos del destino), no solo el servidor.

## [0.9.3] — 2026-11-20

### Corregido

- One-liner del panel en dos pasos (`curl … -o /tmp/bdr-install.sh && sudo
  bash /tmp/bdr-install.sh`): la sustitución de proceso con sudo daba
  "Bad file descriptor" en macOS (sudo cierra los fds extra).

## [0.9.2] — 2026-11-20

### Corregido

- La descarga del binario de agente ya no depende del estado del
  directorio de descargas del control: si el binario local no está, el
  endpoint REDIRIGE a la release pública de la misma versión, y el
  instalador generado tiene fallback explícito a GitHub. Fin de los
  E_NO_BINARY en los enrolamientos.

## [0.9.1] — 2026-11-20

### Corregido

- Instalador de agente Linux: al re-instalar sobre un agente ya activo,
  reinicia el servicio — sin esto el proceso seguía con la config vieja
  (heartbeats al control anterior) tras re-enrolar.

## [0.9.0] — 2026-11-20

### Añadido

- La actualización del servidor refresca también los binarios de agente del
  directorio de descargas: se descargan de la release firmada (verificación
  SHA-256) en staging ANTES de tocar el binario en marcha — los agentes que
  se enrolen después reciben la versión nueva sin pasos manuales y la oferta
  de actualización no entra en bucle.

### Corregido

- Panel embebido: `/agents` servía la portada del panel (fallback SPA) hasta
  que el router de cliente recuperaba la página — el handler resuelve ahora
  `<ruta>.html` (export plano de Next), reescribe la URL para
  `http.FileServer` y añade tests de regresión.
- Instaladores: mensajes accionables cuando falta el binario del agente en
  el servidor o falla el enrolamiento (antes se enmascaraban con `curl: (23)`).

### Cambios de CI

- `govulncheck` fijado a v1.10.0 (no reproducible con `@latest`).

### Versiones intermedias no publicadas con entrada propia

- 0.8.7: `--kopia-binary` en el launchd de macOS.
- 0.8.8: one-liner `bash <(curl …)` y mensajes accionables del instalador.

## [0.8.6] — 2026-11-19

### Corregido

- Instaladores nativos: inicializan el repositorio Kopia (kopia-init nativo,
  idempotente) y exportan BDR_KOPIA_KIND y BDR_KOPIA_REPO_PATH — sin esto
  los jobs fallaban con 502 E_REPO_PROVISION.
- Unidades: --kopia-binary /opt/bdr/bin/kopia (systemd no ve /opt/bdr/bin
  en el PATH).

## [0.8.5] — 2026-11-19

### Cambiado

- Layout nativo unificado con Docker: binarios en /opt/bdr/bin y agentes en
  /opt/bdr/agents, propiedad del usuario del servicio — la auto-actualización
  del servidor funciona sin ajustes manuales de permisos.

### Corregido

- selfupdate: error accionable cuando el directorio del binario no es
  escribible por el usuario del servicio.

## [0.8.4] — 2026-11-19

### Corregido

- Instaladores: la unidad systemd incluye --downloads-dir — los agentes
  para los one-liners del panel se sirven desde /usr/local/lib/bdr/agents
  sin pasos manuales.
- Bundle de release: incluye bdr-control.service (unidad completa) en lugar
  de la mínima de reserva.

## [0.8.3] — 2026-11-19

### Corregido

- Instaladores: patrón $( [[ ] && echo ) en el bucle de agentes —
  mataba el script en silencio con set -e en plataformas no-Windows.

## [0.8.2] — 2026-11-19

### Corregido

- CI de release: fijar GOOS y GOARCH en la compilación multi-plataforma — todos
  los binarios salían para linux/amd64 aunque el nombre dijera darwin/arm64/windows.

## [0.8.1] — 2026-11-19

### Corregido

- Instaladores: formato del URL de descarga de la release (`/releases/download/<tag>/`).
- Instaladores: los binarios de agente se descargan y verifican con SHA256SUMS.
- Instalador: extracción de la versión del canal con latest.json indentado.
- Build Docker: el panel se cruza entre fases con COPY --from; fuentes autoalojadas (builds herméticos).
- CI: permiso attestations: write.
- Dependencias: klauspost/compress v1.20.2 (GO-2026-6865).

## [0.8.0] — 2026-11-19 — primera versión pública

Almacenamiento flexible (S3 o ruta física) y eliminación de backups.

### Añadido

- **Selección de discos en planes de imagen**: los planes `kind: image`
  aceptan `disks` (índices de disco separados por comas en el panel, array
  en la API) para limitar la captura a discos concretos — p. ej. excluir un
  disco de datos y capturar solo el del sistema. Vacío = todos los discos
  fijos (comportamiento anterior). El filtro viaja en el payload del job
  (`BACKUP_IMAGE.disks`) y lo aplica el agente al enumerar discos; índices
  que no coinciden con ningún disco abortan el job con `E_VALIDATION`.
  PATCH con `disks: []` limpia la selección. La validación de planes
  (`/validate`) es ahora consciente del tipo: no exige rutas en imagen y
  avisa de qué discos quedan fuera.
- **Destinos SMB con autenticación AD**: las rutas físicas aceptan
  compartidas SMB (`//servidor/recurso[/subdir]` o `smb://…`) con cliente
  SMB nativo (go-smb2, sin montar ni root) y credenciales NTLM cifradas en
  el store (usuario, contraseña y dominio AD/workgroup). Válidas para
  backups de imagen, VM y LXC (subida directa por segmentos), verificación,
  borrado de backups y lectura de manifiestos desde el panel. La réplica
  del repositorio a SMB usa `kopia sync-to rclone` (requiere rclone
  instalado). Los planes de archivo no admiten destinos SMB (kopia no
  escribe en compartidas sin montar); S3 o ruta local sí.
- **Backup y restauración de contenedores LXC de Proxmox**: job
  `BACKUP_LXC` — `pct config` → `vzdump --stdout` (snapshot, con fallback a
  stop si el storage no soporta snapshots) → compresión zstd en el agente →
  subida por segmentos al destino → manifiesto con la config cruda del CT.
  Job `RESTORE_LXC`: descarga verificando SHA-256 por segmento y `pct
  restore` — en sitio (stop → destroy → restore → start, mismo VMID) o CT
  nuevo (VMID libre, hostname opcional, storage del manifiesto o elegido).
  Puntos de restauración `Kind: lxc`; panel Proxmox con botón Backup y
  restauración para LXC. Requiere agente actualizado en el nodo PVE.
- **Destinos de almacenamiento con ruta física**: además de buckets
  S3-compatible, un destino puede ser una ruta absoluta local o NAS montado
  (`Kind: filesystem`). Verificación (crea y borra un archivo de prueba),
  réplica del plano de control (`kopia repository sync-to filesystem`) y
  aprovisionamiento del repo Kopia del destino (`repository connect/create
  filesystem`, contraseña cifrada en el store). El prefijo actúa como
  subdirectorio de la ruta. Los planes de imagen aceptan ambos tipos.
- **Backups de imagen/VM sobre ruta física**: el destino de subida del agente
  (`newUploadDest`) acepta repositorios `filesystem`; los segmentos y
  manifiestos se escriben como ficheros (escritura atómica temporal+rename,
  reanudación incremental por listing de claves). Cada repo destino del
  agente usa su propia config de Kopia (`kopia-<id>.config`).
- **Eliminación de backups**: `DELETE /api/v1/admin/restore-points/{id}`
  (rol admin, auditado). Puntos de archivo (`file`): `kopia snapshot delete
  --delete` en el repo central o en el repo del destino. Puntos de
  imagen/VM: borra el manifiesto y sus segmentos del destino (S3 con bypass
  de Object Lock GOVERNANCE, ficheros en la ruta física). El registro sale
  del catálogo; los restore points de archivo registran ahora su destino
  (`TargetID`) para borrar en el repositorio correcto.
- Panel: página de Almacenamiento con selector de tipo (S3 / ruta física) y
  campos condicionales; botón **Eliminar** con confirmación en Puntos de
  recuperación; textos de planes y Proxmox actualizados a "S3 o ruta física".

---

## [0.7.0-dev] — 2026-11-19

Proxmox: backup y restauración de VMs desde el panel (Fase 2 — PVE).

### Añadido

- **Backup de VMs de Proxmox**: job `BACKUP_VM` ejecutado por el agente
  instalado en el nodo PVE. `qm config` → discos vía `pvesm path` →
  `qemu-nbd` read-only → subida en streaming por segmentos al bucket del
  destino (misma tubería que imagen: SHA-256, incremental, salto de ceros,
  Object Lock opcional). El manifiesto v1 lleva la configuración cruda de
  la VM (`Kind: vm`).
- **Restauración de VMs** (`RESTORE_VM`): en sitio (detiene la VM, reescribe
  los volúmenes vía NBD verificando SHA-256, arranca) o **instancia nueva**
  (`qm create` con la configuración del manifiesto —cores, RAM, BIOS,
  machine, red, discos con sus tamaños, efidisk y TPM— y escritura de los
  datos). VMID nuevo automático o elegido.
- Instancias Proxmox: **vinculación de agente** por instancia (PUT), que
  es quién ejecuta los jobs de esa instancia; endpoints
  `POST /instances/{id}/vms/{vmid}/backup`,
  `GET /instances/{id}/vms/{vmid}/restore-points` y
  `POST /admin/proxmox/restore`. Los backups de VM crean puntos de
  restauración (`Kind: vm`) con la clave del manifiesto y el destino.
- Panel Proxmox: selector de destino por instancia, **Backup** por VM,
  listado de puntos de restauración por VM y diálogo de restauración
  (en sitio / nueva VM con nombre). Edición de instancias con binding de
  agente. Guía en `docs/proxmox.md`.

---

## [0.6.0-dev] — 2026-11-18

Agente de Windows como servicio real, autoactualización de agentes y **planes de imagen completa (bare-metal)**.

### Añadido

- **Elección de almacenamiento por plan (repositorio Kopia S3 por destino)**:
  - Cada destino de la sección Almacenamiento puede albergar su **propio
    repositorio Kopia** (contraseña generada y cifrada; el repo se crea
    automáticamente en el bucket al primer uso, `repository connect/create
    s3` con config aislada por destino).
  - El plan elige su destino (`storage_target_id`, selector en el panel);
    por defecto sigue el repositorio central con sus réplicas.
  - El agente pide las credenciales del repo del destino
    (`/agent/repository-credentials?target=`) **solo si tiene un plan
    asignado que use ese destino**; su configuración Kopia por repo vive en
    `<data-dir>/kopia/kopia-<target>.config` sin pisar la primaria.
  - Imprescindible para equipos remotos: un agente Windows ya puede escribir
    imagen/archivos directamente en el bucket S3 del destino.
- **Planes de imagen completa del equipo (Fase 2)**: kind=image — captura
  íntegra de todos los discos fijos (tabla de particiones, ESP, sistema y
  datos) para desplegar el equipo en otro hardware que arranque igual:
  - El job `BACKUP_IMAGE` usa el motor de segmentos con journal y
    reanudación (G0.2): staging local + snapshot Kopia con manifiesto v1
    (particiones, roles, firmware, SHA-256 por segmento).
  - Enumeración de discos por plataforma: `lsblk` (Linux) y
    `Get-Disk/Get-Partition` (Windows). Coherencia crash-consistent.
  - **Despliegue**: `bdr-agent image-write --segments-dir DIR --target
    /dev/sdX --yes` reconstruye el disco byte a byte verificando el SHA-256
    de cada segmento contra el manifiesto. Runbook completo en
    `docs/recuperacion-bare-metal.md`.
  - Panel: selector de tipo de plan (Archivos / Imagen completa) con campos
    condicionales; los planes de imagen se listan sin rutas («equipo
    completo»).
  - El programador y el disparo manual generan `BACKUP_IMAGE` según el kind
    del plan; agentes sin soporte (≤ 0.5) reciben un error explícito de
    tipo de job, no un fallo genérico.
- **Autoactualización de agentes desde el servidor**:
  - El heartbeat del agente reporta su versión; si difiere de la del plano de
    control y hay binario publicado en el directorio de descargas, la
    respuesta incluye `upgrade` con URL y **SHA-256** del artefacto.
  - El agente solo se actualiza **sin un job en curso**: descarga, verifica
    el SHA-256 en streaming y reemplaza su ejecutable por renombrado atómico
    (el anterior queda como `<exe>.old` para rollback manual). Un fallo deja
    el binario intacto y se reintenta en el siguiente heartbeat.
  - Reinicio: en Unix re-ejecuta el binario nuevo in-place (`syscall.Exec`,
    mismo PID, systemd ni se entera); en Windows sale sin reportar `Stopped`
    y la recuperación del SCM lo levanta con el binario nuevo.
  - Agentes antiguos que no conocen el campo `upgrade` lo ignoran (JSON
    tolerante): la oferta no rompe nada.

### Corregido

- **Crear un plan inválido desde el panel devolvía 200 con cuerpo vacío**
  (el panel mostraba «Cannot read properties of undefined (reading 'name')»).
  `withIdempotency` no propagaba los errores de validación (`errProblem`):
  ahora responde 400 con problema RFC 7807 y no cachea el fallo.
- **El agente de Windows ya funciona como servicio**: el binario no hablaba
  el protocolo del Service Control Manager, así que Windows lo mataba al
  ~30 s (error 1053) — síntoma: «conectado» al instalar y `Stopped` minutos
  después. Ahora `bdr-agent run` detecta si lo arrancó el SCM (`svc.Run` con
  handler StartPending/Running/StopPending) y en consola sigue igual.
  En modo servicio los logs van a `<data-dir>\agent.log`.
- Instalador Windows: ruta del binario entre comillas en `BinaryPathName`
  (Program Files tiene espacios) y **acciones de recuperación** del servicio
  (`sc failure`, reinicio 5 s/10 s/5 min) para que un crash se recupere solo.
- `verify` de destinos de almacenamiento: la clave de prueba empezaba por
  `/` sin prefix (URL con doble barra → 307) y minio-go usaba addressing
  virtual-host; ahora path-style y clave limpia.

---

## [0.5.0-dev] — 2026-11-17

Estado del plano de control en PostgreSQL.

### Añadido

- **`store.Postgres`: estado duradero en PostgreSQL** (`--store postgres` con `--db-url` o `BDR_DB_URL`):
  - El documento `State` completo se persiste como JSONB en `control_state` (fila única transaccional); la auditoría encadenada, en la tabla append-only `audit_events` (docs/adr/0007).
  - Migraciones versionadas embebidas (`store/migrations/`) aplicadas al arrancar, con registro en `schema_migrations`.
  - `Update` persiste en la misma llamada; `UpdateLazy` difiere al flusher/`Close` (misma semántica que el fichero); `Flush` y `Close` vuelven lo pendiente.
  - `--import-state <path>` importa un `state.json` (formato 0.2 en adelante) sobre una base vacía; se niega si ya hay estado.
  - Copia de seguridad y restauración de todo el estado con `pg_dump`/`pg_restore`.
- **Batería de contrato del store** (`contract_test.go`): los comportamientos exigibles a todo `Store` (persistencia, error sin persistir, lazy/flush, auditoría que sobrevive al reinicio, continuidad de secuencias) se ejecutan contra `memory`, `file` y `postgres` sin cambios. Los de PostgreSQL se activan con `BDR_TEST_POSTGRES`.
- **Smoke E2E con PostgreSQL**: `make smoke-postgres` (o `BDR_SMOKE_STORE=postgres`) ejecuta el mismo E2E completo con el estado en una base efímera de Docker, incluidos reinicio con persistencia y verificación de la cadena de auditoría.
- **Compose**: servicio `db` (PostgreSQL 16 con healthcheck) bajo el perfil `postgres` y ejemplo de `command` para `control`; guía de migración y copia de seguridad en `deploy/README.md`.

- **Kopia Repository Server: aislamiento por agente** (`BDR_KOPIA_KIND=server` con `BDR_KOPIA_SERVER_URL`/`BDR_KOPIA_SERVER_FP`, docs/adr/0002):
  - Al entregar credenciales (`GET /agent/repository-credentials`) el plano de control **crea o actualiza el usuario del agente en el repositorio** (`kopia server users add/set`); la entrega es idempotente y converge si hubo deriva (`E_REPO_PROVISION` si el repositorio no acepta el usuario).
  - **Rotación sin re-enrolar**: `POST /api/v1/admin/agents/{id}/repo-credentials/rotate` genera contraseña nueva, incrementa la versión y la aplica en el repositorio; `GET .../repo-credentials` expone el estado sin contraseña (`PendingApply` si quedó pendiente de aplicar).
  - **Revocación**: al revocar un agente se borra su usuario del repositorio (best-effort).
  - Normalización a minúsculas del identificador `user@hostname` (exigida por el CLI de Kopia) con auto-curación de credenciales 0.4.
  - **Smoke `make smoke-krs`**: E2E completo contra un Kopia Repository Server real con TLS y pin por huella, más verificación de aislamiento (usuario↔usuario, credenciales robadas limitadas al propio agente) y rotación (la antigua deja de aceptarse, la nueva funciona).
  - Compose: servicio `kopia-server` (perfil `server`) y guía de certificado/huella en `deploy/README.md`.
- **Smoke más robusto**: el agente 2 del flujo de alertas se identifica por su ID de enrolamiento (antes se elegía por orden de lista, no estable); los asertos de conteo de agentes admiten el tercer agente del aislamiento.
- **«Añadir equipo»: instaladores preconfigurados** (POST /admin/installers):
  - El panel genera un instalador (bash para Linux, PowerShell para Windows) con
    la URL del servidor y un token de enrolamiento de un solo uso **embebidos**:
    al ejecutarlo en el equipo destino, el binario se descarga del servidor, el
    agente se auto-enrola y queda conectado como servicio (systemd/Windows) sin
    intervención. One-liner copiable y descarga directa desde el panel.
  - `GET /api/v1/download/agent/{osarch}` sirve los binarios (linux/windows,
    amd64/arm64) desde el directorio de descargas del servidor
    (`--downloads-dir`, por defecto `<data>/downloads`); colócalos con
    `scripts/build-agents.sh`.
  - Panel: modal «Añadir equipo» rediseñado con modo instalador (por defecto)
    y modo token manual.
- **Sección Proxmox en el panel** (nueva página): registro de instancias con
  token de API (secreto cifrado AES-256-GCM), verificación de conexión e
  inventario de VMs/LXC en vivo vía la API de PVE (`cluster/resources`),
  con estado, RAM, disco y cores por máquina. Endpoint
  `GET /api/v1/admin/proxmox/instances/{id}/vms`. La ejecución de
  backup/restore de VMs requiere el agente en el nodo PVE (siguiente slice).
- **Destinos de almacenamiento S3 desde el panel** (página «Almacenamiento»):
  alta de targets S3-compatible con credenciales cifradas (AES-256-GCM),
  Object Lock GOVERNANCE con retención en días, intervalo de réplica
  programada y verificación manual. El plano de control replica su repositorio
  Kopia con `kopia repository sync-to s3` (sin `--delete`: inmutabilidad) y
  verifica cada destino con minio-go (bucket, credenciales y escritura de
  prueba con lock). Endpoints CRUD + `verify` + `sync`; loop de réplica cada
  minuto para los destinos con intervalo > 0. El listado nunca expone el
  secreto; el PUT sin secret conserva el cifrado existente.
- **Explorador: búsqueda y descarga de directorios**:
  - `GET /admin/restore-points/{id}/files/search?q=&path=&limit=`: búsqueda recursiva por nombre (subcadena, sin mayúsculas/minúsculas) con límites de profundidad, directorios visitados y resultados (`Truncated` si se corta). Auditada.
  - `GET .../files/download?path=`: descarga del directorio (o raíz) como **ZIP en streaming**, con límites de ficheros y bytes. Auditada.
  - `FileEntry.path` se rellena ahora en el listado: la navegación de subdirectorios del panel funcionaba solo en la raíz.
  - Panel: caja de búsqueda en el explorador (con «volver al directorio»), botón **ZIP** para el directorio actual y descarga directa desde los resultados.
- **Notificaciones con reintentos**: webhook y email reintentan hasta 3 veces con backoff exponencial (2 s, 8 s; configurable para tests). Un fallo puntual de red ya no pierde la alerta.
- **Puerta «backup de la BD probado»**: en modo postgres, el smoke E2E ahora hace `pg_dump` → `pg_restore` a una base nueva y **reinicia el plano de control contra la base restaurada**, validando persistencia y cadena de auditoría sobre la copia.
- **Panel con TLS en Compose**: servicio `caddy` (perfil `tls`) con certificado interno y HSTS para el despliegue de referencia.
- **mTLS obligatorio y revocación inmediata de agentes** (puerta del roadmap: revocación efectiva < 5 min):
  - El listener de agentes (`--agent-addr`) pasa a **exigir certificado de cliente válido y vigente** en cada handshake: `RequireAndVerifyClientCert` + verificación de política (agente existe, no revocado y certificado el actual) sin reutilización de sesión TLS, de modo que revocar o renovar surte efecto en la conexión siguiente, sin reiniciar.
  - **Ligadura identidad ↔ API key** (docs/06 §2.2): el SAN `urn:bdr:agent:<id>` del certificado presentado debe coincidir con el agente de la API key; en caso contrario `401 E_AUTH_CERT`.
  - Transición: `--insecure-agents` acepta agentes sin certificado (con aviso); `--agent-mtls=false` está deprecado.
  - **`bdr-agent renew-cert`**: renovación bajo demanda de la identidad mTLS (la automática por heartbeat ya existía); útil para operación y para verificar el ciclo.
  - **Smoke E2E sobre el listener TLS**: el flujo completo (heartbeat, jobs, restore) transcurre por mTLS estricto; comprueba que el enrolamiento entrega certificado y `agent_url`, la renovación E2E y la revocación inmediata (el agente revocado pierde el acceso en la conexión siguiente).
  - Tests unitarios de la política end-to-end: listener TLS de pruebas con certificados de cliente (handshake válido, sin cert, ligadura, renovación que invalida el certificado antiguo, revocación instantánea).

### Cambiado

- El instalador Windows arranca el servicio con error visible: antes
  `Start-Service -ErrorAction SilentlyContinue` tragaba el fallo y el agente
  quedaba enrolado pero parado (síntoma: «conectado» al instalar y
  «desconectado» minutos después).
- `pgx/v5` como única dependencia externa nueva (Go ≥ 1.25; `Dockerfile.server` actualizado a `golang:1.25-alpine`).
- `AuditLog` generaliza su persistencia detrás de un sink (archivo, tabla PostgreSQL o memoria); si el sink falla, el evento no se registra ni en memoria, de modo que nunca divergen.
- El smoke sondea la alerta `job_failed` unos segundos en lugar de un `sleep` fijo (elimina un flake de timing).

### Limitaciones

- Un solo escritor por proceso: el documento JSONB da durabilidad y atomicidad, no HA multi-nodo (evolución en docs/adr/0007, cola River en docs/adr/0006).
- El esquema relacional de `docs/05-modelo-datos.md` sigue siendo el objetivo cuando haya consultas SQL reales.

---

## [0.4.0-dev] — 2026-11-17

Fase 1 del MVP: identidad, alertas, programación, restore points y restauración de archivos con Kopia real.

### Añadido

- **Identidad y seguridad del panel:**
  - Bootstrap del primer usuario administrador (`/auth/bootstrap`, o `BDR_ADMIN_EMAIL`/`BDR_ADMIN_PASSWORD`).
  - Sesiones con cookie `HttpOnly` + CSRF (`X-CSRF-Token`), caducidad configurable y revocación al cambiar contraseña o logout.
  - TOTP RFC 6238: alta con QR (`otpauth://`), verificación con tolerancia ±30 s, anti-replay, códigos de recuperación de un solo uso, step-up para acciones sensibles.
  - Contraseñas PBKDF2-SHA256 (600 000 iteraciones), política mínima de 12 caracteres.
  - Tokens de integración `bdt_*` con rol y caducidad; revocación inmediata.
  - RBAC con tres roles: `admin`, `operator`, `viewer`; capacidades verificadas en cada endpoint.
  - Secretos en reposo con AES-256-GCM (`BDR_SECRET_KEY` o `secret.key` 0600 en el directorio de datos).
- **Auditoría encadenada:** registro append-only (`audit.jsonl`) donde cada evento lleva el hash del anterior; `GET /admin/audit`, `/verify`, `/export` (NDJSON). Un hueco o una alteración rompe la cadena y se detecta.
- **Planes completos:** cron de 5 campos (parser propio con alias y tests), zona horaria, ventanas `HH:MM–HH:MM` con cruce de medianoche, retención GFS aplicada como política de Kopia, `rpo_hours`, validación, PATCH y DELETE.
- **Grupos con jerarquía:** miembros, grupos anidados con detección de ciclos (`E_GROUP_CYCLE`); la asignación a un grupo padre cubre a los miembros de los subgrupos.
- **Asignaciones a agente o grupo** (`target_type`/`target_id`, compatible con el `{agent_id}` antiguo); los planes efectivos muestran la vía (agent/group) y qué asignación de grupo queda sombreada por una directa.
- **Programador:** crea jobs vencidos respetando ventanas y ocupación del agente, recalcula `next_run_at`, auto-reintenta jobs con lease perdido mientras queden intentos y alerta cuando un equipo deja de reportar contacto.
- **Jobs ampliados:** idempotencia por `Idempotency-Key` (24 h, 409 si cambia el cuerpo), cancelación cooperativa visible en heartbeat/progreso/`GET cancel`, reintentos, eventos por job con SSE (`text/event-stream`) y JSON paginado, progreso con bytes y mensajes.
- **Puntos de recuperación:** registrados automáticamente al completar un backup (uno por snapshot de Kopia), con tamaño, ficheros, errores y estado de verificación; listado con filtros y cursor.
- **Verificación de restore points:** `kopia snapshot verify` estructural (nivel 1) o con lectura de contenido por porcentaje (nivel 2), en segundo plano; resultado y detalle en el propio punto.
- **Explorador de snapshots:** navegación de directorios vía `kopia show` (JSON interno de Kopia) con validación anti-traversal, y descarga de archivos por streaming (`kopia show` a la respuesta), auditadas ambas.
- **Restauración de archivos:** job `RESTORE_FILE` hacia el equipo de origen u otro agente (mismo SO), con destino absoluto o `in_place`, validación de rutas y resultado por elemento.
- **Alertas:** deduplicadas por clave, severidad (critical/high/medium/low), ack y resolución, re-notificación periódica configurable; webhook firmado con HMAC-SHA256 (`X-BDR-Signature`) y email por SMTP con STARTTLS; prueba de notificaciones.
- **Agente (Kopia real verificado):**
  - Conexión al repositorio desde `GET /agent/repository-credentials` (filesystem: contraseña del repositorio; server: usuario por agente); políticas de exclusión y retención; snapshot con resumen real (tamaño, ficheros, errores); restore.
  - Ciclo con heartbeat concurrente al job, cancelación cooperativa, logs por lotes (`POST /jobs/{id}/log`), heartbeat `RUNNING_BACKUP`/`RESTORING`.
  - mTLS: CSR ECDSA P-256 en el enrolamiento, CA interna propia, pin del servidor (`--server-fingerprint`), renovación de certificado; compatible con `agent.json` 0.2/0.3.
  - Inventario amplio: discos/particiones/LVM/LUKS (lsblk o /sys), red, firmware UEFI/Secure Boot, TPM, BitLocker por PowerShell; histórico por hash en el servidor.
- **Instalación de agentes:** `bdr-agent register`, instaladores Linux (systemd endurecido + `install.sh` + `.deb` generado sin dpkg) y Windows (`install.ps1` con ACL de datos, tarea programada como SYSTEM), `scripts/build-agents.sh` con sumas SHA-256.
- **Despliegue:** Compose con servicio `kopia-init` para crear el repositorio, documentación de secretos y mTLS en `deploy/README.md`.
- **Smoke E2E con Kopia real:** backup con exclusiones → restore point → verify estructural → navegación → descarga → restore de archivo con comparación de contenido → alerta de fallo provocado → SSE → reinicio con persistencia → cadena de auditoría → resumen.

### Cambiado

- `store` rediseñado: documento `State` tipado con transacciones `View`/`Update`; migración automática del `state.json` 0.2/0.3 (con copia `.v1.bak`).
- El plano de control puede conectarse directamente al repositorio Kopia (kopia.config en su directorio de datos) para navegar y verificar; si no, esas funciones se marcan como no disponibles en lugar de fallar.
- `os_family` acepta `darwin` para desarrollo.

### Limitaciones

- Sin PostgreSQL ni River; sin mTLS obligatorio (API key + TLS opcional por listener).
- El webhook/email no reintentan con backoff; los fallos quedan en el log.
- En modo repositorio filesystem todos los agentes comparten la contraseña; el aislamiento por agente exige el modo `server` (ya disponible, ver arriba). Kopia no liga el hostname en el handshake: las credenciales robadas se revocan rotando.
- La verificación de contenido (nivel 2) es muestreada por porcentaje.
- El panel se actualiza a las pantallas nuevas en `apps/web` (ver 0.4.0 del panel).

---

## [0.3.0-dev] — 2026-11-16

Panel web operativo.

### Añadido

- **Panel Next.js 15** en `apps/web` con App Router, TypeScript y Tailwind:
  - Login con token de administración validado contra la API y guardado solo en `sessionStorage`.
  - Resumen con cobertura, planes, trabajos recientes y accesos rápidos.
  - Equipos: estado, SO, hardware, último contacto, último job, búsqueda y **Backup ahora**.
  - Modal de instalación con token de un solo uso, caducidad, comandos Windows/Linux y avisos de seguridad.
  - Planes: creación con rutas/exclusiones y asignación a equipos.
  - Trabajos: filtros por estado, progreso, errores y refresco automático.
- **Proxy runtime** en route handlers de Next:
  - `/api/v1/[...path]` y `/healthz` reenvían a `BDR_API_URL` sin recompilar el panel.
  - Cabeceras de autenticación y errores RFC 7807 preservados.
- **Diseño visual propio**: consola industrial, tipografía Barlow Condensed + IBM Plex, rejilla técnica, acento lima y estados accesibles.
- **Docker**: `deploy/Dockerfile.web` y servicio `web` en Compose.
- **Smoke web**: `scripts/smoke-web.sh` arranca API y panel, valida el proxy y el HTML.
- **Makefile**: `web-install`, `web-build`, `web-dev`, `smoke-web`.

### Limitaciones

- Sin TOTP ni sesiones de servidor; el token vive en la pestaña.
- Sin HTTPS.
- Sin explorador de snapshots ni wizard de restauración.
- El panel no se ha probado en un navegador real automatizado; sí su build, proxy y HTML.

---

## [0.2.0-dev] — 2026-11-16

Planes, jobs y persistencia.

### Añadido

- **Almacenamiento persistente en fichero** (`store.File`):
  - Agentes, tokens, planes, asignaciones y jobs en `state.json`.
  - Escritura con temporal + `fsync` y permisos 0600.
  - Fallback no atómico en Windows cuando `Rename` sobre un destino existente falla.
  - Recarga al arrancar y reconstrucción de índices (hash de API key, asignaciones).
- **Planes de protección**:
  - `POST/GET /api/v1/admin/backup-plans`.
  - Rutas y exclusiones; `kind=file` por ahora.
- **Asignaciones**:
  - `POST /api/v1/admin/backup-plans/{id}/assign`, idempotente por plan y agente.
- **Jobs**:
  - `POST /api/v1/admin/agents/{id}/backup` crea un job `BACKUP_FILE`.
  - Lease con expiración y recuperación de jobs cuyo lease caduca.
  - Progreso y cierre (`succeeded`/`failed`) desde el agente.
  - Listado y detalle administrativo.
- **Ejecución en el agente**:
  - `kopia snapshot create <ruta> --json` por cada ruta del plan.
  - Códigos `E_KOPIA_MISSING`, `E_KOPIA_FAILED`, `E_KOPIA_OUTPUT`, `E_CANCELED`, `E_PLAN_EMPTY`.
  - Runner sustituible; el smoke usa un Kopia falso.
- **Smoke test ampliado**: enrolamiento, plan, asignación, job, ejecución, reinicio persistente y token reutilizado.
- **Tests**: store en memoria y fichero, lease/caducidad, ejecutor, wrapper ausente y flujo API de planes/jobs.

### Cambiado

- El servidor usa `--store file` por defecto (`state.json` en `--data-dir`); `--store memory` sigue disponible.
- `README.md` y `DEVELOPMENT.md` reflejan el estado real.

### Limitaciones

- Sin PostgreSQL ni cola River.
- El wrapper de Kopia no se ha probado contra un repositorio real.
- Un job por agente y heartbeat bloqueado durante la ejecución.
- Sin panel.

---

## [0.1.0-dev] — 2026-11-16

Primer vertical slice funcional.

### Añadido

- **Servidor `bdr-control`** en Go, sin dependencias externas.
  - `/healthz` y `/readyz`.
  - Logs JSON con redacción de secretos.
  - Errores `application/problem+json` (RFC 7807) con `code` y `request_id`.
  - Límites de cuerpo, timeouts y apagado ordenado.
- **Enrolamiento** con token de un solo uso:
  - El administrador crea el token; solo se guarda su SHA-256.
  - El agente recibe una API key una sola vez; solo se guarda su hash.
  - Caducidad, binding opcional a hostname y rechazo de reutilización (410).
- **Heartbeat e inventario**:
  - API key por agente.
  - Estado `pending`/`online`/`offline`/`revoked` calculado por último contacto.
  - Inventario mínimo: hostname, SO, arquitectura, CPU, RAM y disco del sistema.
- **Agente `bdr-agent`**:
  - Comandos `enroll`, `run --once`, `run`, `status`.
  - Configuración local `agent.json` con permisos 0600 y escritura atómica.
  - Inventario específico de Windows (kernel32) y Linux (`/proc`, `os-release`, `statfs`).
  - Compilación cruzada `GOOS=linux` verificada.
- **Tests**: control, store, cliente, configuración e inventario.
- **Smoke test E2E**: servidor + agente reales, token de un solo uso y listado online.
- **Despliegue**: Makefile, Dockerfile y Docker Compose de desarrollo.
- **Documentación**: `DEVELOPMENT.md` y estado de implementación en el README.

### Limitaciones conocidas

- Almacenamiento en memoria; se pierde al reiniciar.
- HTTP sin TLS y API key en lugar de mTLS.
- Sin panel Next.js.
- Sin Kopia, jobs, backup, imagen, P2V ni ISO.
- El inventario no incluye todavía discos/particiones completos, VSS ni BitLocker.

### Seguridad

- No usar fuera de localhost o una red de laboratorio.
- El token de administración se toma de `BDR_ADMIN_TOKEN`; `--dev` usa un valor fijo solo para desarrollo.
