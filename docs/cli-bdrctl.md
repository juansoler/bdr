# Guía de referencia de `bdrctl`

`bdrctl` es la CLI oficial de BDR para operar el plano de control (`bdr-control`) desde consola, scripts y pipelines de CI/CD, reutilizando la API REST `/api/v1` y el SDK Go (`packages/bdrclient`).

## 1. Instalación

Descarga el binario de tu plataforma desde la sección de Releases (`bdrctl-<os>-<arch>`) o compílalo en local:

```bash
make build
# Binario generado en ./bin/bdrctl
```

## 2. Autenticación y perfiles

### Opción A: Con token de API (`bdt_...`)

Genera un token desde el panel web en **Ajustes → API y CLI** y ejecuta:

```bash
bdrctl login --url https://bdr.ejemplo.local --token bdt_REPLACE_ME
```

### Opción B: Login interactivo (email + contraseña + TOTP)

```bash
bdrctl login --url https://bdr.ejemplo.local --email operador@ejemplo.local
```

`bdrctl` solicita la contraseña sin eco (y el código TOTP si la cuenta lo tiene activo), emite un token personal vinculado a tu usuario (`/api/v1/auth/tokens`) y lo guarda en `~/.config/bdr/config.json` (Windows: `%APPDATA%\bdr\config.json`) con permisos `0600`.

### Múltiples entornos y variables de entorno

```bash
bdrctl --profile prod login --url https://bdr-prod.ejemplo.local --token bdt_REPLACE_ME
bdrctl context list
bdrctl context use prod
bdrctl whoami
bdrctl logout --revoke   # revoca el token en el servidor y limpia el perfil
```

Precedencia de configuración: **flags** (`--url`, `--token`, `--profile`, `--ca-file`, `--insecure`) > **variables de entorno** (`BDR_URL`, `BDR_TOKEN`, `BDR_PROFILE`, `BDR_CA_FILE`, `BDR_INSECURE`) > **perfil activo**.

## 3. Formatos de salida y scripting

Todos los comandos de consulta admiten:

- `-o table` (por defecto): tabla legible en consola.
- `-o wide`: columnas extendidas con IDs completos.
- `-o json` / `-o yaml`: salida estructurada para `jq`, `yq` o scripts.
- `-q` / `--quiet`: imprime únicamente los IDs (uno por línea).

Códigos de salida: `0` éxito · `1` error general o job fallido · `2` error de uso · `3` autenticación/permisos (`401`/`403`) · `4` recurso no encontrado (`404`).

## 4. Comandos principales

```bash
# Estado global del servidor
bdrctl status
bdrctl version

# Equipos (acepta ID, prefijo único o hostname)
bdrctl agents list
bdrctl agents get srv-web01
bdrctl agents backup srv-web01 --watch
bdrctl agents maintenance srv-web01 --minutes 60 --reason "parcheo"
bdrctl agents installer --os linux --arch amd64

# Grupos y planes
bdrctl groups list
bdrctl plans list
bdrctl plans create -f plan.yaml
bdrctl plans assign diario-etc --group linux-prod

# Trabajos y seguimiento SSE en vivo
bdrctl jobs list --state running
bdrctl jobs watch <job-id>
bdrctl jobs cancel <job-id>
bdrctl jobs retry <job-id>

# Puntos de recuperación y restauración de archivos
bdrctl rp list --agent srv-web01
bdrctl rp files <rp-id> --path /etc
bdrctl rp search <rp-id> nginx.conf
bdrctl rp verify <rp-id> --files-percent 10 --watch
bdrctl rp restore-files <rp-id> --agent srv-web01 --dest /tmp/restore --watch

# Alertas, almacenamiento, tokens, auditoría y configuración
bdrctl alerts list --state open
bdrctl alerts ack <alert-id>
bdrctl storage list
bdrctl tokens list --mine
bdrctl audit verify
bdrctl config export > bdr-config.json
```

## 5. Terminal remota interactiva (`shell`)

Abre una PTY interactiva sobre WebSocket hacia cualquier agente conectado (con redimensionado automático de ventana):

```bash
bdrctl shell srv-web01
bdrctl shell srv-win01 --shell powershell
bdrctl terminal sessions
```

## 6. Comando genérico `api` y autocompletado

Para cualquier endpoint REST (incluidos Proxmox, VMware, SQL Server y PostgreSQL):

```bash
bdrctl api GET /api/v1/admin/proxmox/instances
bdrctl api GET /api/v1/admin/vmware/plans
bdrctl api POST /api/v1/admin/sql/discover -d '{"agent_id":"..."}'
```

Autocompletado para tu shell:

```bash
source <(bdrctl completion bash)       # Bash
bdrctl completion zsh > "${fpath[1]}/_bdrctl"  # Zsh
bdrctl completion fish | source        # Fish
bdrctl completion powershell | Out-String | Invoke-Expression  # PowerShell
```
