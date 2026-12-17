---
title: Despliegue en producción
description: El stack de producción de BDR en un solo nodo con Docker Compose — secretos, TLS, PostgreSQL, Kopia, Caddy y copias del plano de control.
sidebar:
  order: 1
---

El despliegue de producción de BDR Self-Hosted es un stack Docker Compose de nodo único definido en `deploy/docker-compose.prod.yml`. Levanta el plano de control sobre una base PostgreSQL durable, el repositorio Kopia que guarda tus copias de ficheros, un Kopia Repository Server opcional que aísla cada agente, el panel bilingüe y Caddy delante para el TLS. Los agentes se instalan en las propias máquinas protegidas, fuera de Docker, y hablan con el plano de control por mTLS.

El alcance actual es **copia de ficheros** con plano de control durable, agentes mTLS, aislamiento por agente, panel y TLS en un solo nodo: no hay alta disponibilidad multi-nodo. Las cargas de imagen/P2V y la réplica 3-2-1 a S3 con Object Lock son fases posteriores del roadmap. Todas las variables y sus valores por defecto están en [Variables de entorno](/bdr/docs/es/reference/environment/); las propiedades de seguridad de las que depende este montaje se explican en [Modelo de seguridad](/bdr/docs/es/deployment/security/). Si solo quieres probar la plataforma en local, [Docker Compose](/bdr/docs/es/quick-start/docker/) es el recorrido corto.

## Topología

| Servicio | Imagen | Para qué sirve | Puertos publicados |
|---|---|---|---|
| `db` | `postgres:16-alpine` | Base de datos del plano de control en el volumen `bdr-db-data`, con healthcheck `pg_isready` | — |
| `control` | Compilado desde `deploy/Dockerfile.server` | `bdr-control`: API REST, panel embebido y listener mTLS de agentes. El estado vive en PostgreSQL (`--store postgres`) y sus datos en `bdr-control-data` (CA interna, repositorio Kopia, claves) | `8443` (agentes) |
| `kopia-init` | `kopia/kopia:0.23.1` | Tarea puntual (perfil `init`): crea el repositorio Kopia en `/data/repo` y `kopia.config`, y cede la propiedad al usuario del control (UID 10001) | — |
| `kopia-server` | `kopia/kopia:0.23.1` | Opcional (perfil `server`): Kopia Repository Server con TLS, que da a cada agente su propio usuario y contraseña | `51515` (agentes) |
| `caddy` | `caddy:2-alpine` | Frontal TLS del panel, la API y las descargas de agentes; lee `./Caddyfile` | `80`, `443` |
| `db-backup` | `postgres:16-alpine` | `pg_dump` diario de la base del plano de control al volumen `bdr-db-backups`, conservando las 14 copias más recientes | — |

El stack declara cinco volúmenes: `bdr-control-data` (CA, repositorio Kopia, claves), `bdr-db-data`, `bdr-db-backups`, `caddy-data` y `caddy-config`. La superficie publicada es Caddy en 80/443 más los listeners de agentes: 8443 y, solo si activas el perfil `server`, 51515. La matriz completa de exposición está en la sección de superficie de red de [Modelo de seguridad](/bdr/docs/es/deployment/security/).

## Requisitos

| Componente | Notas |
|---|---|
| Docker 24+ y Compose v2 | Host Linux con kernel reciente |
| 2 vCPU / 4 GB RAM | Más disco para `/data`, con margen para el repositorio Kopia |
| DNS | Un nombre, `bdr.<dominio>`, apuntando al host: panel, API y descargas de agentes comparten origen |
| Firewall | 80/443 (panel y API) abiertos a la red de gestión; 8443 (mTLS de agentes) abierto a los agentes |

## Preparar el `.env`

Compose lee el `.env` que está **junto al fichero compose** (`deploy/`), no el del directorio de trabajo, y **no ejecuta** nada dentro de él: un `$(openssl …)` escrito a mano en el fichero se queda como texto literal. Parte de la plantilla, genera cada secreto y pega la salida en su clave:

```bash
cd deploy
cp .env.example .env && chmod 600 .env
# Secretos, generados una sola vez (pega cada salida en su clave de .env):
for v in BDR_ADMIN_TOKEN BDR_SECRET_KEY; do echo "$v=$(openssl rand -base64 32)"; done
for v in BDR_KOPIA_PASSWORD BDR_KOPIA_CONTROL_PASSWORD BDR_DB_PASSWORD; do echo "$v=$(openssl rand -hex 32)"; done
${EDITOR:-vi} .env
```

Las variables obligatorias están vacías a propósito en `deploy/.env.example`:

:::caution[Las claves vacías son intencionadas]
Sin valor, Compose aborta con `required variable … is missing a value` y nombra la que falta. Un valor de ejemplo en la plantilla pasaría la validación y arrancaría el stack con un secreto conocido. Mantén `.env` fuera de Git con `chmod 600` y copia los valores a tu gestor de secretos corporativo.
:::

| Variable | Formato | Para qué sirve |
|---|---|---|
| `BDR_ADMIN_TOKEN` | base64, 32 bytes | Token de administración de arranque (el «token del panel»). Queda como token de servicio para automatización; el acceso humano va por sesiones + TOTP |
| `BDR_SECRET_KEY` | base64, 32 bytes | Clave maestra que cifra los secretos (TOTP, webhooks, SMTP, credenciales de repositorio) con AES-256-GCM. Sin ella esos secretos son irrecuperables: cópiala al gestor de secretos de la empresa |
| `BDR_KOPIA_PASSWORD` | hex, 32 bytes | Contraseña del repositorio Kopia del plano de control. `kopia-init` crea el repositorio con ella |
| `BDR_DB_PASSWORD` | hex, 32 bytes | Contraseña de PostgreSQL. Viaja dentro de la URL `postgres://usuario:contraseña@db:5432/bdr`, así que debe ser hexadecimal: una `/` de base64 rompe la URL |
| `BDR_DOMAIN` | texto | Dominio único del panel, la API y las descargas de agentes (Caddy, 80/443) |
| `BDR_PUBLIC_HOST` | texto | Host con el que los agentes alcanzan el listener mTLS (8443): nombre DNS o IP. Compose construye con él `--agent-url https://<host>:8443` y `--agent-tls-names <host>,localhost` |
| `BDR_KOPIA_SERVER_URL` | URL | URL del KRS que se anuncia a los agentes, `https://bdr.<dominio>:51515`. Debe ser alcanzable **desde los agentes**, no solo desde el servidor |
| `BDR_KOPIA_SERVER_FP` | `sha256:<hex>` | Huella TLS del certificado del KRS; solo se conoce tras generarlo (ver Kopia Repository Server) |
| `BDR_ADMIN_EMAIL` | texto | Primer administrador del panel (además del token) |
| `BDR_ADMIN_PASSWORD` | texto | Contraseña de ese primer administrador: larga, 12+ caracteres |

Las opcionales mantienen su valor por defecto de Compose: `BDR_DB_USER=bdr`, `BDR_DB_NAME=bdr`, `BDR_KOPIA_KIND=server` (aislamiento por agente; `filesystem` es el modo de laboratorio con contraseña compartida), `BDR_KOPIA_CONTROL_USER=bdr-control`, `BDR_AGENT_PORT=8443` y `BDR_KOPIA_PORT=51515`. Descoméntalas en `.env` solo para cambiar un valor por defecto; la lista completa y anotada está en `deploy/.env.example`.

:::caution[No regeneres los secretos de un stack ya inicializado]
La base de datos, el repositorio Kopia y los secretos cifrados quedan ligados a los valores con los que se crearon. Cambiar después `BDR_SECRET_KEY` o `BDR_KOPIA_PASSWORD` hace irrecuperables los secretos cifrados y el repositorio. Lo mismo vale para rotar una clave en caliente — consulta [Modelo de seguridad](/bdr/docs/es/deployment/security/).
:::

## Validar y arrancar por primera vez

```bash
docker compose -f docker-compose.prod.yml config -q              # valida las variables sin arrancar nada
docker compose -f docker-compose.prod.yml run --rm kopia-init   # crea el repositorio (una vez)
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml ps
```

`config -q` es la única comprobación local que puedes lanzar sin riesgo antes de que exista el stack: el proyecto se llama `bdr`, así que un `run` o un `up` crearía ya los volúmenes y contenedores reales. Ejecuta `kopia-init` **una sola vez** por stack; es idempotente sobre el repositorio, pero no es una tarea repetible.

Comprueba el resultado:

```bash
curl -k https://bdr.<dominio>/healthz            # {"status":"ok",...}
curl -kL https://bdr.<dominio>/                  # panel (login)
docker compose -f docker-compose.prod.yml logs control | grep migraciones
```

El control aplica las migraciones de PostgreSQL al arrancar y el servicio `db-backup` genera a diario `bdr-AAAAMMDD-HHMM.dump` (retención de 14 copias) dentro del volumen `bdr-db-backups`. Caddy usa su CA interna (`tls internal`), así que el aviso del navegador y `curl -k` son esperados; para dominios públicos reales, quita `tls internal` del `Caddyfile` (ACME / Let's Encrypt) o pon un proxy corporativo delante.

## Opcional: aislamiento por agente con Kopia Repository Server

El stack de producción anuncia por defecto el modo Kopia Repository Server (`BDR_KOPIA_KIND=server`), de modo que cada agente recibe usuario y contraseña propios y solo ve sus propios snapshots. Genera el certificado y la huella del KRS una vez y arranca el perfil `server`:

```bash
docker run --rm -v bdr_bdr-control-data:/data alpine sh -c '
  apk add --no-cache openssl >/dev/null 2>&1
  openssl req -x509 -newkey rsa:2048 -nodes -keyout /data/krs.key -out /data/krs.crt \
    -days 825 -subj "/CN=kopia" -addext "subjectAltName=DNS:kopia-server,IP:127.0.0.1"
  chown -R 10001:10001 /data
  echo "BDR_KOPIA_SERVER_FP=sha256:$(openssl x509 -in /data/krs.crt -outform DER | sha256sum | cut -d" " -f1)"'
docker compose -f docker-compose.prod.yml --profile server up -d kopia-server
# pega BDR_KOPIA_SERVER_FP=<la huella impresa> en .env y después:
docker compose -f docker-compose.prod.yml up -d control
```

El plano de control habla con la API de control del KRS usando `BDR_KOPIA_CONTROL_USER` / `BDR_KOPIA_CONTROL_PASSWORD` para refrescar el catálogo de usuarios tras aprovisionar o rotar. El `BDR_KOPIA_SERVER_URL` anunciado debe resolver y ser alcanzable **desde los agentes**; publica el puerto 51515 solo para la red de agentes. Si prefieres el modo de laboratorio con contraseña compartida, pon `BDR_KOPIA_KIND=filesystem` en `.env`: todos los agentes comparten la contraseña del repositorio y el aislamiento queda desactivado.

## Altas de agentes

Los agentes se instalan en las máquinas protegidas, no en este stack. Genera un token de enrolamiento de un solo uso en el panel (**Agents → Install agent**) o por la API y ejecuta el one-liner del instalador en la máquina destino. Tras el enrolamiento el agente pasa al listener mTLS del control en el puerto 8443 y fija la CA interna del control, así que `BDR_PUBLIC_HOST` debe ser el nombre o la dirección que los agentes alcanzan ahí. El recorrido completo de la primera puesta en marcha está en [Docker Compose](/bdr/docs/es/quick-start/docker/).

## Copia y restauración del plano de control

Dos capas protegen el plano de control:

- `db-backup` escribe a diario un volcado `pg_dump -Fc` en el volumen `bdr-db-backups` (retención de 14).
- `./scripts/backup-control-db.sh` hace ese mismo volcado a demanda (directorio por defecto `./data/db-backups`, 14 copias retenidas) y también lo restaura:

```bash
./scripts/backup-control-db.sh                    # copia la base ahora
./scripts/backup-control-db.sh restore <FICHERO>  # restaura un volcado (para control antes)
```

La restauración sustituye la base completa, así que para `control` primero; el script elimina y recrea `bdr`, ejecuta `pg_restore --no-owner`, te pide confirmar escribiendo `restaurar` y luego recuerda levantar `control` otra vez:

```bash
docker compose -f deploy/docker-compose.prod.yml stop control
./scripts/backup-control-db.sh restore ./data/db-backups/bdr-AAAAMMDD-HHMM.dump
docker compose -f deploy/docker-compose.prod.yml up -d control
```

El documento de estado y la auditoría viajan dentro del volcado. Para importar un `state.json` existente a una base PostgreSQL vacía, añade `--import-state /data/state.json` al `command` de `control` **una sola vez**; la base debe estar vacía.

Un volcado de la base no es una copia completa del plano de control: el volumen `bdr-control-data` guarda la CA interna, `kopia.config` y las claves, y sin él la base no basta. Copia ambos volúmenes fuera del servidor y recuerda que `BDR_SECRET_KEY` se custodia fuera de él (ver [Modelo de seguridad](/bdr/docs/es/deployment/security/)). Restaurar el volcado en una base de prueba y arrancar un control efímero contra ella es un ejercicio semanal recomendado.

## Operación diaria

| Tarea | Dónde / comando |
|---|---|
| Estado | `docker compose -f docker-compose.prod.yml ps` |
| Logs | `docker compose -f docker-compose.prod.yml logs -f control` |
| Copiar la base ahora | `./scripts/backup-control-db.sh` |
| Restaurar la base | Para `control`, ejecuta `./scripts/backup-control-db.sh restore <FICHERO>` y vuelve a arrancar `control` |
| Verificar la cadena de auditoría | Panel **System → SHA-256 audit → Verify SHA-256**, o `GET /api/v1/admin/audit/verify` |
| Agentes offline / trabajos fallidos | Panel **Alerts**; configura webhook o email en **System → Alerts and channels** (con reintentos) |
| Verificar puntos de recuperación | Panel **Restore points → Verify** (nivel 1/2 de Kopia) |
| Exportar la configuración | Panel **System → Configuration backup** |

Antes de exponer el stack a tráfico real de producción, repasa la lista del runbook de origen: `.env` con permisos 600 y fuera de Git, secretos en el gestor corporativo, `BDR_SECRET_KEY` copiada a custodia externa, primer usuario del panel creado y TOTP activado, `BDR_ADMIN_TOKEN` restringido a la automatización que lo necesite, firewall con 80/443 solo desde la red de gestión y 8443 solo desde los agentes, certificados TLS válidos para panel y API, `db-backup` generando volcados con una restauración de prueba hecha, la verificación de auditoría en verde y una copia y restauración de ficheros extremo a extremo por cada sistema operativo crítico.

Cuando quieras pasar a una versión más reciente, consulta [Actualizaciones y canal de releases](/bdr/docs/es/deployment/upgrades/). Para entender qué protege cada credencial y cada clave, lee [Modelo de seguridad](/bdr/docs/es/deployment/security/).
