[English](README.md) · **Español**

<div align="center">

# 🔐 BDR Self-Hosted

**Plataforma self-hosted de copias de seguridad y recuperación ante desastres**

Imágenes completas · archivos · VMs de Proxmox · VMware ESXi/vCenter · SQL Server · PostgreSQL · P2V · CLI `bdrctl` · API OpenAPI 3.1 · cifrado en cliente · verificación de recuperabilidad

[![CI](https://github.com/juansoler/bdr/actions/workflows/ci.yml/badge.svg)](https://github.com/juansoler/bdr/actions/workflows/ci.yml)
[![Release](https://github.com/juansoler/bdr/actions/workflows/release.yml/badge.svg)](https://github.com/juansoler/bdr/releases)
[![GitHub release](https://img.shields.io/github/v/release/juansoler/bdr?include_prereleases)](https://github.com/juansoler/bdr/releases)
[![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](https://go.dev)
[![Next.js](https://img.shields.io/badge/Next.js-15-black?logo=next.js)](https://nextjs.org)
[![License](https://img.shields.io/badge/License-Apache_2.0-blue.svg)](LICENSE)
[![Web](https://img.shields.io/badge/web-juansoler.github.io%2Fbdr-c8ff4d)](https://juansoler.github.io/bdr/)

**Servidor de binario único** (panel web embebido) · **Agentes para Linux, macOS y Windows** · **Sin coste por carga de trabajo**

🌐 **[Web del proyecto](https://juansoler.github.io/bdr/)** — capacidades, seguridad e instalación en una página.

## 📸 Capturas

| | |
|---|---|
| ![Resumen de protección](docs/screenshots/dashboard.png) | ![Equipos con inventario](docs/screenshots/agents.png) |
| ![Detalle del equipo](docs/screenshots/agent-detail.png) | ![Panel en móvil](docs/screenshots/dashboard-mobile.png) |

</div>

---

## ¿Qué es BDR?

BDR es una plataforma de protección de datos construida sobre componentes open
source probados — **Kopia** para el repositorio de archivos, **Proxmox Backup
Server** para VMs, **govmomi** (Apache-2.0) para la API de vSphere,
VSS/LVM/Btrfs/ZFS para consistencia y QEMU para virtualización — con un plano
de control propio que los orquesta como un solo producto.

El objetivo es subconjunto deliberado de una suite completa de BDR, con tres
diferencias de diseño: **código 100 % auditable**, **estándares abiertos** y
**cero coste por carga de trabajo**.

```text
┌─────────────────────────────── tu servidor ───────────────────────────────┐
│                                                                          │
│   ┌──────────────────────── bdr-control (binario único) ──────────────┐  │
│   │  🌐 Panel web embebido   🔐 API REST + mTLS   ⏱ Programador        │  │
│   └────────┬───────────────────────┬───────────────────────┬──────────┘  │
│            │ :8080                 │ :8443 (mTLS)          │             │
│   ┌────────▼─────────┐    ┌────────▼─────────┐    ┌────────▼─────────┐   │
│   │  PostgreSQL      │    │ Repositorio      │    │ Kopia Repository │   │
│   │  (o state.json)  │    │ Kopia (NAS/S3)   │    │ Server (opcional)│   │
│   └──────────────────┘    └────────▲─────────┘    └──────────────────┘   │
└─────────────────────────────────────┼─────────────────────────────────────┘
                                      │ dedup + zstd + cifrado cliente
        ┌─────────────────────────────┼─────────────────────────────┐
        │                             │                             │
   ┌────┴─────┐                 ┌─────┴─────┐                ┌──────┴─────┐
   │ 🐧 Linux │                 │ 🪟 Windows│                │ 🍎 macOS   │
   │ bdr-agent│                 │ bdr-agent │                │ bdr-agent  │
   └──────────┘                 └───────────┘                └────────────┘
```

## Características

| Capacidad | Detalle | Estado |
|---|---|---|
| **Servidor** | Binario único con API REST, panel web embebido bilingüe (EN/ES), mTLS y logs JSON | ✅ |
| **Imagen completa y VSS** | Captura Windows VSS en vivo preservando GPT/MBR/ESP/MSR/WinRE, exclusión de carpetas por bitmap NTFS (ceros en subida + poda al restaurar) y streams dispersos de 4/16 MiB con SHA-256 | ✅ |
| **ISO oficial de rescate** | ISO híbrida BIOS+UEFI con NetBird VPN, sincronización NTP para S3, asistente interactivo (`bdr-agent rescue`), verificación física SHA-256 (omisible con `ESC`) y reparación automática de arranque UEFI/NVRAM | ✅ |
| **Proxmox y P2V** | Backup/restauración directa de VMs (`qemu-nbd`) y LXC (`vzdump` + zstd) a S3/SMB/local (`in_place` / `new`); **backup completo o selectivo de nodo PVE (`PVEBundle`)** con configuración del host (`/etc/pve`, usuarios/ACLs, firewall, storages remotos, `config.db`) + selección de VMs/LXCs; **restauración segura por capas** en un PVE nuevo vacío (rollback previo automático, *merge* seguro de storages remotos, `/etc/network/interfaces` en staging sin cortar la IP de gestión, remapeo de storages y puentes `vmbr*`, política de VMID `preserve_or_auto`); **migración directa PVE → PVE** (configuración del host + QEMU + LXC vía `MigrateRelay` en memoria); más **creación y restauración P2V** desde imágenes físicas/VSS con OVMF/SeaBIOS y vTPM | ✅ |
| **VMware ESXi/vCenter** | Backup completo e **incremental por CBT** (VM encendida o apagada, consistencia crash/aplicación) por la API de vSphere sin instalar nada en el host; restauración a VM nueva o **in situ** con intercambio atómico de discos y rollback; restore cross-vCenter; planes programados con alertas de RPO (restauraciones/migraciones con **vTPM** requieren **vCenter con Key Provider configurado**, no soportado en ESXi standalone) | ✅ |
| **S3 Object Lock y reanudación** | Subida multipart compatible con Ceph RGW / Hetzner, retención `GOVERNANCE`, sin límite global de 24 h y reanudación entre días reutilizando segmentos por clave y SHA-256 | ✅ |
| **Backup de archivos** | Kopia real: incremental, dedup por contenido, compresión zstd, cifrado en cliente | ✅ |
| **Restore points** | Verificación física bit a bit, explorador de archivos y restauración bare-metal/P2V/en sitio | ✅ |
| **SQL Server** | Backups nativos FULL/DIFF/LOG/COPY_ONLY con COMPRESSION+CHECKSUM, VERIFYONLY, DBCC CHECKDB, planes con `verify_cron`, cadenas por LSN con PITR (`STOPAT`), cifrado nativo con custodia de certificados, runbook de `master`, detección automática de instancias | ✅ |
| **PostgreSQL** | `pg_dump` custom comprimido con verificación `pg_restore --list`, restauración con `createdb`/`--clean`, inventario y detección automática de instancias | ✅ |
| **Pantalla y terminal** | Consola y terminal remotas en el navegador (tiles JPEG estilo MeshCentral, helper nativo en Windows) | ✅ |
| **CLI `bdrctl` y API OpenAPI 3.1** | CLI multiplataforma (`linux`/`macOS`/`Windows`) con perfiles, login por token o email/password/TOTP, `jobs watch` por SSE, terminal remota interactiva (`bdrctl shell`), `bdrctl api` y autocompletado; especificación `/api/v1/openapi.{json,yaml}`, visor autohospedado `/api/docs`, gestión de tokens en **Ajustes → API y CLI** y SDK Go (`packages/bdrclient`) | ✅ |
| **Agentes** | Enrolamiento con token de un solo uso, inventario (discos, firmware/Secure Boot/TPM, BitLocker/LUKS), auto-actualización verificada | ✅ |
| **Gestores de paquetes** | Paquete oficial de Chocolatey (`bdr-agent` para Windows con enrolamiento en un paso `/Server`/`/Token` y servicio SCM) y tap de Homebrew `juansoler/bdr` (`bdr-agent` y `bdrctl` en macOS/Linux con `brew services`), verificación estricta SHA-256 contra la release y `BDR_NO_SELFUPDATE=1` | ✅ |
| **Programación** | Planes con cron, ventanas de horario, retención GFS, grupos con jerarquía | ✅ |
| **Seguridad** | mTLS obligatorio de agentes, RBAC + sesiones + TOTP, tokens de API (`bdt_...`) y tokens personales *self-service* con revocación en cascada, auditoría encadenada, secretos cifrados AES-256-GCM | ✅ |
| **Alertas** | Deduplicación, webhook firmado, email con reintentos | ✅ |
| **Actualizaciones** | Canal de releases firmado (Ed25519): el servidor **notifica** y tú decides | ✅ |
| **Persistencia** | PostgreSQL opcional con migraciones y auditoría duradera | ✅ |
| PITR físico de PostgreSQL (`pg_basebackup` + WAL) | Extensión de la fase 2b | 🚧 |
| Réplica 3-2-1 a S3 con Object Lock | Fase 3 | 🚧 |

## 🚀 Inicio rápido

### 1 · Instala el servidor (Linux / macOS)

```bash
curl -fsSL https://github.com/juansoler/bdr/releases/latest/download/install-linux.sh -o install.sh
less install.sh          # revisa siempre antes de ejecutar
sudo bash install.sh
```

<details>
<summary><strong>🪟 Windows (PowerShell como administrador)</strong></summary>

```powershell
irm https://github.com/juansoler/bdr/releases/latest/download/install-windows.ps1 -OutFile install-windows.ps1
notepad install-windows.ps1
.\install-windows.ps1
```

</details>

<details>
<summary>🐳 Docker / Compose</summary>

```bash
git clone https://github.com/juansoler/bdr.git && cd bdr/deploy
cp .env.example .env && chmod 600 .env
# Genera los secretos (una sola vez) y pégalos en las claves vacías de .env
for v in BDR_ADMIN_TOKEN BDR_SECRET_KEY; do echo "$v=$(openssl rand -base64 32)"; done
for v in BDR_KOPIA_PASSWORD BDR_KOPIA_CONTROL_PASSWORD BDR_DB_PASSWORD; do echo "$v=$(openssl rand -hex 32)"; done
${EDITOR:-vi} .env    # pega los secretos y pon tu dominio (BDR_DOMAIN, BDR_PUBLIC_HOST)
docker compose -f docker-compose.prod.yml config -q    # valida las variables sin arrancar nada
docker compose -f docker-compose.prod.yml run --rm kopia-init   # una vez
docker compose -f docker-compose.prod.yml up -d
```

Cada variable está explicada en `deploy/.env.example`; el runbook completo, en [`deploy/PRODUCTION.md`](deploy/PRODUCTION.md).

</details>

<details>
<summary>⚠️ ¿El <code>curl</code> devuelve 404?</summary>

Si el repositorio es **privado**, los assets de releases no se pueden descargar
sin autenticación. Opciones:

```bash
# Con gh CLI (más cómodo): última release, sin tag
gh release download -R juansoler/bdr -p install-linux.sh
sudo bash install-linux.sh

# O con un token en el header:
curl -H "Authorization: Bearer $GITHUB_TOKEN" \
  -fsSL https://github.com/juansoler/bdr/releases/latest/download/install-linux.sh -o install-linux.sh
sudo bash install-linux.sh
```

</details>

### 2 · Entra en el panel

El instalador genera los secretos y arranca el servicio. Conéctate a
`http://<servidor>:8080` y entra o bien con el token de administración de
`/etc/bdr/bdr.env`:

```bash
sudo grep BDR_ADMIN_TOKEN /etc/bdr/bdr.env
```

…o crea una cuenta personal (con TOTP opcional) tras entrar:
**Ajustes → Usuarios**.

> **Puertos por defecto:** TCP `8080` panel + REST API · TCP `8443`
> listener de agentes (mTLS) · TCP `51515` Kopia Repository Server
> (opcional) · TCP `80`/`443` Caddy (stack de Compose). Requisitos:
> servidor Linux (amd64/arm64/arm), macOS o Windows; Kopia `0.23.1`
> va incluido.
>
> **Producción:** pon TLS delante (el stack de Compose incluye Caddy;
> viene con `tls internal` — borra esa línea para Let's Encrypt) y sigue
> el checklist de
> [`deploy/PRODUCTION.md`](deploy/PRODUCTION.md#8-checklist-de-seguridad-antes-de-producción).

#### Verifica una release (recomendado)

```bash
# 1 · Sumas (descarga los assets con su nombre real antes)
curl -fsSLO https://github.com/juansoler/bdr/releases/latest/download/SHA256SUMS
shasum -a 256 -c SHA256SUMS          # o: sha256sum -c SHA256SUMS

# 2 · El canal de actualizaciones está firmado con Ed25519; la clave
#     pública va embebida en bdr-control (packages/updatekey).
curl -fsSL -O https://github.com/juansoler/bdr/releases/latest/download/latest.json{,.sig}

# 3 · Procedencia de compilación (attestations de GitHub)
gh attestation verify bdr-control-linux-amd64.tar.gz -R juansoler/bdr
```

### 3 · Instala tu primer agente

En el panel: **Equipos → Añadir equipo** → genera el instalador para la
plataforma y copia el one-liner (el token de enrolamiento viaja embebido y es
de un solo uso):

```bash
# Linux — en el equipo protegido
# Linux — dos pasos: descarga a fichero y ejecuta (evita el clásico
# "Bad file descriptor" de sudo+fd y funciona con o sin sudo)
curl -fsSL "https://bdr.example/api/v1/download/installer/linux-amd64/<TOKEN>" -o /tmp/bdr-install.sh && sudo bash /tmp/bdr-install.sh
```

```powershell
# Windows — PowerShell como administrador
irm "https://bdr.example/api/v1/download/installer/windows-amd64/<TOKEN>.ps1" | iex
```

<details>
<summary>📦 Gestores de paquetes: Chocolatey / Homebrew</summary>

```powershell
# Windows (Chocolatey) — instala y enrola en un paso
choco install bdr-agent --params "'/Server:http://bdr.example:8080 /Token:<TOKEN>'"
```

```bash
# macOS / Linux (tap de Homebrew) — instala, enrola y arranca como servicio
brew install juansoler/bdr/bdrctl    # CLI para operar el plano de control
brew install juansoler/bdr/bdr-agent
bdr-agent register --server http://bdr.example:8080 --token <TOKEN> --data-dir "$(brew --prefix)/var/bdr"
brew services start juansoler/bdr/bdr-agent
```

Las instalaciones gestionadas por paquete desactivan la auto-actualización del
agente (`BDR_NO_SELFUPDATE=1`): la versión se actualiza con `choco upgrade
bdr-agent` / `brew upgrade bdr-agent bdrctl`, nunca por el propio binario.
Consulta la [guía de Chocolatey y Homebrew](https://juansoler.github.io/bdr/docs/es/quick-start/package-managers/)
para parámetros, actualizaciones y detalles; los instaladores *one-liner* siguen
siendo la vía recomendada para flotas gestionadas.

</details>

El agente se enrola con mTLS, publica heartbeat e inventario, y aparece en el
panel. Lanza un **backup ahora** y verifica que el restore point es
recuperable.

> Los instaladores son de un solo uso y **no re-ejecutables**: si el equipo ya
> tiene un agente enrolado, el instalador **pregunta** si quieres olvidar el
> servidor anterior y enrolar el equipo en este (al confirmar, borra la config
> y la identidad mTLS antiguas); sin terminal interactiva aborta para no crear
> un equipo duplicado (se fuerza con `BDR_FORCE_REENROLL=1` si de verdad
> quieres uno nuevo). Para recuperar un agente existente desconectado sin
> borrar nada usa **Reconectar** en su ficha: genera un token que lo reenlaza
> conservando su identidad, grupos, planes e historial.

### 4 · Actualiza cuando quieras

El servidor consulta el canal de releases firmado (Ed25519, clave pública
embebida en el binario) y te **notifica** en el panel: nada se instala sin
tu confirmación. Los agentes se actualizan solos cuando están ociosos,
verificando el SHA-256 del binario.

### 5 · Desinstala cuando quieras

El procedimiento por sistema operativo (agente y servidor, con scripts y
comandos manuales equivalentes) está en
[`deploy/uninstall/README.md`](deploy/uninstall/README.md). Por defecto los
desinstaladores solo detienen el servicio y eliminan los binarios: el estado,
los secretos y el repositorio Kopia **se conservan**; con `--purge` /
`-Purge` se borra todo (con confirmación, y las copias externas NAS/S3
quedan siempre fuera).

```bash
# Linux / macOS — en el equipo protegido
curl -fsSL https://github.com/juansoler/bdr/releases/latest/download/uninstall-agent.sh -o /tmp/uninstall-agent.sh
sudo bash /tmp/uninstall-agent.sh
```

## 🗄️ Bases de datos: SQL Server y PostgreSQL

El motor corre **dentro del agente instalado en el host de la base de datos**
y los jobs se orquestan desde el plano de control: backup nativo →
transferencia al destino (S3/SMB/local, con Object Lock GOVERNANCE
opcional) → catálogo con metadatos para la restauración. Al elegir el
agente en el panel, **las instancias se detectan automáticamente** y el
selector de bases se rellena solo.

### SQL Server (panel → SQL Server)

Requisitos en el host (Windows):

1. **Agente BDR** instalado (corre como LocalSystem → SSPI como
   `NT AUTHORITY\SYSTEM`).
2. **Login y permisos** en SQL Server — el conjunto mínimo validado:

   ```sql
   CREATE LOGIN [NT AUTHORITY\SYSTEM] FROM WINDOWS;  -- si no existe ya
   ALTER SERVER ROLE dbcreator     ADD MEMBER [NT AUTHORITY\SYSTEM]; -- VERIFYONLY/RESTORE
   -- por base: db_backupoperator (o sysadmin en laboratorio)
   ```

3. **Staging**: automático — el agente consulta el `BackupDirectory` de la
   instancia (`xp_instance_regread`). Sobreescribe con la variable de
   entorno del servicio:

   ```powershell
   reg add "HKLM\SYSTEM\CurrentControlSet\Services\bdr-agent" /v Environment /t REG_MULTI_SZ /d "BDR_SQL_STAGING=C:\bdr-sql-staging" /f
   ```

   (la carpeta debe ser escribible por la cuenta del servicio de SQL:
   `icacls C:\bdr-sql-staging /grant "NT Service\MSSQLSERVER:(OI)(CI)M" /t`)

Flujo en el panel: elige agente → **autodetección de instancias** →
elige base del selector → **Backup** (FULL/DIFF/LOG/COPY_ONLY, destino,
retención, VERIFYONLY) → planes programados con cron y `verify_cron` →
**CheckDB** (DBCC con alerta si hay corrupción) → **Restaurar** con
cadena calculada FULL→DIFF→LOG por continuidad de LSN, PITR con punto en
el tiempo y destino en otra instancia (WITH REPLACE / MOVE).

Extras: **cifrado nativo** (`WITH ENCRYPTION` por certificado custodiado —
la custodia `.cer/.pvk` se sella en el control y alerta si falta),
**runbook de master** con `bdr-sql runbook-master` (la restauración de
`master` exige single-user manual y el motor la rechaza a propósito), y
**CLI de laboratorio** `bdr-sql` (discover/inventory/backup/chain/restore/
health) publicado como asset de cada release.

### PostgreSQL (panel → PostgreSQL)

Requisitos en el host:

1. **Agente BDR** + **cliente PostgreSQL** en el PATH del servicio
   (`pg_dump`, `pg_restore`, `createdb` — paquete `postgresql-client`).
2. **Credenciales de conexión** — nunca viajan por la API; el agente usa
   su entorno (o `.pgpass`):

   ```bash
   # Linux (systemd):
   systemctl edit bdr-agent    # [Service] Environment=BDR_PG_PASSWORD=...
   systemctl restart bdr-agent
   ```

   ```powershell
   # Windows:
   reg add "HKLM\SYSTEM\CurrentControlSet\Services\bdr-agent" /v Environment /t REG_MULTI_SZ /d "BDR_PG_PASSWORD=..." /f
   Restart-Service bdr-agent
   ```

   Y un rol con permisos de lectura (p. ej. `GRANT pg_read_all_data TO
   bdr_backup;` — superusuario solo en laboratorio).

Flujo en el panel: elige agente → **autodetección** del puerto (servicios
`postgresql-*` en Windows, `pg_lsclusters`/`systemctl` en Linux) →
Inventario → Dump (`--format=custom`, comprimido, verificado con
`pg_restore --list` tras cada dump) → Restaurar con `createdb` (motor
limpio) o `--clean --if-exists` (reemplazo), destino en otra máquina
incluido.

### Variables de entorno del agente (motores de bases de datos)

| Variable | Motor | Uso |
|---|---|---|
| `BDR_SQL_STAGING` | SQL Server | Carpeta staging donde SQL Server escribe los `.bak` (default: `BackupDirectory` de la instancia) |
| `BDR_PG_PASSWORD` | PostgreSQL | Contraseña para pg_dump/pg_restore/inventario |
| `BDR_PG_STAGING` | PostgreSQL | Carpeta de dumps (default: temp del agente) |

### API de motores (resumen)

| Endpoint | Operación |
|---|---|
| `POST /api/v1/admin/sql/{backup,restore,verify,checkdb,inventory,discover}` | Operaciones SQL Server (el restore exige `confirm: true`) |
| `GET /api/v1/admin/sql/restore-points` · `POST /api/v1/admin/sql/restore-chain` | Catálogo SQL y cadena calculada por LSN |
| `POST /api/v1/admin/sql/{plans}` + `PUT/DELETE …/plans/{id}` | Planes SQL programados (cron + `verify_cron`) |
| `POST /api/v1/admin/sql/certbackup` | Custodia de certificados (cifrado nativo) |
| `POST /api/v1/admin/pg/{dump,restore,verify,inventory,discover}` · `GET …/restore-points` | Operaciones PostgreSQL |

## 💻 CLI (`bdrctl`), API REST (OpenAPI 3.1) y SDK Go

Además del panel web, BDR se puede operar íntegramente desde consola, scripts y CI/CD con **`bdrctl`** y la API REST documentada:

- **Descarga, paquete o compilación:** instala en macOS/Linux con `brew install juansoler/bdr/bdrctl`, descarga `bdrctl-linux-amd64`, `bdrctl-darwin-arm64` o `bdrctl-windows-amd64.exe` desde las [releases](https://github.com/juansoler/bdr/releases) (verificado en `SHA256SUMS`), o compílalo con `make build` (`./bin/bdrctl`).
- **Autenticación y perfiles:** soporta tokens RBAC (`bdt_...` generados en **Ajustes → API y CLI**), variables de entorno (`BDR_URL`, `BDR_TOKEN`) o login interactivo con email, contraseña y TOTP (`POST /api/v1/auth/tokens`), guardado en `~/.config/bdr/config.json` (`0600`) y revocable con `bdrctl logout --revoke`.
- **OpenAPI 3.1 y SDK Go:** cada servidor expone `/api/v1/openapi.json`, `/api/v1/openapi.yaml` y un visor interactivo autohospedado en `/api/docs` (sin CDNs externos). El cliente Go reutilizable vive en [`packages/bdrclient`](packages/bdrclient).

```bash
bdrctl login --url https://bdr.example --token bdt_REPLACE_ME   # o login interactivo sin --token
bdrctl status
bdrctl agents list -o json
bdrctl agents backup srv-web01 --watch
bdrctl jobs watch <job-id>
bdrctl rp files <rp-id> --path /etc
bdrctl shell srv-web01
bdrctl api GET /api/v1/admin/vmware/plans
bdrctl completion bash   # o zsh | fish | powershell
```

Consulta la guía completa en [`docs/cli-bdrctl.md`](docs/cli-bdrctl.md) y el contrato normativo en [`docs/06-api.md`](docs/06-api.md).

## 🧩 Arquitectura técnica

| Componente | Elección |
|---|---|
| Servidor y agentes | Go (binario único, cross-platform) |
| Panel | Next.js 15 (export estático embebido con `go:embed`, English / Español) |
| Base de datos | PostgreSQL (alternativa: `state.json` con cifrado en reposo) |
| Motor de archivos | Kopia (Apache-2.0), fijado por versión |
| Imagen y P2V | Windows VSS + exclusión por bitmap NTFS, `qemu-nbd` / `vzdump`, ISO de rescate híbrida (`ntfs-3g`, `efibootmgr`, NetBird) |
| SQL Server | T-SQL nativo vía `go-mssqldb` (SSPI), msdb para cadenas y LSNs |
| PostgreSQL | `pg_dump`/`pg_restore`/`createdb` (cliente oficial, formato custom) |
| VMs / LXC Proxmox | Streaming directo `qemu-nbd` y `vzdump` + orquestación PBS por API |
| VMs VMware | API de vSphere vía **govmomi** (streaming NFC + subida por HTTP del datastore, CBT); límites honestos en `vmware.md` |
| Repositorio | S3 (con Object Lock GOVERNANCE y reanudación entre días), SMB, ruta local o Kopia Repository Server |
| Seguridad | mTLS, TOTP, PBKDF2, auditoría encadenada, canales firmados |
| CLI y SDK | `bdrctl` multiplataforma + cliente Go `packages/bdrclient` + OpenAPI 3.1 en `/api/docs` |

## 📚 Documentación

| Doc | Contenido |
|---|---|
| [`DEVELOPMENT.md`](DEVELOPMENT.md) | Guía de desarrollo completa, API implementada y límites |
| [`docs/06-api.md`](docs/06-api.md) | Contrato de API REST `/api/v1`, OpenAPI 3.1 (`/api/docs`) y tokens personales |
| [`docs/cli-bdrctl.md`](docs/cli-bdrctl.md) | Guía de referencia de `bdrctl` (perfiles, SSE, `shell` remoto, `api`, autocompletado) |
| [`docs/04-arquitectura.md`](docs/04-arquitectura.md) | Componentes, flujos y modos de fallo |
| [`docs/12-iso-rescate.md`](docs/12-iso-rescate.md) | ISO oficial de rescate, NetBird, NTP y recuperación bare-metal |
| [`docs/13-seguridad.md`](docs/13-seguridad.md) | Modelo de amenazas y controles |
| [`deploy/PRODUCTION.md`](deploy/PRODUCTION.md) | Runbook de producción (PostgreSQL, mTLS, KRS, Caddy) |
| [`docs/19-roadmap.md`](docs/19-roadmap.md) | Fases y puertas de salida |
| [`docs/24-motor-sql-server.md`](docs/24-motor-sql-server.md) | Especificación del motor SQL Server (RF-40–46) |
| [`docs/vmware.md`](docs/vmware.md) | Proveedor VMware: consistencia, cadenas incrementales CBT, restauración, break-glass y nota de marcas |
| [`CONTRIBUTING.md`](CONTRIBUTING.md) | Cómo contribuir (DCO, tests, estilo) |
| [`SECURITY.md`](SECURITY.md) | Política de seguridad y cómo reportar vulnerabilidades |

## 🧪 Desarrollo

```bash
git clone https://github.com/juansoler/bdr.git && cd bdr
make web-build   # exporta el panel a apps/server/internal/webui/out (una vez)
make build       # compila bin/bdr-control + bin/bdr-agent + bin/bdrctl con el panel embebido
make test        # tests unitarios y de contrato
make smoke       # servidor + agente reales en localhost
make smoke-web   # panel embebido: /healthz, SPA, assets y API en el mismo origen
```

Requisitos: Go ≥ 1.26, Node 22 (solo para compilar el panel), curl y Python
para los smoke tests.

## 🗺️ Roadmap

| Fase | Alcance | Estado |
|---|---|---|
| 1 | MVP de archivos: agentes, planes, Kopia, panel, alertas | ✅ completa |
| 0.5 | PostgreSQL, mTLS estricto, Kopia Repository Server | ✅ completa |
| 2 | Imagen completa, Windows VSS + exclusión de carpetas, P2V en Proxmox, ISO híbrida de rescate | ✅ completa |
| 2b | Motores de bases de datos: SQL Server (RF-40–46) y PostgreSQL | ✅ núcleo completo — lab y PITR-PG en curso |
| 2c | Proveedor VMware: inventario, backup completo + incremental CBT, restore (nueva / in situ / cross), planes y panel | ✅ completa |
| 3 | Réplica 3-2-1 a S3 con Object Lock, verificación de arranque, HA | ⏳ |
| 4 | Instant restore, multitenancia, retención consciente de cadena (CBT VMware publicado en 0.24.0) | ⏳ |

## 🤝 Contribuir

Las contribuciones son bienvenidas bajo la **Apache License 2.0**. Lee
[`CONTRIBUTING.md`](CONTRIBUTING.md): DCO en cada commit, tests en verde y
sin marcas de terceros ni datos reales en el código.

## 🔐 Seguridad

Modelo de amenazas, controles y custodia de claves en
[`docs/13-seguridad.md`](docs/13-seguridad.md). Reporta vulnerabilidades en
privado siguiendo [`SECURITY.md`](SECURITY.md) — no abras un issue público.

## 📄 Licencias y atribución

- **BDR Self-Hosted**: [Apache License 2.0](LICENSE).
- **Terceros**: avisos de copyright y licencia de Kopia, dependencias Go,
  panel web y fuentes en
  [`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md) y [`NOTICE`](NOTICE).
- **Kopia**: Apache-2.0 — se redistribuye como binario auxiliar.
- **Next.js / React**: MIT — panel compilado a estáticos.
- **Fuentes del panel**: Barlow Condensed, IBM Plex Sans y IBM Plex Mono —
  SIL OFL 1.1 (ver [`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md) y
  [`NOTICE`](NOTICE)).
- **Proxmox VE / PBS**: AGPL-3.0 — se usan por API, no se redistribuye código.
- **govmomi** (github.com/vmware/govmomi): Apache-2.0 — dependencia Go
  enlazada para la API de vSphere. Su licencia no concede derechos de marca
  (§6): «VMware», «vSphere», «ESXi» y «vCenter» son marcas de VMware, Inc.
  y/o Broadcom Inc., usadas de forma descriptiva para indicar
  compatibilidad. BDR no está afiliado a, ni patrocinado ni avalado por
  ellos.

Los detalles completos están en [`NOTICE`](NOTICE).

---

<div align="center">

Hecho con ❤️ y sin coste por carga de trabajo.

</div>
