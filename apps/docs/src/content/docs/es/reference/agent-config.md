---
title: Configuración del agente
description: Cómo se enrola y funciona bdr-agent — ficheros en el equipo, servicio por plataforma, flags verificados, variables de entorno y autorrecuperación.
sidebar:
  order: 2
---

El agente (`bdr-agent`) se instala en cada equipo protegido, fuera de
Docker. El enrolamiento usa un **token de un solo uso** generado desde el
panel (**Add machine** → *Install agent*): el panel construye un one-liner
o un instalador descargable con el token incrustado, el agente genera un
par de claves y una CSR, y el servidor emite su identidad mTLS. Tras
enrolar, el agente publica heartbeat e inventario y aparece en el panel.

## Qué reporta el agente

Mientras está conectado, el agente publica:

- **Heartbeat** — versión, estado, job en curso y métricas básicas (CPU,
  RAM y disco libre por montaje).
- **Inventario** por intervalo — discos, firmware / Secure Boot / TPM,
  estado de BitLocker/LUKS y el resto del perfil de la máquina.
- **Progreso y logs de jobs** mientras corre un backup o una
  restauración.

## Ficheros en el equipo

| Fichero | Para qué sirve |
|---|---|
| `agent.json` | Configuración: URL del servidor, URL de agente, agent ID, API key, intervalo de heartbeat. |
| `agent.key` / `agent.crt` / `ca.crt` | Identidad mTLS: clave privada, certificado de cliente y CA. |
| `agent.log` | Log del agente, escrito por el servicio de Windows y por launchd. |

| Plataforma | Directorio de datos (default) | Directorio de binarios | Servicio |
|---|---|---|---|
| Windows | `C:\ProgramData\BDR` | `C:\Program Files\BDR` | Servicio SCM `bdr-agent`, arranque automático con recuperación automática |
| Linux | `/var/lib/bdr-agent` | `/opt/bdr/bin` | Unidad systemd `bdr-agent.service` |
| macOS | `/Library/Application Support/BDR` | `/opt/bdr/bin` | LaunchDaemon de launchd |

Los instaladores de Linux y macOS aceptan `BDR_DATA_DIR` para cambiar el
directorio de datos. En Windows el log del servicio es
`C:\ProgramData\BDR\agent.log` (`<data-dir>\agent.log`); en macOS launchd
redirige la salida del daemon a `agent.log` dentro del directorio de
datos.

## Comandos y flags

`bdr-agent register` (alias `enroll`) — enrolamiento:

| Flag | Descripción |
|---|---|
| `--server URL` | URL del plano de control (`http://` o `https://`). Obligatorio. |
| `--token TOKEN` | Token de enrolamiento de un solo uso. Obligatorio; también se acepta por `BDR_ENROLL_TOKEN` para que no aparezca en `ps`. |
| `--server-fingerprint sha256:<hex>` | Huella SHA-256 de la CA presentada durante el enrolamiento por HTTPS; se ignora en `http://` plano. |
| `--data-dir DIR` | Directorio de datos del agente (default `./data/agent`; los instaladores pasan la ruta por SO). |
| `--hostname NAME` | Hostname a reportar (por defecto el del sistema). |

`bdr-agent run` — bucle de servicio:

| Flag | Descripción |
|---|---|
| `--data-dir DIR` | Directorio de datos del agente. |
| `--interval DURATION` | Intervalo de heartbeat; por defecto el valor que anuncia el servidor (mínimo 5 s). |
| `--inventory-interval DURATION` | Intervalo de refresco del inventario (default 6 h). |
| `--job-interval DURATION` | Intervalo de sondeo de jobs en lease (default 15 s). |
| `--kopia-binary PATH` | Binario de Kopia que usan los jobs de backup (default `kopia`). |
| `--kopia-config FILE` | Fichero de configuración Kopia (modo antiguo). |
| `--log-level LEVEL` | `debug`, `info`, `warn` o `error` (default `info`). |
| `--once` | Ejecuta un ciclo (heartbeat, inventario y job si lo hay) y sale. |

Subcomandos de mantenimiento y avanzados:

| Comando | Para qué sirve |
|---|---|
| `bdr-agent renew-cert` | Renueva el certificado mTLS bajo demanda (nueva CSR firmada por el servidor). |
| `bdr-agent status` | Imprime la vista del agente que devuelve el plano de control (JSON). |
| `bdr-agent image-fetch` | Restaura un snapshot de staging desde S3 para preparar una escritura bare-metal. |
| `bdr-agent image-write` | Escribe una imagen en un disco (entorno live; exige `--yes`). |
| `bdr-agent rescue` | Asistente interactivo de recuperación bare-metal (ISO de rescate): `--server`, `--code`, `--disk-map`, `--netbird-key`, `--ntp-server`, `--yes`, `--no-verify`, `--insecure-tls`. |
| `bdr-agent version` | Imprime la versión del agente. |

`screenhelper` y `service-restart` son helpers internos que lanza el
propio servicio (sesiones de pantalla en Windows y reinicios de la
auto-actualización); no los ejecutes a mano.

## Variables de entorno

| Variable | Para qué sirve |
|---|---|
| `BDR_FORCE_REENROLL=1` | Salta el guardián anti-duplicados del instalador y enrola como equipo nuevo sin preguntar. |
| `BDR_ENROLL_TOKEN` | Forma alternativa de pasar el token de enrolamiento a `register` (la usan los instaladores). |
| `BDR_DATA_DIR` | Cambia el directorio de datos en los instaladores de Linux/macOS. |
| `BDR_SQL_STAGING` | SQL Server: carpeta de staging para los ficheros `.bak` (default: el `BackupDirectory` de la instancia). |
| `BDR_PG_PASSWORD` | PostgreSQL: contraseña para `pg_dump`/`pg_restore` e inventario. |
| `BDR_PG_STAGING` | PostgreSQL: carpeta de dumps (default: el temporal del agente). |

## Re-enrolamiento y reconexión

:::caution
Los instaladores son de un solo uso y **no re-ejecutables** por defecto:
si el equipo ya tiene un `agent.json`, el instalador pregunta en una
terminal interactiva si olvidar el servidor antiguo y enrolar de nuevo
(lo que borra `agent.json` y la identidad mTLS). Sin terminal aborta para
evitar crear un equipo duplicado. Para crear uno nuevo a propósito, define
`BDR_FORCE_REENROLL=1` y re-ejecuta el instalador.
:::

Para reenlazar un equipo existente que quedó sin conexión sin borrar
nada, usa la acción **Reconnect** de su ficha en el panel: genera un
token que re-enlaza el agente conservando su identidad, grupos, planes e
historial. Es el arreglo típico cuando el endpoint del agente dejó de
resolver (DNS) o el servidor cambió de dirección.

## Autorrecuperación de conexión

El agente además recupera el drift de endpoint por sí solo. Tras **5
heartbeats fallidos consecutivos** contra su endpoint configurado,
reintenta el heartbeat contra su URL de enrolamiento (el puerto principal
del control, donde basta la API key) y adopta la `--agent-url` vigente
que anuncia el servidor, persistiéndola. Una ventana de 5 minutos evita
martillear el fallback. El servidor también puede anunciar una URL de
agente nueva en cualquier heartbeat exitoso — por ejemplo tras pasar de
LAN a NetBird — y el agente cambia automáticamente. Si la recuperación
informa de que el servidor sigue anunciando el mismo endpoint
inalcanzable, revisa el DNS o la `--agent-url` del servidor.

## Kopia en el equipo

El ejecutor cubre backups de ficheros, capturas de imagen completas,
jobs de VM y LXC de Proxmox, jobs de VMware y los jobs de bases de datos
SQL Server / PostgreSQL — todos ellos dirigidos por el plano de control.
Los jobs de backup ejecutan Kopia mediante `--kopia-binary`. En las
instalaciones nativas las unidades de servicio pasan la ruta absoluta
`/opt/bdr/bin/kopia` porque systemd y launchd no incluyen `/opt/bdr/bin`
en el PATH del servicio. El instalador nativo del servidor inicializa el
repositorio Kopia una vez (idempotente) y exporta `BDR_KOPIA_KIND` y
`BDR_KOPIA_REPO_PATH`; en el stack Compose las mismas variables vienen
del `.env`.

:::tip
Con NetBird, el primer «NetBird IP» que imprime
`netbird status --detail` es el del servidor de gestión, no el de tu
máquina. Lee tu identidad propia de `netbird status` (las líneas `FQDN:`
y `NetBird IP:`). Para el `--public-url` del servidor usa tu FQDN
NetBird propio (`<host>.netbird.cloud`): lo resuelve el DNS de la malla
y es estable.
:::

## Actualizaciones

Los agentes se auto-actualizan cuando están inactivos. El canal de
actualización es un manifiesto firmado (Ed25519, clave pública embebida
en el binario) y cada binario descargado se verifica contra su SHA-256
antes de que el servicio reinicie con él. El servidor solo **notifica**
las actualizaciones en el panel; nada se instala en el plano de control
sin tu confirmación.

Cuando el agente esté enrolado, empieza a protegerlo con
[Tu primer backup](/bdr/docs/es/quick-start/first-backup/) y mantén agentes y
servidor al día siguiendo [Actualizaciones](/bdr/docs/es/deployment/upgrades/).
