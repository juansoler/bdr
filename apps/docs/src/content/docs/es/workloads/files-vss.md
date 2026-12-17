---
title: Ficheros Windows y VSS
description: Copia a nivel de fichero con Kopia en Windows, Linux y macOS — incremental, con dedup, compresión zstd y cifrado antes de salir de la máquina.
sidebar:
  order: 1
---

El motor de ficheros protege **carpetas y ficheros** en cualquier máquina que
ejecute el agente BDR — Windows, Linux o macOS. Es la herramienta adecuada
cuando necesitas versiones anteriores de rutas concretas: documentos,
configuraciones, código, carpetas compartidas. No es lo mismo que el motor de
imagen completa: no captura discos, el layout de arranque ni las aplicaciones
instaladas, y no está pensado para eso.

Por debajo es **Kopia real**, no un envoltorio sobre un tar. Cada ejecución
produce un snapshot incremental de las rutas seleccionadas: solo se leen y
suben los bloques que cambiaron desde el snapshot anterior, los bloques
idénticos se guardan una sola vez en el repositorio (dedup por contenido), los
datos se comprimen con zstd y se **cifran en el cliente antes de salir de la
máquina**. El servidor almacena texto cifrado: puede trasladar tus bytes, pero
no puede leerlos.

## Qué cubre un plan de ficheros

Un plan de ficheros se asocia a un **equipo o a un grupo** de equipos y define
qué rutas proteger. Cada ejecución captura el estado de esas rutas en ese
momento y registra un nuevo punto de restauración en el catálogo, donde
puedes navegarlo y restaurar desde él.

Los planes admiten programación cron, ventanas de programación y retención
GFS, además de ejecuciones bajo demanda (**Backup now**) desde la ficha del
equipo en el panel. Como los planes pueden apuntar a grupos con jerarquía, un
único plan protege una capa entera — por ejemplo, todos los servidores web de
una delegación — sin crearlo equipo a equipo.

Los equipos nuevos se dan de alta desde **Computers → Add computer**: el
instalador generado enrola el agente por mTLS con un token de un solo uso y la
máquina queda disponible de inmediato para planes de ficheros.

## El motor: incremental, dedup, compresión, cifrado

| Propiedad | Qué significa para ti |
|---|---|
| Incremental | Tras la primera ejecución, solo viajan al repositorio los bloques cambiados |
| Dedup por contenido | Los bloques idénticos se guardan una vez: los datos repetidos no cuestan nada extra |
| Compresión zstd | El agente comprime los datos antes de subirlos |
| Cifrado en cliente | Los datos se cifran antes de salir de la máquina; el servidor nunca los ve en claro |

El repositorio puede vivir en S3 (con Object Lock GOVERNANCE opcional), en un
compartido SMB, en una ruta local o en un Kopia Repository Server.

## Consistencia

Una copia de ficheros lee ficheros con la máquina en marcha, así que BDR
primero congela una vista consistente:

| Plataforma | Mecanismo | Efecto |
|---|---|---|
| Windows | Instantánea VSS | Los ficheros abiertos se leen desde una vista de un punto en el tiempo: un fichero en plena escritura se captura de forma consistente |
| Linux con LVM | Snapshot LVM (thin o clásico) | Vista congelada del volumen; requiere espacio libre en el VG |
| Linux con Btrfs | Snapshot de subvolumen de solo lectura | Vista congelada del subvolumen |
| Linux con ZFS | Snapshot de dataset | Vista congelada del dataset |
| Linux ext4/XFS sin LVM | `fsfreeze` breve + lectura directa | Captura crash-consistent, etiquetada como tal |

En Linux el agente reporta el sistema de ficheros y el layout de volúmenes en
su inventario y elige el mejor mecanismo disponible para cada máquina.

## Exclusiones

Cada plan puede excluir rutas que no tiene sentido proteger. Ejemplos
habituales documentados por plataforma:

| Plataforma | Exclusiones típicas |
|---|---|
| Windows | `C:\Windows\Temp`, `pagefile.sys` |
| Linux | `/proc`, `/sys`, `/dev`, `/tmp`, `/run`, cachés, `/var/lib/docker/overlay2` (según el plan) |

:::tip[Repasa las exclusiones antes de la primera copia]
Carpetas temporales, cachés y ficheros de paginación hinchan el repositorio
sin aportar recuperabilidad. Revisa las exclusiones del plan al dar de alta la
máquina, no después del primer mes de retención.
:::

## Ejecuciones largas, interrupciones y rendimiento

El agente lanza las copias con prioridad de proceso y de E/S baja, para que un
plan de ficheros no pegue con la carga de la máquina. Las ejecuciones largas
escriben checkpoints periódicos: si la copia se interrumpe — un reinicio, un
corte de red — se reanuda desde el último checkpoint en lugar de empezar de
cero, y la deduplicación evita subir dos veces lo mismo.

Si la máquina pierde conexión con el servidor, los jobs en curso siguen
ejecutándose (el repositorio suele estar accesible por la LAN) y los
resultados se encolan localmente y se reintentan con backoff hasta que vuelve
la conexión.

## Restaurar ficheros

Los puntos de restauración de planes de ficheros se abren en el **file
browser** del panel: navega por el contenido del snapshot, selecciona ficheros
o carpetas y restáuralos en la ubicación original o en una ruta alternativa de
la máquina. El agente comprueba espacio y permisos antes de escribir nada y,
en Linux, conserva propietario, permisos, ACLs y atributos extendidos siempre
que es posible.

Desde la CLI puedes navegar por un punto de restauración sin el panel:

```bash
bdrctl rp files <rp-id> --path /etc
```

Los procedimientos completos de restauración, incluida la validación, están
en [Procedimientos de restauración](/bdr/docs/es/recovery/restore/). Para demostrar
que los puntos de restauración son recuperables de verdad, véase
[Verificación](/bdr/docs/es/recovery/verification/).

## Límites: cuando los ficheros no bastan

- **Una copia de ficheros no es una copia de servidor.** No captura el sistema
  operativo, el layout de arranque, los drivers ni las aplicaciones instaladas.
  Para recuperar una máquina Windows o Linux completa — o convertir un
  servidor físico en VM — usa el motor de imagen completa: véase
  [Bare metal e imagen completa](/bdr/docs/es/workloads/bare-metal/).
- **Los ficheros en caliente de las bases de datos no van aquí.** Copiar
  `.mdf`/`.ldf` o los ficheros de datos de PostgreSQL con el motor en marcha
  produce copias inconsistentes que no permiten restaurar una base concreta ni
  un punto en el tiempo. Protege las bases de datos con sus motores nativos:
  [SQL Server](/bdr/docs/es/workloads/sql-server/) y [PostgreSQL](/bdr/docs/es/workloads/postgresql/).
- La retención es GFS, configurable por plan: la copia más reciente siempre se
  conserva, y los puntos de restauración pendientes de verificación o fijados
  nunca se borran. Los detalles están en
  [Retención](/bdr/docs/es/recovery/retention/).

:::caution[No apuntes un plan de ficheros a directorios de bases de datos en marcha]
Usa los motores dedicados de bases de datos. Generan copias consistentes y
verificables, con los metadatos necesarios para restaurar una base concreta o
un punto en el tiempo exacto; una copia a nivel de fichero de una base en
marcha no consigue nada de eso.
:::
