---
title: "Proxmox VE y PBS"
description: "Copia y restaura VMs, contenedores LXC y nodos Proxmox VE completos (PVEBundle), restaura sobre un PVE nuevo vacío por capas seguras con remapeo de storages/bridges, o migra directamente PVE → PVE."
sidebar:
  order: 4
---

BDR protege las cargas de Proxmox VE — máquinas virtuales `qemu` y
contenedores LXC — con el agente habitual de BDR instalado **en cada nodo
PVE**. El nodo habla directamente con el destino de copias: el plano de
control solo orquesta los jobs, cataloga los puntos de restauración y dirige
las restauraciones, así que los datos de backup nunca pasan por el servidor.

Dos mecanismos de captura cubren todo lo que corre en el nodo. Los discos de
las máquinas virtuales se leen directamente con `qemu-nbd` con la VM
encendida; los contenedores se archivan con `vzdump` comprimiendo con zstd al
vuelo. Ambos suben datos segmentados y verificados con SHA-256 al destino que
elijas — S3, SMB o ruta local — y los nodos con un datastore de Proxmox Backup
Server pueden orquestarse contra PBS.

## Modos de backup

| Carga | Mecanismo | Notas |
|---|---|---|
| VM qemu | `pvesm path` + conexión `qemu-nbd` en solo lectura, segmentos de 64 MiB con SHA-256 | La VM sigue encendida; la lectura es snapshot-consistente respecto al volumen en ese instante (crash-consistente) |
| Contenedor LXC | `vzdump --stdout --mode snapshot` (retrocede a `stop` si el storage no soporta snapshots), compresión zstd en vuelo | El archivo se sube en streaming; sin fichero de dump local |
| Config del host PVE | `tar.zst` de `/etc/pve`, `/etc/network/interfaces*`, `fstab`, `modprobe.d`, crontabs + `sqlite3 .backup` de `config.db` (`Kind: pve_host`) | Segmentado y verificado con SHA-256; restauración por capas seguras con rollback previo |
| Datastore PBS | El plano de control llama a `vzdump` con un storage PBS; cataloga snapshots y lanza verify/prune/gc | El flujo de datos es nodo → PBS; el plano de control solo orquesta |

### Qué captura el agente de una VM

- La configuración de la VM (`qm config`) se guarda cruda en el manifiesto:
  cores, memoria, BIOS, tipo de máquina, red, discos y sus tamaños.
- Cada disco se resuelve con `pvesm path`, se conecta en solo lectura a
  `/dev/nbdN` y se captura en segmentos de 64 MiB con SHA-256, subiéndolos en
  streaming — sin espacio de staging local.
- Los segmentos enteramente a cero no se suben, y los segmentos cuyo hash ya
  está en el destino no se vuelven a subir (por VM y destino): las copias
  repetidas solo transfieren los segmentos que cambiaron.
- Al terminar se sube `manifest-<id>.json` y el punto de restauración queda
  registrado en el panel.

### Qué cambia en LXC

`vzdump` emite un tar sin comprimir por stdout. El agente lo comprime con
zstd mientras segmenta y sube el archivo con SHA-256 por segmento. La
restauración vuelve a descargar el archivo, verifica cada segmento y repone
el contenedor con `pct restore`.

## Destinos

Los backups de VM y LXC van a cualquiera de los
[motores de almacenamiento](/bdr/docs/es/recovery/storage-engines/) que soporta BDR:

- **S3** — se recomienda Object Lock `GOVERNANCE`, subida multipart con
  reanudación entre días.
- **SMB** (`//servidor/recurso`).
- **Ruta local** en el nodo (montaje NAS, USB…).

Para backups orquestados con PBS el datastore vive en Proxmox Backup Server;
los tokens PBS por rol separan backup, catálogo/restauración y
verify/prune/gc, y se usa live-restore cuando el nodo lo soporta.

## Restauración

Cada backup de VM o contenedor registra un punto de restauración. Hay dos
modos:

### En sitio (`in_place`)

La VM se detiene, cada volumen se reconecta en lectura-escritura por NBD y se
reescriben todos los segmentos **verificando su SHA-256**; después la VM
arranca de nuevo. En LXC, el contenedor se destruye y se repone con la misma
VMID.

:::caution[Destructivo por diseño]
`in_place` sobrescribe los discos del guest. El panel pide confirmación
explícita antes de ejecutarlo.
:::

### Instancia nueva (`new`)

La VM se crea con `qm create` usando la configuración del manifiesto — cores,
memoria, BIOS/máquina, red, `scsihw`, discos del tamaño original en el
storage que elijas, incluidos `efidisk` y estado TPM — y los datos se
escriben en los volúmenes nuevos. El VMID se asigna automáticamente
(`qm nextid`) o el que indiques, y el resultado queda listo para arrancar. En
LXC se crea un contenedor nuevo con el mismo archivo.

En el panel: **Proxmox → Points** en la fila de la VM, elige el punto,
selecciona modo e instancia destino y pulsa **Restore**. El procedimiento
general está en [Restauración](/bdr/docs/es/recovery/restore/).

## Requisitos

- El agente de BDR instalado en el nodo PVE (instalador Linux desde
  **Computers → Add computer**), como servicio systemd ejecutándose como root
  y enrolado con el servidor por mTLS.
- El nodo debe alcanzar tanto el plano de control como el destino de backup
  (S3, SMB o NAS).
- El módulo kernel `nbd` cargado en el nodo:

```bash
modprobe nbd max_part=8
echo nbd >> /etc/modules-load.d/bdr.conf
```

- Volúmenes de tipo archivo o bloque gestionados por PVE (`local-lvm`,
  `local`, NFS…). ZFS también vale: los ZVOL se exponen por NBD.
- Un token de API de PVE para la instancia, con mínimo privilegio y rutas
  restringidas (ver [Despliegue y seguridad](/bdr/docs/es/deployment/security/)).
- Para PBS: un datastore alcanzable desde el nodo y tokens por rol (backup,
  lector para catálogo/restauración, operador para verify/prune/gc).

## Cómo se configura en el panel

1. **Proxmox → Add instance**: URL de PVE y token de API, y prueba la
   conexión. El inventario lista nodos, storages, bridges e invitados — VMs
   y contenedores LXC.
2. Instala el agente en el nodo y selecciónalo en
   **Proxmox → Edit instance → Node agent**.
3. Elige el **destino de backups de VM** en la tarjeta de la instancia.
4. Pulsa **Backup** en cualquier VM o contenedor; el job aparece en **Jobs**
   con progreso por segmento (`disco 0: segmento N`) y el punto queda en
   **Points**.

Los backups manuales se lanzan desde la fila de la VM; los recurrentes usan
el planificador general de planes (cron, ventanas de horario, retención GFS).
Si es tu primera vez con BDR, [Tu primer backup](/bdr/docs/es/quick-start/first-backup/)
recorre agentes y destinos paso a paso.

## P2V: equipos físicos como VMs de Proxmox

Los manifiestos de imagen (`Kind: image`) y los de VM (`Kind: vm`) comparten
formato, así que las herramientas que escriben un backup en un volumen de VM
también despliegan un equipo físico en uno nuevo — y al revés:

- Un equipo capturado en vivo con VSS (Windows) o con snapshots de filesystem
  (Linux) se restaura como VM de Proxmox; la restauración la crea con
  firmware **OVMF o SeaBIOS** y dispositivo **vTPM 2.0** cuando el guest lo
  exige (Windows 11), moviendo `efidisk` y `tpmstate` como copias completas
  junto a los discos de datos.
- Windows arranca primero con SATA + e1000 (drivers de serie, evita
  `0x7B INACCESSIBLE_BOOT_DEVICE`) y después pasa a VirtIO; Linux se crea con
  VirtIO y se ajusta por chroot si hace falta.

El cuadro completo — captura de imagen, la ISO de rescate como fallback
universal y las rutas de restauración — está en
[Bare metal e ISO de rescate](/bdr/docs/es/workloads/bare-metal/).

## Backup completo de PVE, bundles y migración directa PVE → PVE

Además de copias individuales, BDR permite respaldar, restaurar y migrar
directamente un **nodo Proxmox VE completo** — su configuración del host junto
con todas las máquinas o una selección de VMs QEMU y contenedores LXC.

### Backup completo o selectivo de PVE (`PVEBundle`)

En **Proxmox**, usa los checkboxes de la tabla de VMs/LXC (o deja todas
marcadas) y pulsa **Backup PVE…** para generar un `PVEBundle` orquestado de
forma secuencial (`PVEOperation`):

- **Configuración del host (`BACKUP_PVE_HOST`):** captura `/etc/pve`
  (`datacenter.cfg`, `user.cfg`, `domains.cfg`, `tfa.cfg`, `storage.cfg`,
  `firewall/`, `sdn/`, `jobs.cfg`, `nodes/<nodo>/`), secretos de storages
  opcionales (`/etc/pve/priv/storage/*.pw`), ficheros del sistema
  (`/etc/network/interfaces*`, `hosts`, `fstab`, `modprobe.d`, crontabs) y una
  copia consistente de `/var/lib/pve-cluster/config.db` mediante `sqlite3 .backup`.
- **Máquinas seleccionadas:** respalda una a una las VMs QEMU (`BACKUP_VM`) y
  contenedores LXC (`BACKUP_LXC`) elegidos y agrupa todos los puntos en el
  bundle.

### Restauración en un PVE nuevo vacío (por capas y segura)

Sobrescribir `/etc/network/interfaces` o `config.db` a ciegas en un nodo nuevo
con hardware o hostname distinto cortaría la conectividad de gestión. Desde
**Bundles → Restaurar en PVE…**, BDR aplica la configuración en **capas
seguras**:

- **Rollback automático previo:** antes de modificar `/etc/pve` en el destino,
  el agente guarda un respaldo en `/var/backups/bdr-pve-pre-restore-<ts>.tar.zst`.
- **Capas portables seleccionables:** usuarios/ACLs (`user.cfg`, `domains.cfg`,
  `tfa.cfg`), firewall (`cluster.fw`, `nodes/<src>/host.fw` adaptado a
  `nodes/<dst>/host.fw`, y `<vmid>.fw` remapeado si cambia el VMID), ajustes
  del datacenter, SDN y `jobs.cfg`.
- **Merge seguro de storages remotos:** las definiciones `nfs`, `cifs`, `pbs`,
  `iscsi`, `cephfs`/`rbd` (y sus `.pw`) se añaden a `/etc/pve/storage.cfg` solo
  si no existen, sin tocar los storages locales del destino (`local`,
  `local-lvm`, `local-zfs`).
- **Staging de red y sistema:** `/etc/network/interfaces`, `fstab`,
  `corosync.conf` y `config.db` se depositan en
  `/var/backups/bdr-pve-restore/<op-id>/` para revisión manual sin alterar la IP
  de gestión del nodo nuevo.
- **Remapeo de storages, puentes y VMID:** mapea storages origen
  (`DATA1 → local-lvm`) y puentes (`vmbr1 → vmbr0`), elige la política de VMID
  (`preserve_or_auto` por defecto, `preserve_or_fail` o `auto`) y deja las
  máquinas apagadas por defecto (con opción de **Arrancar al terminar** y
  **Desconectar NICs (`link_down`)**).

### Migración directa PVE → PVE

Desde **Proxmox → Migrar PVE…** puedes migrar capas de configuración del host y
una selección de VMs QEMU y contenedores LXC directamente desde un PVE origen a un
PVE destino nuevo vacío sin usar almacenamiento de backup intermedio:

- Transmisión en streaming por el `MigrateRelay` en memoria de `bdr-control` (0
  bytes escritos en disco del servidor) con verificación SHA-256 para host
  config (`MIGRATE_PVE_HOST_SEND`/`RECV`), VMs QEMU (`MIGRATE_PVE_SEND`/`RECV`)
  y contenedores LXC (`MIGRATE_LXC_SEND`/`RECV`).
- Orquestación secuencial paso a paso (`PVEOperation`) creando cada sesión de
  relay bajo demanda, con progreso en vivo, **Cancelar** y **Reintentar
  fallidos**.

:::note[Backups de VM application-consistent]
Las lecturas NBD son crash-consistentes. El quiescing del filesystem del
guest mediante el guest agent de PVE (`fsfreeze`) está en el roadmap y aún no
está disponible; hasta entonces, planifica las cargas con bases de datos en
consecuencia o haz backup de ficheros dentro del guest.
:::
