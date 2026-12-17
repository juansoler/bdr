---
title: "Procedimientos de restauración"
description: "Qué vía usar para restaurar ficheros, imágenes, VMs de Proxmox y VMware, bases de datos y el propio plano de control, incluido el break-glass sin servidor."
sidebar:
  order: 3
---

Una restauración es una operación del producto, no un rescate manual: el panel
ejecuta un preflight, pide confirmación cuando la acción es destructiva,
transmite los datos de vuelta con verificación y registra el resultado en la
auditoría. El procedimiento correcto depende de qué estés recuperando, así que
empieza por la matriz y luego sigue la página de la carga para el detalle paso a
paso.

La regla que vale en todas partes: **nunca restaures sobre producción para
probar un backup**. Las restauraciones de prueba van a una VM temporal, a una
red aislada o a otra instancia, con un nombre y un identificador claramente
distintos.

## La matriz de restauración

| Carga | Dónde empiezas | Modos | Detalle |
|---|---|---|---|
| Ficheros | **Restore points** → explorador de ficheros | Un fichero o carpeta, ruta original o alternativa | [Ficheros Windows y VSS](/bdr/docs/es/workloads/files-vss/) |
| Imagen completa | **Restore points** → **Restore computer** | Bare metal al mismo o nuevo hardware | [Bare metal e ISO de rescate](/bdr/docs/es/workloads/bare-metal/) |
| Imagen → Proxmox | **Restore points** → **Restore computer** | P2V: VM nueva desde una imagen física/VSS | [Proxmox VE y PBS](/bdr/docs/es/workloads/proxmox/) |
| VM / LXC de Proxmox | **Proxmox** → **Points** | `in_place` o `new` | [Proxmox VE y PBS](/bdr/docs/es/workloads/proxmox/) |
| VM de VMware | **VMware** → asistente de restauración | Nueva, in situ con rollback, entre instancias | [VMware ESXi/vCenter](/bdr/docs/es/workloads/vmware/) |
| SQL Server | **SQL Server** → **Restore** | Cadena FULL → DIFF → LOG, PITR con `STOPAT` | [SQL Server](/bdr/docs/es/workloads/sql-server/) |
| PostgreSQL | **PostgreSQL** → **Restore** | Limpia (`createdb`) o reemplazo (`--clean`) | [PostgreSQL](/bdr/docs/es/workloads/postgresql/) |
| Plano de control | Shell del servidor + `pg_dump`/`pg_restore` | Base de datos más volumen de datos | [Actualizaciones](/bdr/docs/es/deployment/upgrades/) |

## Antes de cualquier restauración

- **Elige el punto, no el más reciente por reflejo.** Si el incidente es
  corrupción silenciosa o ransomware, puede que el punto más nuevo ya esté
  comprometido.
- **Lee el preflight.** Comprueba espacio, firmware, TPM, Secure Boot,
  BitLocker, disponibilidad del VMID e integridad de la cadena antes de escribir
  nada.
- **Confirma las acciones destructivas.** Las restauraciones in situ
  sobrescriben los discos del invitado y exigen confirmación explícita.
- **Restaura primero a un destino aislado** cuando el punto sea sospechoso, y
  verifica antes de promoverlo.
- **Conserva el destino fallido para diagnóstico** si el arranque falla; no lo
  borres en caliente.

## Ficheros

1. Abre **Restore points** y elige el punto de ficheros.
2. Navega por el snapshot o escribe la ruta directamente.
3. Selecciona los ficheros o carpetas y elige el destino: la ubicación original
   u otra ruta de la máquina.
4. Confirma; el agente comprueba espacio libre y permisos antes de escribir.
5. En Linux se conservan propietario, permisos, ACLs y atributos extendidos
   siempre que el sistema de ficheros lo permita.

Para un fichero de configuración suelto o un documento borrado es la vía más
rápida. También es el simulacro semanal recomendado: restaura un fichero al azar
y compara su hash.

## Imagen completa y bare metal

Arranca la máquina destino desde `bdr-rescue-amd64.iso` y elige un modo:

- **Asistido**: genera un código de un solo uso
  `BDR-XXXX-XXXX-XXXX` en el panel (**Restore points → Restore computer →
  Generate rescue code**), introduce la URL del servidor y el código en el
  destino, asigna cada disco del backup a un disco físico y confirma escribiendo
  `RESTAURAR`.
- **Break-glass**: sin plano de control — véase más abajo.

El motor transmite cada segmento de 64 MiB directo a su offset (sin espacio
intermedio), escribe las regiones a cero localmente y relee el disco para
comprobar el SHA-256 de cada segmento y del disco completo. Pulsar **ESC**
durante la restauración omite esa relectura en discos muy grandes; las
ejecuciones desatendidas usan `--no-verify` para el mismo efecto y el resumen
final lo indica.

Después de escribir, reubica la cabecera GPT secundaria si el disco nuevo es
mayor, registra una entrada en la NVRAM UEFI apuntando al cargador real dentro
de la ESP restaurada y poda las carpetas excluidas. A continuación:

- Arranca la máquina nueva en el **mismo modo de firmware** que el origen
  (`UEFI` o `BIOS`); el asistente avisa si difieren.
- Cada disco destino debe ser **al menos tan grande** como el original; extiende
  el volumen después con `diskpart`, `growpart` + `resize2fs`/`xfs_growfs`.
- Con BitLocker o LUKS, la captura a nivel de bloque conserva el texto cifrado:
  ten a mano la clave de recuperación.

El detalle completo, incluida la CLI `bdr-agent rescue` y los parámetros PXE,
está en [Bare metal e ISO de rescate](/bdr/docs/es/workloads/bare-metal/).

## P2V a Proxmox

Una imagen física o VSS se convierte en una VM nueva y arrancable. El preflight
valida el esquema del manifiesto, que estén todos los discos y segmentos, el
espacio de staging y destino, un VMID libre, el soporte de `import-from` en el
storage y la combinación de firmware/TPM. También bloquea ante Storage Spaces o
volúmenes dinámicos y ante un VMID que ya pertenezca a una VM de producción.

- **Linux**: la VM se crea con VirtIO (`scsi0`, `net0`); si el initramfs no
  incluye `virtio_pci`, `virtio_blk` o `virtio_scsi`, el primer arranque falla
  con `ALERT! /dev/... does not exist`. Arréglalo desde un chroot con
  `update-initramfs -u -k all`, o arranca con `console=ttyS0` para ver qué pasa.
- **Windows**: la fase A usa SATA + e1000 para evitar `0x7B
  INACCESSIBLE_BOOT_DEVICE`, y después la fase B instala VirtIO y cambia el bus.
  Esa fase es asistida por diseño; un P2V de Windows totalmente desatendido no
  está prometido.
- **Windows 11**: OVMF, `machine=q35`, vTPM 2.0 y Secure Boot si el origen lo
  usaba. Un vTPM nuevo invalida las credenciales Hello/PIN ligadas al antiguo.
- **Reparación de arranque**: si Windows no arranca, arranca desde WinPE y
  ejecuta `bootrec /rebuildbcd` y `bcdboot C:\Windows /s S: /f UEFI`. Si Linux
  no arranca, `grub-install` y `update-grub` desde un chroot.

## VMs y LXC de Proxmox

| Modo | Qué ocurre |
|---|---|
| `in_place` | La VM se detiene, los volúmenes se reconectan en lectura-escritura por NBD y cada segmento se reescribe verificando su SHA-256; después la VM arranca de nuevo. El LXC se destruye y se restaura con el mismo VMID |
| `new` | La VM se crea con `qm create` desde el manifiesto (cores, memoria, BIOS/máquina, red, `scsihw`, discos, `efidisk`, estado TPM) y los datos se escriben en los volúmenes nuevos |

:::caution[La restauración in situ es destructiva por diseño]
`in_place` sobrescribe los discos del invitado. Exige confirmación explícita en
el panel y no tiene otra vuelta atrás que otro punto de restauración. Prefiere
`new` cuando tengas espacio y VMID disponible.
:::

## VMware

- **VM nueva**: verifica la cadena contra el destino, sube los discos por la API
  HTTP del datastore (streaming, sin ficheros temporales) y crea la VM con la
  topología real del manifiesto — controladoras, unidades, firmware y NICs con
  sus MAC. El `verify_after_restore` opcional recalcula el SHA-256 por disco.
- **In situ**: requiere un VMID destino y confirmación destructiva, que el
  destino no tenga snapshots y la misma topología de discos respaldables. Los
  discos nuevos se conectan en un único `ReconfigVM_Task` atómico; si va bien se
  borran los VMDK antiguos y si falla cualquier cosa se hace rollback dejando la
  VM intacta.
- **Entre instancias**: otro vCenter o ESXi independiente, con credenciales
  propias entregadas por mTLS para el rol `target`.

Las restauraciones entre hipervisores siempre crean una VM nueva: el operador
elige controladora, bus y storage destino. Véase
[VMware ESXi/vCenter](/bdr/docs/es/workloads/vmware/).

## SQL Server

El panel calcula la cadena por continuidad de LSN para el punto que elijas y la
ejecuta: el último full `WITH NORECOVERY`, el diferencial y después los backups
de log en orden, terminando con `WITH RECOVERY` y `STOPAT` para recuperación a
un punto en el tiempo. El destino puede ser otra instancia, con `WITH REPLACE`
y `MOVE` para reubicar datos y logs, y la base restaurada puede tener otro
nombre.

`master` es la excepción: restaurarla exige modo monousuario manual y el motor
se niega a hacerlo automáticamente. Usa el runbook de `master` en
[SQL Server](/bdr/docs/es/workloads/sql-server/).

## PostgreSQL

| Modo | Cuándo usarlo |
|---|---|
| Restauración limpia (`createdb` + restore) | La base destino no existe o debe ser nueva |
| Reemplazo in situ (`--clean --if-exists`) | Recreas una base existente sobre sí misma |

El destino puede ser la misma instancia, otra instancia u otra máquina. Recuerda
que un volcado lógico restaura la base **tal como estaba en el volcado**: lo
confirmado después se pierde. El PITR físico con `pg_basebackup` más WAL es un
elemento del roadmap, así que hoy tu granularidad más fina es la programación
del volcado — véase [PostgreSQL](/bdr/docs/es/workloads/postgresql/).

## El propio plano de control

Perder el plano de control no pierde los backups, pero pierde el catálogo que
los hace utilizables. Recupéralo con dos piezas:

1. **La base de datos.** El stack de producción escribe volcados diarios
   `bdr-<fecha>.dump` con retención de 14 mediante el servicio `db-backup`.
   Restaura con el script auxiliar con `control` parado:

   ```bash
   ./scripts/backup-control-db.sh restore bdr-<fecha>.dump
   ```

   A mano es el par estándar:

   ```bash
   pg_dump -Fc bdr > bdr.dump
   pg_restore -d bdr bdr.dump
   ```

2. **El volumen de datos.** `bdr-control-data` contiene el repositorio Kopia, la
   PKI (CA de agentes) y el material de secretos. **Sin él, la base de datos
   sola no basta**: la CA no puede reemitir identidades de agentes y el
   repositorio no se puede abrir.

Con un despliegue de `state.json` en lugar de PostgreSQL, el fichero es la base
de datos; impórtalo una sola vez en una instancia PostgreSQL vacía con
`--import-state` si estás migrando.

Practícalo antes de necesitarlo: restaura el último volcado en una base de
prueba y arranca un plano de control efímero contra ella. El procedimiento y su
variante previa a una actualización están en
[Actualizaciones](/bdr/docs/es/deployment/upgrades/).

## Break-glass sin el plano de control

Cuando tampoco está el servidor, la ISO de rescate funciona por su cuenta:

1. Arranca el destino desde `bdr-rescue-amd64.iso`.
2. Elige **[2] Modo autónomo break-glass**.
3. Selecciona el destino donde están las copias — **S3**, **SMB**
   (`//server/share`) o una **carpeta/USB local** — e introduce las
   credenciales.
4. El asistente escanea los ficheros `manifest-*.json` disponibles, ordenados
   por fecha.
5. Elige la máquina y el punto de restauración, mapea los discos físicos y
   escribe `RESTAURAR`.

Esta vía no necesita panel, ni base de datos, ni KRS, y por eso mismo las
credenciales del destino deben estar disponibles fuera del plano de control.
Guárdalas bajo la misma custodia que la clave del repositorio — véase
[Despliegue y seguridad](/bdr/docs/es/deployment/security/).

## Después de la restauración

- **Verifica** el resultado antes de darlo por bueno: hashes para ficheros,
  uptime y consola para máquinas arrancadas, la cadena calculada para bases de
  datos. Véase [Verificación de recuperabilidad](/bdr/docs/es/recovery/verification/).
- **Registra la evidencia**: qué se restauró, desde qué punto, cuánto tardó y
  qué intervención hizo falta. La auditoría registra la operación; el operador
  registra el contexto.
- **Rota credenciales** si la restauración siguió a un compromiso.
- **Revisa la causa**: una restauración necesaria también es una señal sobre
  exclusiones, retención o monitorización.
