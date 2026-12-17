---
title: Despliega el servidor con Docker
description: "Levanta el servidor de BDR con Docker Compose: un stack de evaluación rápida o el stack de producción con PostgreSQL, TLS y backup diario de la base de datos."
sidebar:
  order: 1
---

BDR se distribuye como un binario único, `bdr-control`, con el panel web
embebido, y el repositorio incluye dos stacks de Compose: uno ligero de
evaluación y otro de producción con PostgreSQL, TLS y backup diario de la base
de datos. En ambos casos el plano de control, el repositorio Kopia y la
terminación TLS arrancan como una sola unidad que gestionas con comandos
normales de `docker compose`.

Los agentes que protegen tus equipos se instalan siempre fuera de Docker,
directamente en cada equipo: esta página trata solo del servidor. Cuando esté
en marcha, sigue con [Añade un equipo y lanza tu primera copia de
seguridad](/bdr/docs/es/quick-start/first-backup/). Si prefieres una instalación nativa sin
contenedores, mira [Instala el servidor desde el binario](/bdr/docs/es/quick-start/binary-install/).

## Requisitos

- Un host con Docker y Compose.
- Conectividad de red entre el servidor, los agentes y el almacenamiento.

| Puerto | Uso |
|---|---|
| TCP `8080` | Panel web y API REST, servidos por `bdr-control` |
| TCP `8443` | Listener de agentes (mTLS) |
| TCP `51515` | Kopia Repository Server (opcional) |
| TCP `80` / `443` | Caddy: panel, API y descargas de agentes por TLS (stacks de Compose) |

## Camino A — stack de evaluación

El stack de `docker-compose.yml` está pensado para un laboratorio o para ver el
panel por primera vez. Solo exige dos secretos y guarda el estado en un fichero
en lugar de PostgreSQL, así que trátalo como desechable: no lo uses en
producción.

```bash
git clone https://github.com/juansoler/bdr.git && cd bdr/deploy
export BDR_ADMIN_TOKEN="$(openssl rand -base64 32)"
export BDR_KOPIA_PASSWORD="$(openssl rand -base64 24)"
# Optional, recommended: fixed encryption key for secrets
export BDR_SECRET_KEY="$(openssl rand -base64 32)"
# Optional: first panel user (in addition to the admin token)
export BDR_ADMIN_EMAIL="admin@example.test"
export BDR_ADMIN_PASSWORD="a-long-password"

docker compose -f docker-compose.yml run --rm kopia-init   # creates the Kopia repository (once)
docker compose -f docker-compose.yml up --build -d
```

`kopia-init` crea el repositorio de ficheros que usarán las copias, con la
contraseña que acabas de generar. Con el stack en marcha, comprueba que el
plano de control responde y que el repositorio está registrado:

```bash
curl http://127.0.0.1:8080/healthz
curl -H "Authorization: Bearer $BDR_ADMIN_TOKEN" http://127.0.0.1:8080/api/v1/admin/repositories
```

Abre `http://<servidor>:8080`, entra con el token de administración y crea tu
cuenta personal en **Settings → Users** (TOTP opcional).

## Camino B — stack de producción

`docker-compose.prod.yml` es el despliegue de referencia: PostgreSQL para el
estado y la auditoría, Caddy terminando TLS en `80`/`443` para el panel, la API
y las descargas de agentes, el listener mTLS de agentes en `8443` y un backup
diario de la base de datos ya programado. Todo se configura en un fichero
`.env` en el mismo directorio `deploy/`.

### 1 · Crea el fichero .env

```bash
cp .env.example .env && chmod 600 .env
```

Compose lee el `.env` del directorio donde está el fichero compose —no del
directorio de trabajo— y el entorno del shell manda sobre el fichero. Las
variables obligatorias van vacías a propósito: un valor de ejemplo pasaría la
validación y el stack arrancaría con un secreto conocido.

:::tip[El .env no se ejecuta]
Un `$(...)` escrito dentro de `.env` se toma literal. Genera cada secreto fuera
del fichero con los comandos de abajo y pega el resultado.
:::

### 2 · Genera los secretos

```bash
for v in BDR_ADMIN_TOKEN BDR_SECRET_KEY; do echo "$v=$(openssl rand -base64 32)"; done
for v in BDR_KOPIA_PASSWORD BDR_KOPIA_CONTROL_PASSWORD BDR_DB_PASSWORD; do echo "$v=$(openssl rand -hex 32)"; done
```

| Variable | Se genera con | Para qué sirve |
|---|---|---|
| `BDR_ADMIN_TOKEN` | `openssl rand -base64 32` | Credencial de administración de arranque — el «token del panel» con el que entras la primera vez |
| `BDR_SECRET_KEY` | `openssl rand -base64 32` | Clave maestra (AES-256-GCM) que cifra los secretos guardados: TOTP, webhooks, credenciales de repositorio. Sin ella los secretos cifrados son irrecuperables — guarda una copia fuera del servidor |
| `BDR_KOPIA_PASSWORD` | `openssl rand -hex 32` | Contraseña del repositorio Kopia del plano de control; `kopia-init` crea el repositorio con ella |
| `BDR_DB_PASSWORD` | `openssl rand -hex 32` | Contraseña de PostgreSQL. Viaja dentro de la URL de conexión (`postgres://…`), así que no puede contener `/` — solo hex |
| `BDR_DOMAIN` | — | Dominio único para el panel, la API y las descargas de agentes (Caddy, `80`/`443`) |
| `BDR_PUBLIC_HOST` | — | Host con el que los agentes alcanzan el listener mTLS (`8443`): nombre DNS o IP |

:::caution[Los secretos son permanentes]
La base de datos, el repositorio Kopia y todos los secretos cifrados quedan
ligados a estas contraseñas. No las regeneres en un stack ya inicializado y
guarda una copia de `.env` en tu gestor de secretos.
:::

### 3 · Ajustes recomendados y opcionales

| Variable | Para qué sirve |
|---|---|
| `BDR_KOPIA_CONTROL_PASSWORD` | Contraseña de la API de control del Kopia Repository Server (comando hex de arriba) |
| `BDR_KOPIA_SERVER_URL` | URL del Kopia Repository Server. El stack anuncia este modo por defecto (`BDR_KOPIA_KIND=server`) y la URL debe ser alcanzable desde los agentes |
| `BDR_KOPIA_SERVER_FP` | Huella TLS del Kopia Repository Server. Solo se conoce tras generar el certificado — el paso está descrito en el [runbook de producción](https://github.com/juansoler/bdr/blob/main/deploy/PRODUCTION.md) |
| `BDR_ADMIN_EMAIL` / `BDR_ADMIN_PASSWORD` | Primer administrador del panel, además del token de arranque |

Compose aplica valores por defecto a todo lo demás; descomenta entradas de
`.env` solo para cambiarlas:

| Variable | Por defecto | Para qué sirve |
|---|---|---|
| `BDR_DB_USER` | `bdr` | Usuario de PostgreSQL |
| `BDR_DB_NAME` | `bdr` | Base de datos de PostgreSQL |
| `BDR_KOPIA_KIND` | `server` | `server` (aislamiento por agente) o `filesystem` |
| `BDR_KOPIA_CONTROL_USER` | `bdr-control` | Usuario de la API de control del KRS |
| `BDR_AGENT_PORT` | `8443` | Puerto publicado del listener mTLS de agentes |
| `BDR_KOPIA_PORT` | `51515` | Puerto publicado del Kopia Repository Server |

### 4 · Valida y arranca

```bash
docker compose -f docker-compose.prod.yml config -q    # validates the variables without starting anything
docker compose -f docker-compose.prod.yml run --rm kopia-init   # creates the repository, once — idempotent
docker compose -f docker-compose.prod.yml up -d
```

Si falta o queda vacía alguna variable obligatoria, `config -q` falla señalando
la primera que esté mal, sin tocar los contenedores. `kopia-init` crea el
repositorio Kopia con `BDR_KOPIA_PASSWORD` y es idempotente: puedes relanzarlo
sin miedo. `up -d` arranca el stack.

### 5 · Primer acceso

Caddy sirve el panel en tu `BDR_DOMAIN` por TLS (`80`/`443`). Entra con el
token de administración de `.env` y crea después cuentas personales en
**Settings → Users** (TOTP opcional): con ellas trabajarás a diario.

El stack ya programa un backup diario de la base de datos PostgreSQL. Una copia
manual es `pg_dump -Fc bdr`, que se restaura con `pg_restore`; el documento de
estado y la auditoría viajan dentro del dump.

## Siguientes pasos

- [Añade un equipo y lanza tu primera copia de seguridad](/bdr/docs/es/quick-start/first-backup/) — enrola un agente y protege un equipo real.
- [Despliegue en producción](/bdr/docs/es/deployment/production/) — el runbook completo: persistencia, Kopia Repository Server, TLS y endurecimiento.
- [Modelo de seguridad](/bdr/docs/es/deployment/security/) — mTLS, RBAC y custodia de claves.
- [Actualizaciones](/bdr/docs/es/deployment/upgrades/) — cómo funciona el canal de releases firmado.
