---
title: CLI bdrctl
description: CLI multiplataforma para consola, scripts y CI/CD — login con token o interactivo, perfiles, seguimiento de jobs en vivo y llamadas genéricas a la API.
sidebar:
  order: 4
---

`bdrctl` es la CLI oficial para operar el plano de control de BDR desde
consola, scripts y pipelines de CI/CD, reutilizando la API REST `/api/v1`
y el SDK Go. Se distribuye para Linux, macOS y Windows con cada release
(verificada en `SHA256SUMS`), y cubre las mismas operaciones que el panel
web — incluidos los grupos de la [API REST](/bdr/docs/es/reference/api/) que no
tienen comando dedicado.

## Instalación

Instala en macOS o Linux vía Homebrew (consulta [Gestores de paquetes](/bdr/docs/es/quick-start/package-managers/)):

```bash
brew install juansoler/bdr/bdrctl
```

O descarga el binario de tu plataforma desde la
[página de releases](https://github.com/juansoler/bdr/releases)
(`bdrctl-<os>-<arch>`) o compílalo en local:

```bash
make build
# binario generado en ./bin/bdrctl
./bin/bdrctl version
```

## Login y perfiles

Dos modos de autenticación:

```bash
# Token de API (creado en Settings → API & CLI)
bdrctl login --url https://bdr.example --token bdt_REPLACE_ME

# Interactivo: email + contraseña + TOTP (sin eco)
bdrctl login --url https://bdr.example --email operador@example
```

El modo interactivo emite un token personal vinculado a tu usuario
(`POST /api/v1/auth/tokens`) y guarda el perfil en
`~/.config/bdr/config.json` (Windows: `%APPDATA%\bdr\config.json`) con
permisos `0600`. `bdrctl whoami` muestra la identidad activa y
`bdrctl logout --revoke` revoca el token en el servidor y limpia el
perfil.

Los entornos múltiples se manejan con perfiles:

```bash
bdrctl --profile prod login --url https://bdr-prod.example --token bdt_REPLACE_ME
bdrctl context list
bdrctl context use prod
bdrctl whoami
```

:::note
Precedencia de configuración: flags (`--url`, `--token`, `--profile`,
`--ca-file`, `--insecure`) sobre variables de entorno (`BDR_URL`,
`BDR_TOKEN`, `BDR_PROFILE`, `BDR_CA_FILE`, `BDR_INSECURE`) sobre el
perfil activo. Un fichero de configuración propio se selecciona con el
flag global `--config`.
:::

## Formatos de salida y códigos de salida

Todos los comandos de consulta admiten:

- `-o table` (por defecto): tabla legible en consola.
- `-o wide`: columnas extendidas con IDs completos.
- `-o json` / `-o yaml`: salida estructurada para `jq`, `yq` o scripts.
- `-q` / `--quiet`: imprime únicamente los IDs, uno por línea.

```bash
bdrctl agents list -o json | jq .   # salida estructurada para scripts
bdrctl agents list -q               # solo IDs, uno por línea
```

Códigos de salida: `0` éxito · `1` error general o job fallido · `2`
error de uso · `3` autenticación/permisos (`401`/`403`) · `4` recurso no
encontrado (`404`).

## Tabla de comandos

| Comando | Para qué sirve |
|---|---|
| `bdrctl status` | Estado global del servidor. |
| `bdrctl version` | Versión de la CLI. |
| `bdrctl agents list` | Equipos y su estado. |
| `bdrctl agents get srv-web01` | Un equipo (acepta ID, prefijo único o hostname). |
| `bdrctl agents backup srv-web01 --watch` | Backup bajo demanda con seguimiento en vivo. |
| `bdrctl agents maintenance srv-web01 --minutes 60 --reason "parcheo"` | Ventana de mantenimiento. |
| `bdrctl agents installer --os linux --arch amd64` | Imprime el one-liner de instalación para un equipo nuevo. |
| `bdrctl groups list` | Grupos de equipos. |
| `bdrctl plans list` / `plans create -f plan.yaml` / `plans assign diario-etc --group linux-prod` | Planes de backup y asignación. |
| `bdrctl jobs list --state running` | Jobs con filtros. |
| `bdrctl jobs watch <job-id>` | Seguimiento en vivo de un job (SSE). |
| `bdrctl jobs cancel <job-id>` / `jobs retry <job-id>` | Cancelación cooperativa y reintento. |
| `bdrctl rp list --agent srv-web01` | Puntos de recuperación de un equipo. |
| `bdrctl rp files <rp-id> --path /etc` | Navegar los ficheros de un punto de recuperación. |
| `bdrctl rp search <rp-id> nginx.conf` | Localizar un fichero. |
| `bdrctl rp verify <rp-id> --files-percent 10 --watch` | Verificación de recuperabilidad. |
| `bdrctl rp restore-files <rp-id> --agent srv-web01 --dest /tmp/restore --watch` | Restauración de ficheros. |
| `bdrctl alerts list --state open` / `alerts ack <alert-id>` | Alertas. |
| `bdrctl storage list` | Destinos de almacenamiento. |
| `bdrctl tokens list --mine` | Tokens de API. |
| `bdrctl audit verify` | Verificación de la cadena de auditoría. |
| `bdrctl config export > bdr-config.json` | Exportar la configuración. |
| `bdrctl shell srv-win01 --shell powershell` | Terminal remota interactiva. |
| `bdrctl terminal sessions` | Sesiones de terminal remota. |
| `bdrctl api GET <ruta>` | Llamada genérica a cualquier endpoint. |
| `bdrctl completion bash` | Autocompletado de shell. |

## Seguimiento de jobs en vivo

`bdrctl jobs watch` consume el mismo flujo SSE que el panel (`progress`,
`state`, `log`, `done`), así que sigues un backup o una restauración
desde la terminal mientras corre. El flag `--watch` de comandos como
`agents backup` y `rp restore-files` hace lo mismo para el job que
lanzan.

## Shell remoto

`bdrctl shell <equipo>` abre una PTY interactiva por el canal saliente
del agente, con redimensionado automático de ventana; `--shell` elige el
shell remoto (por ejemplo `powershell` en Windows). `bdrctl terminal
sessions` lista las sesiones de terminal remota activas.

## Llamadas genéricas a la API

`bdrctl api METHOD <ruta>` alcanza cualquier endpoint REST — incluidos
los grupos de Proxmox, VMware, SQL Server y PostgreSQL — sin salir de la
shell:

```bash
bdrctl api GET /api/v1/admin/proxmox/instances
bdrctl api GET /api/v1/admin/vmware/plans
bdrctl api POST /api/v1/admin/sql/discover -d '{"agent_id":"..."}'
```

:::tip
Para scripts, prefiere `-o json` filtrado con `jq` y `-q` cuando solo
necesites IDs; comprueba el código de salida (`3` para tokens caducados)
antes de reintentar.
:::

## Autocompletado de shell

```bash
source <(bdrctl completion bash)                                # Bash
bdrctl completion zsh > "${fpath[1]}/_bdrctl"                   # Zsh
bdrctl completion fish | source                                 # Fish
bdrctl completion powershell | Out-String | Invoke-Expression   # PowerShell
```
