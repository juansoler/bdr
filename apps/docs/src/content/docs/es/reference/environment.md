---
title: Variables de entorno
description: Todas las variables de entorno del stack de producción de BDR — secretos obligatorios, valores recomendados, opcionales con default y generación segura.
sidebar:
  order: 1
---

El stack de producción (`docker-compose.prod.yml`) se configura con las
variables de entorno declaradas en `deploy/.env`. La plantilla
[`deploy/.env.example`](https://github.com/juansoler/bdr/blob/main/deploy/.env.example)
las recoge todas: cópiala, rellena las claves vacías con secretos recién
generados y valida antes de arrancar nada. La misma plantilla sirve para
el stack de laboratorio (`docker-compose.yml`), que solo exige
`BDR_ADMIN_TOKEN` y `BDR_KOPIA_PASSWORD`.

Las obligatorias se dejan vacías a propósito en la plantilla: Compose
aborta con `required variable … is missing a value` y señala la que
falte. Un valor de ejemplo pasaría la validación y arrancaría el stack
con un secreto conocido.

## Cómo se lee el .env

Compose lee el `.env` que está **junto al fichero compose** (`deploy/`),
no el del directorio de trabajo — y no ejecuta nada dentro de él: un
`$(openssl …)` escrito a mano queda como texto literal. Genera cada valor
con los comandos de abajo y pega la salida en su clave. Las variables de
entorno del shell mandan sobre el fichero `.env`.

```bash
cd deploy
cp .env.example .env && chmod 600 .env
for v in BDR_ADMIN_TOKEN BDR_SECRET_KEY; do echo "$v=$(openssl rand -base64 32)"; done
for v in BDR_KOPIA_PASSWORD BDR_KOPIA_CONTROL_PASSWORD BDR_DB_PASSWORD; do echo "$v=$(openssl rand -hex 32)"; done
${EDITOR:-vi} .env
```

:::caution
`BDR_DB_PASSWORD` debe ser **hexadecimal**: viaja dentro de la URL de
conexión `postgres://usuario:contraseña@db:5432`, y una `/` (que el
base64 puede producir) rompe la URL. Mantén `.env` fuera de Git — el
directorio de la plantilla lo ignora — con `chmod 600`, y copia los
valores a tu gestor de secretos.
:::

:::caution
Nunca regeneres las contraseñas de un stack ya inicializado. La base de
datos, el repositorio Kopia y los secretos cifrados (TOTP, webhooks,
credenciales de repositorio) quedan **ligados** a los valores con los que
se crearon: cambiar `BDR_SECRET_KEY` o `BDR_KOPIA_PASSWORD` después hace
irrecuperables los secretos cifrados y el repositorio.
:::

## Tabla de variables

### Obligatorias

| Variable | Formato | Para qué sirve |
|---|---|---|
| `BDR_ADMIN_TOKEN` | base64 · 32 bytes | Token de administración de arranque (el «token del panel»). Queda como token de servicio para automatización; el acceso humano es por sesiones + TOTP. |
| `BDR_SECRET_KEY` | base64 · 32 bytes | Clave maestra que cifra los secretos (TOTP, webhooks, credenciales de repositorio) con AES-256-GCM. Sin ella los secretos cifrados son irrecuperables: guárdala fuera del servidor. |
| `BDR_KOPIA_PASSWORD` | hex · 32 bytes | Contraseña del repositorio Kopia del plano de control. `kopia-init` crea el repositorio con ella. |
| `BDR_DB_PASSWORD` | hex · 32 bytes | Contraseña de PostgreSQL. Va dentro de la URL de conexión, así que se genera solo en hex. |
| `BDR_DOMAIN` | texto | Dominio único del panel, la API y las descargas de agentes (Caddy, 80/443). |
| `BDR_PUBLIC_HOST` | texto | Host con el que los agentes alcanzan el listener mTLS (8443): nombre DNS o IP. |

### Recomendadas

| Variable | Formato | Para qué sirve |
|---|---|---|
| `BDR_KOPIA_CONTROL_PASSWORD` | hex · 32 bytes | Contraseña de la API de control del Kopia Repository Server (perfil server). |
| `BDR_KOPIA_SERVER_URL` | URL | URL del KRS que se anuncia a los agentes. Debe ser alcanzable **desde los agentes**, no solo desde el servidor. |
| `BDR_KOPIA_SERVER_FP` | `sha256:<hex>` | Huella del certificado TLS del KRS. Solo se conoce tras generar el certificado. |
| `BDR_ADMIN_EMAIL` | texto | Primer administrador del panel (además del token). |
| `BDR_ADMIN_PASSWORD` | texto | Contraseña del primer administrador (12+ caracteres). |

### Opcionales (valores por defecto que ya aplica Compose)

Descomenta solo para cambiar el valor:

| Variable | Default | Para qué sirve |
|---|---|---|
| `BDR_DB_USER` | `bdr` | Usuario de PostgreSQL. |
| `BDR_DB_NAME` | `bdr` | Base de datos de PostgreSQL. |
| `BDR_KOPIA_KIND` | `server` | `server` (aislamiento por agente) o `filesystem` (todos los agentes comparten la contraseña del repositorio). |
| `BDR_KOPIA_CONTROL_USER` | `bdr-control` | Usuario de la API de control del KRS. |
| `BDR_AGENT_PORT` | `8443` | Puerto publicado del listener mTLS de agentes. |
| `BDR_KOPIA_PORT` | `51515` | Puerto publicado del Kopia Repository Server. |

## Qué variables exige cada stack

| Stack | Conjunto obligatorio |
|---|---|
| `docker-compose.yml` (laboratorio) | `BDR_ADMIN_TOKEN`, `BDR_KOPIA_PASSWORD` |
| `docker-compose.prod.yml` (producción) | `BDR_ADMIN_TOKEN`, `BDR_SECRET_KEY`, `BDR_KOPIA_PASSWORD`, `BDR_DB_PASSWORD`, `BDR_DOMAIN`, `BDR_PUBLIC_HOST` |

El conjunto recomendado añade `BDR_KOPIA_CONTROL_PASSWORD`,
`BDR_KOPIA_SERVER_URL`, `BDR_KOPIA_SERVER_FP`, `BDR_ADMIN_EMAIL` y
`BDR_ADMIN_PASSWORD` — el primer usuario del panel y el KRS anunciado a
los agentes.

## Kopia Repository Server (KRS)

El stack de producción anuncia el modo KRS por defecto
(`BDR_KOPIA_KIND=server`): cada agente recibe usuario y contraseña
propios del KRS y solo ve sus propios snapshots. En modo `filesystem`
todos los agentes comparten la contraseña del repositorio — aceptable en
un laboratorio, no en producción.

Fija `BDR_KOPIA_SERVER_URL` en una dirección que los agentes puedan
alcanzar (el runbook de producción usa `https://bdr.<dominio>:51515`) y
rellena `BDR_KOPIA_SERVER_FP` con la huella impresa al generar el
certificado del KRS. Si prefieres el modo compartido de laboratorio, pon
`BDR_KOPIA_KIND=filesystem` en `.env` y no arranques el perfil `server`.

El certificado del KRS y su huella se generan una vez, escribiendo ambos
ficheros en el volumen de datos del control:

```bash
docker run --rm -v bdr_bdr-control-data:/data alpine sh -c '
  apk add --no-cache openssl >/dev/null 2>&1
  openssl req -x509 -newkey rsa:2048 -nodes -keyout /data/krs.key -out /data/krs.crt \
    -days 825 -subj "/CN=kopia" -addext "subjectAltName=DNS:kopia-server,IP:127.0.0.1"
  chown -R 10001:10001 /data
  echo "BDR_KOPIA_SERVER_FP=sha256:$(openssl x509 -in /data/krs.crt -outform DER | sha256sum | cut -d" " -f1)"'
docker compose -f docker-compose.prod.yml --profile server up -d kopia-server
# pega la huella impresa en .env y recrea el control:
docker compose -f docker-compose.prod.yml up -d control
```

## Validación y arranque

```bash
docker compose -f docker-compose.prod.yml config -q              # valida las variables sin arrancar nada
docker compose -f docker-compose.prod.yml run --rm kopia-init   # crea el repositorio Kopia (una vez)
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml ps
```

`config -q` es la única verificación segura desde el directorio de
trabajo: el proyecto se llama `bdr`, así que un `run`/`up` despistado ahí
podría crear los volúmenes reales. Una vez arriba, el servicio
`db-backup` genera dumps diarios `bdr-<fecha>.dump` de la base de datos
PostgreSQL (retención de 14) en el volumen `bdr-db-backups`.

El runbook completo — requisitos, primer usuario con TOTP, checklist de
seguridad y recuperación ante desastres — está en
[Despliegue en producción](/bdr/docs/es/deployment/production/).
