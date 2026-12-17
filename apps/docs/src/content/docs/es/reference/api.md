---
title: API REST
description: API REST del plano de control — ruta base /api/v1, especificación OpenAPI 3.1, autenticación, grupos de endpoints, eventos SSE y SDK Go.
sidebar:
  order: 3
---

El plano de control expone su API REST bajo `/api/v1`, en el mismo origen
que el panel web. Las respuestas son JSON (UTF-8), las fechas van en ISO
8601 UTC y los tamaños en bytes como enteros, nunca strings con unidades.
Los agentes usan un protocolo mTLS aparte en el puerto 8443 (enrolamiento,
heartbeat, lease de jobs) gestionado por el propio binario del agente;
esta página cubre la API que el operador llama directamente — desde
scripts, desde la [CLI bdrctl](/bdr/docs/es/reference/cli/) o mediante el SDK Go.

## Especificación y documentación interactiva

Cada servidor publica su propia especificación:

- `GET /api/v1/openapi.json` — especificación OpenAPI 3.1, en JSON.
- `GET /api/v1/openapi.yaml` — la misma especificación en YAML.

:::note
El visor interactivo es self-hosted por el mismo servidor en
`https://<your-server>/api/docs` — sin CDNs externas, alcanzable dentro
de tu red. Sustituye `<your-server>` por la dirección de tu instancia.
:::

## Autenticación

| Método | Uso |
|---|---|
| Sesión de administración | Email + contraseña (y TOTP si está activo) por `POST /auth/login` y `POST /auth/mfa`. La sesión viaja en la cookie `bdr_session` (HttpOnly, Secure, SameSite=Lax) más `X-CSRF-Token` en mutaciones. Las operaciones destructivas exigen step-up (`POST /auth/step-up`). |
| Token de administración | El `BDR_ADMIN_TOKEN` de arranque como `Authorization: Bearer …` — uso de servicio/automatización. |
| API tokens (`bdt_…`) | Tokens personales creados en **Settings → API & CLI** (o `POST /auth/tokens`, que exige sesión con MFA completada). Acotados al rol del usuario, con revocación en cascada; se revocan con `DELETE /auth/tokens/{id}` (acepta `current` para revocar el token usado en la propia petición). |
| Agentes | Certificado de cliente mTLS en `:8443`; la identidad es el SAN del certificado. El enrolamiento usa un token bearer de un solo uso sobre TLS con pin de la huella del servidor. |

## Convenciones

- La versión va en la ruta; los cambios incompatibles pasarían a
  `/api/v2`.
- Los errores siguen RFC 7807: `type`, `title`, `status`, `detail`,
  `code` y `request_id`.
- Paginación por cursor: `?cursor=<opaque>&limit=50`, respuesta
  `{items, next_cursor}`.
- `X-Request-Id` en todas las peticiones; el servidor lo genera si falta.
- `Idempotency-Key` es obligatorio en los POST que crean jobs o
  recursos. El servidor guarda el hash del cuerpo 24 h: misma clave +
  mismo cuerpo reproduce la respuesta; misma clave + cuerpo distinto
  devuelve `409`.
- Los secretos nunca se devuelven — solo IDs y metadatos.
- Límite de cuerpo: 1 MiB para la API de administración, 8 MiB para los
  chunks de log del agente.

:::caution
Las peticiones que crean jobs o recursos sin `Idempotency-Key` se
rechazan, y reutilizar una clave con un cuerpo distinto falla con
`E_IDEMPOTENCY_CONFLICT`. Genera una clave estable por intento de
operación (por ejemplo un UUID) y consérvala mientras reintentes.
:::

## Ciclo de vida de los jobs

Los jobs de backup y restauración pasan por:

```text
pending → queued → leased → running → succeeded
                                   ↘ failed
                                   ↘ canceled
                                   ↘ expired
```

- Un job `leased` lleva un `lease_id` y un `lease_expires_at`; el agente
  debe enviar heartbeat y progreso antes de que expire; si no, el job
  vuelve a `queued`.
- La cancelación es cooperativa: la petición de cancelación se consulta
  en cada heartbeat y lease.
- `expired` indica que el lease se perdió; se reintenta si quedan
  intentos. Los fallos transitorios se reintentan con
  `POST /admin/jobs/{id}/retry`.
- Las restauraciones pasan por `preflight`, `staging`, `creating_vm`,
  `booting`, `verifying`, `succeeded`, `failed_boot`, `failed` y
  `canceled`.

## Grupos de endpoints

| Grupo | Endpoints representativos | Para qué sirve |
|---|---|---|
| Autenticación | `/auth/login`, `/auth/mfa`, `/auth/step-up`, `/auth/logout`, `/auth/me` | Sesiones, TOTP, re-autenticación step-up |
| Tokens personales | `/auth/tokens` | Gestión self-service de tokens `bdt_…` |
| Equipos | `/admin/agents`, `/admin/agents/{id}`, `/admin/agents/{id}/revoke`, `/admin/enrollment-tokens`, `/admin/agents/{id}/backup` | Inventario, estado, revocación, tokens de enrolamiento, backup bajo demanda |
| Grupos y planes | `/admin/groups`, `/admin/backup-plans`, `/admin/backup-plans/{id}/assignments`, `/admin/agents/{id}/effective-plans` | Asignación de planes a agentes o grupos con overrides |
| Repositorios y almacenamiento | `/admin/repositories`, `/admin/repositories/{id}/test|status|sync`, `/admin/storage-targets` | Repositorios y destinos NAS/S3 |
| Jobs | `/admin/jobs`, `/admin/jobs/{id}`, `/admin/jobs/{id}/events`, `/admin/jobs/{id}/cancel`, `/admin/jobs/{id}/retry` | Ejecución y seguimiento |
| Puntos de recuperación | `/admin/restore-points`, `…/files`, `…/files/content`, `…/verify` | Navegación, descarga por streaming, verificación de recuperabilidad |
| Restauraciones | `/admin/restores/files`, `/admin/restores/proxmox`, `/admin/restores/{id}/approve` | Restauración de ficheros, restauración como VM, aprobación de dos personas |
| Proxmox y PBS | `/admin/proxmox/resources`, `/admin/proxmox/discover`, `/admin/pbs/servers`, `/admin/pbs/datastores`, `/admin/pbs/verify`, `/admin/pbs/prune`, `/admin/pbs/gc` | Recursos del clúster y mantenimiento de PBS |
| Bases de datos | Descubrimiento, backup y restauración de SQL Server y PostgreSQL | Backups nativos ejecutados por el agente en el host de la base de datos |
| VMware | `/admin/vmware/plans` | Planes de protección de ESXi/vCenter |
| Informes | `/admin/reports`, `/admin/reports/schedules` | Informes bajo demanda y programados |
| Alertas | `/admin/alerts`, `/admin/alerts/{id}/ack`, `/admin/alerts/{id}/resolve`, `/admin/alert-rules` | Gestión de alertas y reglas |
| Auditoría | `/admin/audit`, `/admin/audit/export`, `/admin/audit/verify` | Registro de auditoría encadenado y su verificación |
| Configuración y sistema | `/admin/settings`, `/admin/system/health`, `/admin/system/version` | Configuración, salud, versión |
| Contrato de agente | `/agent/enroll`, `/agent/heartbeat`, `/agent/jobs/*`, `/agent/updates/*` | Lo consume el binario del agente por mTLS, no el operador |

## Eventos de job en vivo (SSE)

`GET /admin/jobs/{id}/events` con `Accept: text/event-stream` emite el
job mientras corre, con eventos `progress`, `state`, `log` y `done` y un
keepalive de 15 s. El panel consume este flujo — no la salida de Kopia —
y `bdrctl jobs watch` hace lo mismo desde la terminal.

```text
event: progress
data: {"job_id":"...","percent":20,"bytes_done":...,"message":"segment 5/25"}

event: state
data: {"job_id":"...","state":"running"}

event: log
data: {"level":"info","message":"..."}

event: done
data: {"job_id":"...","state":"succeeded"}
```

## Límites de tasa

| Ámbito | Límite |
|---|---|
| Agente | 120 req/min por certificado |
| Enrolamiento | 5/min por IP, 20/h global |
| Administración | 600 req/min por sesión |
| Keepalive SSE | 15 s |
| Long-poll de jobs | 25 s |
| Cuerpo (admin) | 1 MiB |
| Cuerpo (logs de agente) | 8 MiB |

Las respuestas `429` y `503` incluyen `Retry-After`.

## Códigos de error habituales

| Código | Significado | Reintentable |
|---|---|---|
| `E_AUTH_TOKEN` | Token inválido o caducado | No |
| `E_CERT_EXPIRED` | Certificado del agente caducado | No (renovar) |
| `E_KOPIA_LOCK` | Repositorio bloqueado | Sí |
| `E_KOPIA_QUOTA` | Cuota o espacio agotado | No |
| `E_VSS_CREATE` | No se pudo crear el shadow set | No |
| `E_PVE_AUTH` | Token de Proxmox inválido | No |
| `E_PLAN_CONFLICT` | Asignaciones contradictorias del mismo plan | No |
| `E_GROUP_CYCLE` | Jerarquía de grupos cíclica | No |
| `E_IDEMPOTENCY_CONFLICT` | Misma clave, cuerpo distinto | No |
| `E_RATE_LIMIT` | Límite de peticiones superado | Sí |
| `E_CANCELED` | Cancelado por el usuario | No |

El catálogo completo está definido en el
[contrato de API](https://github.com/juansoler/bdr/blob/main/docs/06-api.md).

## SDK Go

El cliente Go reutilizable vive en
[`packages/bdrclient`](https://github.com/juansoler/bdr/blob/main/packages/bdrclient);
`bdrctl` está construido sobre la misma API, así que todo lo que hace la
CLI puede scriptarse contra el SDK. Para llamadas puntuales, la
[CLI bdrctl](/bdr/docs/es/reference/cli/) expone el comando genérico
`bdrctl api`.
