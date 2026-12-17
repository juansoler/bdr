---
title: PostgreSQL
description: Backups lógicos de PostgreSQL con pg_dump custom comprimido, verificación con pg_restore --list y restauración con createdb o --clean.
sidebar:
  order: 3
---

BDR protege las bases de datos PostgreSQL con las **herramientas cliente
oficiales**, ejecutadas por el agente instalado en el servidor de base de
datos: `pg_dump` para las copias, `pg_restore` y `createdb` para la
restauración. Los jobs se orquestan desde el plano de control: dump →
transferencia al destino (S3, SMB o una ruta local, con Object Lock GOVERNANCE
opcional) → catálogo con metadatos de restauración.

Los dumps son **lógicos, por base de datos**, en formato custom y comprimidos.
Cada punto de restauración captura la base tal y como estaba cuando corrió el
dump, así que tu programación de dumps define tu objetivo de punto de
recuperación.

## Requisitos en el servidor

1. **Agente BDR** más el **cliente de PostgreSQL** en el PATH del servicio del
   agente (`pg_dump`, `pg_restore`, `createdb` — el paquete
   `postgresql-client`).
2. **Credenciales de conexión** — nunca viajan por la API; el agente las lee
   de su propio entorno (o de `.pgpass`):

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

3. **Un rol con permisos de lectura**, por ejemplo:

```sql
GRANT pg_read_all_data TO bdr_backup;
```

   Un rol superusuario también funciona, pero resérvalo para el laboratorio.
4. **Carpeta de staging** — los dumps se escriben por defecto en el directorio
   temporal del agente; apunta `BDR_PG_STAGING` a otra ruta si necesitas una
   ubicación o un disco concretos.

## Descubrimiento e inventario

En el panel, elige el agente y **las instancias se descubren automáticamente**:
en Windows el agente enumera los servicios `postgresql-*`; en Linux usa
`pg_lsclusters` y `systemctl`. El inventario registra cada instancia y sus
bases de datos, y cada dump queda catalogado como punto de restauración de esa
base.

## Dumps: formato custom, comprimidos, verificados

| Propiedad | Detalle |
|---|---|
| Formato | `pg_dump --format=custom` |
| Compresión | Aplicada por el agente |
| Verificación | `pg_restore --list` tras cada dump; el resultado queda en el catálogo |
| Programación | Planes cron con retención GFS |

La comprobación con `pg_restore --list` relee el índice de contenidos del dump
tras cada ejecución, así que un dump truncado o corrupto se detecta en el
momento del backup — no en el de la restauración.

## Puntos de restauración, retención y verificación

Cada dump llega al catálogo como punto de restauración de su base de datos,
con su resultado de verificación asociado. La retención sigue la política GFS
de la plataforma, configurable por plan: la copia más reciente siempre se
conserva, y los puntos de restauración pendientes de verificación o fijados
nunca se borran — véase [Retención](/bdr/docs/es/recovery/retention/).

Los dumps corren como planes programados y también puedes lanzar uno bajo
demanda desde el panel — útil antes de una migración o de una actualización
delicada, para tener siempre un punto de restauración anterior al cambio.

## Restaurar una base de datos

Dos modos, según lo que deba ser el destino:

| Modo | Motor | Cuándo usarlo |
|---|---|---|
| Restauración limpia | `createdb` + restore | La base de destino no existe, o debe ser una nueva |
| Sustitución en sitio | `--clean --if-exists` | Recreas una base existente sobre sí misma |

El destino puede ser la misma instancia, otra instancia o directamente **otra
máquina**. Desde el panel: elige la base de datos, el punto de restauración,
el destino y el modo — y confirma. Las restauraciones quedan registradas en el
log de auditoría como cualquier otra operación.

## Qué no cubre hoy

Los dumps lógicos restauran la base **tal y como estaba en el dump**. Las
transacciones confirmadas después del último dump se pierden hasta que corra
el siguiente — programa tus dumps según cuántos datos te puedes permitir
perder.

El **PITR físico** (`pg_basebackup` más archivado de WAL) es un **elemento del
roadmap** (extensión de la fase 2b). Hoy no está disponible: no hay envío
continuo de WAL y, por tanto, no hay PITR segundo a segundo entre dumps. Si lo
necesitas, revisa el estado actual en el repositorio antes de planificar sobre
ello: [github.com/juansoler/bdr](https://github.com/juansoler/bdr).

:::caution[El PITR es roadmap, no una funcionalidad]
No construyas un runbook que asuma recuperación a nivel de segundo para
PostgreSQL. Con dumps lógicos, tu granularidad de recuperación más fina es la
programación de los dumps.
:::

:::tip[Aprieta la programación mientras tanto]
Hasta que llegue el PITR físico, la respuesta práctica a un RPO más estrecho es
un cron más ajustado: dumps más frecuentes de las bases que más cambian, con la
retención GFS manteniendo el historial a raya — véase
[Retención](/bdr/docs/es/recovery/retention/).
:::

Las bases de datos en SQL Server usan su motor nativo propio: véase
[SQL Server](/bdr/docs/es/workloads/sql-server/). Para ficheros y carpetas, véase
[Ficheros Windows y VSS](/bdr/docs/es/workloads/files-vss/). Los procedimientos de restauración,
incluida la validación, están en
[Procedimientos de restauración](/bdr/docs/es/recovery/restore/).
