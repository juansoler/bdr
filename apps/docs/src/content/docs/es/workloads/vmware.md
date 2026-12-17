---
title: "VMware ESXi y vCenter"
description: "Backup de ESXi/vCenter sin nada en el host vía API de vSphere: completo e incremental CBT, cuatro consistencias y restore nuevo, in situ o cruzado."
sidebar:
  order: 5
---

BDR protege las VMs de VMware **sin instalar nada en el host**: todo funciona
por la API de vSphere mediante govmomi — streaming NFC para exportar, API HTTP
del datastore para restaurar. Sin VDDK ni binarios propietarios, y BDR no toca
cadenas de snapshots ajenas.

El backup completo y el incremental por CBT funcionan con la VM encendida o
apagada, con cuatro modos de consistencia declarada. Las restauraciones van a
una VM nueva, intercambian discos in situ de forma atómica o apuntan a otra
instancia vCenter/ESXi (cross-instancia). Los secretos y el mTLS encajan en el
[modelo de seguridad](/bdr/docs/es/deployment/security/) general.

## Instancias y credenciales

- Cada instancia es un endpoint de vSphere `https://<host>/sdk` — un vCenter
  o un ESXi standalone — con usuario/contraseña sellados en el plano de
  control y un **agente vinculado** que debe tener conectividad de red hacia
  ESXi/vCenter.
- Las credenciales nunca viajan en los payloads de job: el agente las pide
  por job activo por el canal mTLS, con caducidad corta.
- TLS: o `verify_tls` con una CA registrada (PEM), o pinning por la **huella
  SHA-1** del certificado del host — los ESXi standalone emiten certificados
  sin IP SANs, así que por IP la huella es la única opción.
- Las capacidades se negocian en el heartbeat: `vmware:v1` (inventario,
  backup completo, restauración) y `vmware:cbt` (incremental). Un agente más
  antiguo no recibe jobs incrementales.

## Modos de consistencia

| Modo | Estado de la VM | Mecánica | Consistencia declarada |
|---|---|---|---|
| `cold` | Apagada | Export directo | `cold_stopped` |
| `snapshot` | Encendida | Snapshot BDR sin quiesce | `crash_consistent` |
| `quiesce` | Encendida | Snapshot BDR con quiescing (VMware Tools) | `filesystem_consistent`; si Tools falla → error, o `crash_consistent` con `on_quiesce_fail=fallback_crash_consistent` |
| `shutdown` | Encendida | Apagado limpio (Tools) → backup → arranque | `cold_shutdown`; si falla, `crash_consistent` con `on_shutdown_fail=poweroff` |

La consistencia **declarada** en el manifiesto siempre refleja la alcanzada —
nunca se presume. Los snapshots temporales de BDR (`bdr-<millis>`) se
eliminan al salir; si el borrado falla quedan registrados como huérfanos en
el resultado del job y en el panel. Los snapshots que no son de BDR nunca se
tocan.

En ESXi standalone `ExportSnapshot` no está soportado: el agente retrocede a
`ExportVm` con el snapshot BDR activo (sirve el estado congelado por el delta
disk); la consistencia declarada no cambia.

## Backup completo

1. Resolución de la VM por MoRef con guardas de identidad (`instance_uuid` /
   `bios_uuid`) para no capturar nunca una VM distinta con el mismo nombre.
2. Habilitación opcional de CBT (`enable_cbt`, idempotente) **antes** del
   snapshot, para que el ChangeId guardado represente el estado capturado.
3. Lease NFC con semáforo por host (`max_concurrent_nfc`, 2 por defecto —
   hostd tiene un límite duro de sesiones NFC).
4. Captura con el motor de imagen común: segmentos de 16 MiB, runs dispersos
   con blobs por run, streams Zero para rangos a cero, SHA-256 por disco y
   manifiesto sellado.
5. Los ChangeIds se leen por disco de la configuración congelada del snapshot
   para sembrar el siguiente incremental.

Los discos no respaldables — RDM en cualquier modo, raw device mappings,
discos independientes — se preservan en el manifiesto con `supported=false` y
su `exclude_reason`. Las restauraciones los recrean como dispositivos vacíos
y el restore in situ conserva los originales. **Nunca se ignoran en
silencio.**

## Incremental CBT

- El manifiesto incremental **cubre cada disco completo**: los segmentos sin
  cambios heredan el stream (y el blob) del padre y los modificados se
  vuelven a capturar. Cualquier punto se restaura por sí solo, sin reconstruir
  la cadena.
- `QueryChangedDiskAreas` se llama con el ChangeId persistido en el manifiesto
  padre y el snapshot BDR activo como referencia; los rangos se alinean a
  frontera de segmento de 16 MiB y se fusionan, de modo que cada segmento
  modificado sustituye segmentos enteros del padre.
- La cadena es explícita (`base`, `parent`, `sequence`), con profundidad
  máxima de 64 y detección de ciclos — también al restaurar.
- Cuando CBT no puede continuar, el job **se degrada a full y lo declara**
  (`backup_type=full` con `cbt_fallback=<motivo>`): CBT no disponible
  (licencia, hardware, snapshots ajenos), snapshot de referencia imposible,
  ChangeIds ausentes, topología de discos cambiada, identidad que no coincide
  o ChangeId reseteado. Los errores de conexión o autenticación abortan el
  job en lugar de degradarlo.

:::note[Costes honestos del CBT]
CBT ahorra subida y espacio ocupado — solo los rangos modificados son blobs
nuevos. **No ahorra lectura de origen**: por NFC el disco se lee entero (no
hay VDDK), y el SHA-256 completo por disco se recalcula en cada punto, así
que la verificación tras el restore sigue siendo byte-exacta.
:::

### Retención de la cadena

- Borrar un punto que sea base o padre de descendientes se rechaza
  (`E_VALIDATION`): primero hay que borrar los incrementales que dependen de
  él. Borrar un incremental solo elimina sus blobs exclusivos; si no se puede
  garantizar, solo se borra el manifiesto (los blobs quedan como huérfanos
  seguros antes que romper otra cadena).
- Con Object Lock `GOVERNANCE` en el destino, la retención física de cada
  blob se fija al subirlo: configura en el destino una retención ≥ a la vida
  de la cadena, o los blobs heredados del full pueden caducar antes que sus
  incrementales (un restore fallaría por blob ausente — nunca corrompe
  datos). La retención consciente de la cadena está en el roadmap. Object
  Lock en sí se describe en
  [Motores de almacenamiento](/bdr/docs/es/recovery/storage-engines/).

## Restauración

| Modo | Qué hace |
|---|---|
| `new` | Verifica la cadena contra el destino, sube cada disco por la API HTTP del datastore (en streaming, sin temporales) y crea la VM con `CreateVM_Task` desde la topología real del manifiesto: controladoras en su orden, unidades, firmware, NICs con sus MACs, discos excluidos como placeholders con el motivo. `verify_after_restore` opcional recalcula el SHA-256 por disco |
| `in_place` | Exige `target_vmid` y `confirm_destructive=true`; la VM destino debe estar sin snapshots y con la misma topología de discos respaldables. Se adjuntan discos nuevos con **una única `ReconfigVM_Task` atómica**; el éxito borra los VMDK viejos, cualquier fallo hace rollback dejando la VM intacta, y arranque opcional al terminar (`start_after_restore`) |
| Cross-instancia | `target_instance_id` designa otra instancia VMware (vCenter o ESXi standalone, independiente del origen). Corre con el **rol `target`**: credenciales separadas entregadas por mTLS para leer del destino de almacenamiento y escribir en el hipervisor destino |

Los manifiestos del namespace `vm/` son autocontenidos, así que los puntos
siguen siendo recuperables incluso sin plano de control (la vía break-glass
en [Bare metal e ISO de rescate](/bdr/docs/es/workloads/bare-metal/)). Las restauraciones
cross-hipervisor (VMware ↔ Proxmox ↔ físico) siempre crean una **VM nueva** —
el operador elige controladora/bus y storage destino; ver
[Proxmox VE y PBS](/bdr/docs/es/workloads/proxmox/). El procedimiento general está en
[Restauración](/bdr/docs/es/recovery/restore/).

## Planes programados y RPO

- Los planes combinan cron + zona horaria con ventana de horario opcional; el
  panel ofrece **run now** y borrado. Los jobs llevan bloqueos
  anti-concurrencia por VM y por agente.
- `rpo_hours` dispara la alerta `rpo_breached` por VM cuando no hay punto
  válido dentro del objetivo, y se auto-resuelve al entrar un punto fresco.
- Un plan incremental encadena con el último punto de la VM **en el mismo
  destino**; la primera ejecución de la cadena debe ser full.

## El panel

La página **VMware** gestiona todo el ciclo: instancias (alta, prueba de
conexión, inventario), VMs con estado, guest, discos y flags de CBT, backups
manuales (full/incremental + consistencia + retención), planes programados,
puntos de restauración con badges de cadena (`full` / `incremental #n`,
consistencia, verificación) y un asistente de restauración — VM nueva o in
situ con confirmación destructiva.

## Límites conocidos

| Límite | Detalle |
|---|---|
| Lectura completa del origen | Cada backup (full e incremental) lee el disco entero por NFC — sin VDDK no hay lectura por rangos |
| Discos RDM / raw | Preservados y reportados, nunca respaldados (también fuera de CBT en algunos modos) |
| vTPM / VMs cifradas | Indicador en el manifiesto; la recuperación exige el KMS original (BitLocker puede pedir su clave de recuperación) |
| ESXi standalone | `ExportSnapshot` degradado (fallback con snapshot activo); `OvfManager` degradado (restore por HTTP del datastore) |
| Object Lock + cadenas | La retención del destino debe ser ≥ la vida de la cadena (ver arriba) |
| Snapshots ajenos | El export sirve el estado aplanado actual; el reconfig para CBT puede bloquearse y el job se degrada a full declarado |

:::caution[El restore in situ es destructivo]
`in_place` desconecta y sustituye los discos de la VM. Exige
`confirm_destructive=true`, una VM sin snapshots y una topología de discos
idéntica — y el intercambio atómico hace rollback ante cualquier fallo, pero
planifica igualmente una ventana de mantenimiento.
:::
