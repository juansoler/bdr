# Proveedor VMware (ESXi/vCenter) — fases 6-10 y restauración cross-hipervisor

> Estado: implementado en la rama `feat/vmware-provider`. Este documento
> describe el comportamiento REAL del código (no el deseado). Referencias
> cruzadas: `docs/10-motor-imagen-manifiestos.md` (manifiesto v2),
> `docs/15-almacenamiento-retencion.md` (destinos), `docs/17-operacion-runbooks.md`.

## 1. Alcance

| Función | Estado | Vía |
|---|---|---|
| Inventario (DCs, clústeres, hosts, VMs, datastores, redes) | ✅ | PropertyCollector (govmomi) |
| Backup completo de VM (encendida y apagada) | ✅ | NFC `ExportVm` / `ExportSnapshot` + motor de imagen común |
| Backup incremental (CBT) | ✅ | `QueryChangedDiskAreas` + herencia de blobs del padre |
| Restore en VM nueva | ✅ | Datastore HTTP API + `CreateVM_Task` con topología real |
| Restore in situ (in_place) | ✅ | Swap atómico de discos con rollback |
| Restore cross-instancia (cross-vCenter/ESXi) | ✅ | Rol `target` con credenciales separadas por mTLS |
| Quiescing (VMware Tools) | ✅ | Snapshot con quiesce |
| Snapshots BDR temporales con limpieza garantizada | ✅ | `bdr-*` + purga de huérfanos |
| RDM / discos raw | ⚠️ preservados, **no respaldados** | van en el manifiesto con `exclude_reason` |
| vTPM / VM cifrada | ⚠️ indicador en el manifiesto | requiere **vCenter + Key Provider** en destino (no posible en ESXi standalone); el estado criptográfico no se recupera sin el KMS original |
| Break-Glass sin plano de control | ✅ (descubrimiento) | `DiscoverStorageManifests` incluye el namespace `vm/` |

El proveedor se apoya en **govmomi** (SDK vSphere puro, sin VDDK): no se
instala software en ESXi ni se toca la cadena de snapshots ajena.

## 2. Instancias y capacidades

- Cada instancia (`store.VMwareInstance`) es un endpoint `https://<host>/sdk`
  con usuario/contraseña sellados (`secrets.Box`) y un **agente vinculado**
  que debe tener conectividad de red hacia ESXi/vCenter.
- Las credenciales nunca viajan en los payloads de job: el agente las pide
  vinculadas al job activo por `GET /agent/jobs/{id}/vmware-credentials`
  (canal mTLS, caducidad corta).
- Negociación de capacidades en el heartbeat:
  - `vmware:v1` → inventario, backup completo, restore.
  - `vmware:cbt` → backup incremental CBT (fase 8). Un agente antiguo no
    recibe jobs incrementales.
- TLS: o bien `verify_tls` con CA PEM registrada, o pinning por **huella
  SHA-1** del certificado del host (los ESXi standalone emiten certificados
  sin IP SANs; por IP solo cabe verificar por huella).

## 3. Consistencia (fase 5)

| `consistency_mode` | VM | Mecánica | Consistencia real |
|---|---|---|---|
| `cold` | apagada | export directo | `cold_stopped` |
| `snapshot` | encendida | snapshot BDR sin quiesce | `crash_consistent` |
| `quiesce` | encendida | snapshot BDR con quiescing | `filesystem_consistent` (si Tools; si falla → error, o `crash_consistent` con `on_quiesce_fail=fallback_crash_consistent`) |
| `shutdown` | encendida | apagado limpio (Tools) → backup → arranque | `cold_shutdown` (o `crash_consistent` con `on_shutdown_fail=poweroff`) |

La consistencia **declarada** en el manifiesto siempre refleja la alcanzada:
nunca se presume. Los snapshots BDR (`bdr-<millis>`) se eliminan en un
`defer` con timeout propio; si el borrado falla quedan registrados como
huérfanos en el resultado y el servidor los lista en el panel. BDR no toca
snapshots que no son suyos.

En ESXi standalone `ExportSnapshot` no está soportado: el agente hace
fallback a `ExportVm` **con el snapshot BDR activo** (sirve el estado
congelado por el delta disk); la consistencia declarada no cambia.

## 4. Backup completo (fases 4-5)

1. Resolución de la VM por MoRef + guardas de identidad (`instance_uuid` /
   `bios_uuid`) para no capturar una VM distinta con el mismo nombre.
2. Habilitación opcional de CBT (`enable_cbt`, idempotente) ANTES del
   snapshot: el ChangeId que se guarde debe representar el estado capturado.
3. Apertura del lease NFC (semáforo por host: `max_concurrent_nfc`, 2 por
   defecto — hostd tiene un límite duro de sesiones NFC).
4. Captura con el motor de imagen común: segmentos de 16 MiB, runs dispersos
   con blobs por run, streams Zero para ceros, SHA-256 lineal por disco y
   sello del manifiesto v2 (`tooling.manifest_sha256`).
5. Lectura de ChangeIds por disco (de la config congelada del snapshot BDR)
   para dejar la base del siguiente incremental.

Los discos **no respaldables** (RDM en cualquier modo, raw device mapping,
discos independientes) se preservan en `vmware.disks` con
`supported=false` + `exclude_reason`: el restore los recrea como dispositivos
vacíos y los conserva si el restore es in situ. **No se ignoran en silencio.**

## 5. Backup incremental CBT (fase 8)

### Modelo de datos

- El manifiesto del incremental **cubre cada disco completo** con `streams`:
  los segmentos no modificados **heredan el stream (y el blob) del padre** y
  los modificados se re-capturan. `VerifyStructure` y el restore de cualquier
  punto funcionan por punto, sin reconstruir la cadena.
- `changed_ranges` documenta los rangos nuevos (con su blob; los rangos a
  cero van sin blob y con stream Zero en el mismo offset, exigido por
  `validateV2`).
- `chain` declara `base_manifest_id/key`, `parent_manifest_id/key` y
  `sequence` (1, 2…). La profundidad está limitada a 64 y se detectan ciclos
  (`checkIncrementalChain`, también en restore).

### Consulta CBT

- Se llama a `QueryChangedDiskAreas` con el **ChangeId persistido en el
  manifiesto padre** (vía `methods.QueryChangedDiskAreas`, sin exigir un
  snapshot base vivo) y el snapshot BDR activo como punto de referencia.
- Los rangos se **alinean a frontera de segmento** (16 MiB) y se fusionan:
  así cada segmento modificado sustituye segmentos enteros del padre y la
  cobertura es verificable.
- El ChangeId del nuevo punto se lee del snapshot BDR activo
  (`config.hardware` del snapshot). Con VM apagada, si la config no expone
  ChangeIds, se crea un snapshot temporal solo para leerlos (se elimina a
  continuación).

### Degradaciones (nunca silenciosas)

Un incremental se degrada a **full declarándolo** en el resultado
(`backup_type=full` + `cbt_fallback=<motivo>`) cuando:

- el host no permite habilitar CBT (licencia, hardware antiguo, VM con
  snapshots ajenos que lo bloquean),
- no se puede crear el snapshot de referencia,
- el padre no tiene ChangeIds, la topología de discos cambió (device keys o
  tamaños), la identidad de la VM no coincide, o
- el host resetea el ChangeId del padre (consolidación, power cycle…).

Los errores de conexión/autenticación **abortan** el job (reintentar tiene
sentido); un fallo CBT degradado no. El resultado del job y el panel muestran
siempre `cbt` (bool) y `cbt_fallback` (motivo).

### Costes honestos

- **Ahorro**: subida al destino y espacio ocupado (solo los rangos
  modificados son blobs nuevos).
- **No hay ahorro de lectura de origen**: por NFC el disco se lee entero
  (no hay VDDK). El SHA-256 lineal completo del disco se recalcula en cada
  punto, así que la verificación post-restore sigue siendo byte-exacta.

### Retención y protección de cadena

- Borrar un punto que es **base o padre** de descendientes se rechaza con
  `E_VALIDATION` (`DELETE /admin/restore-points/{id}`): primero hay que borrar
  los incrementales que dependen de él. Al borrar un incremental solo se
  borran sus blobs exclusivos (los de `changed_ranges` no referenciados por
  otros puntos del mismo destino); si no se puede garantizar, se borra solo
  el manifiesto (los blobs quedan como huérfanos seguros antes que romper
  otra cadena).
- Con Object Lock GOVERNANCE en el destino, la retención física de cada blob
  es la del momento de su subida: **el destino debe tener retención ≥ a la
  de la cadena** o los heredados del full pueden caducar antes que sus
  incrementales (en ese caso el restore fallará con el blob ausente, nunca
  corromperá datos). Documentado como limitación operativa; la retención de
  cadena completa se planifica para la fase 11.

## 6. Restauración (fases 6-7)

> **Requisito de vTPM en VMware:** restaurar un backup con TPM o migrar una máquina con TPM hacia VMware (desde Proxmox, físico/VSS u otro vSphere) **exige vCenter Server con un Key Provider configurado** (Native Key Provider o KMS externo) y firmware EFI. **No es posible** hacerlo directamente contra un host **ESXi standalone**.

### VM nueva (`mode=new`, prioritario para DR)

1. Descarga del manifiesto y **verificación de la cadena** (padres hasta la
   base) contra el destino.
2. Subida de cada disco por la **Datastore HTTP API** (descriptor VMFS +
   `*.flat.vmdk` en streaming desde los blobs, sin ficheros temporales en el
   agente). La cadena incremental se reconstruye combinando blobs heredados
   y rangos nuevos — el punto es autocontenido por sus `streams`.
3. `CreateVM_Task` con la topología REAL del manifiesto (controladoras en su
   orden, unidades, firmware, NICS con sus MACs, discos no respaldados como
   placeholders con motivo).
4. Verificación opcional (`verify_after_restore`): SHA-256 por disco.

`ImportVApp`/OvfManager no se usan: el OvfManager de ESXi standalone está
degradado y el ImportVApp de VMs encendidas no existe.

### In situ (`mode=in_place`, destructivo controlado)

- Requiere `target_vmid` y `confirm_destructive=true`; la VM destino debe
  estar **sin snapshots** y con la misma topología de discos respaldables.
- Discos nuevos `bdr-restore-<manifest[:13]>-diskN` en el datastore/directorio
  original + **una única `ReconfigVM_Task`** (detach de los discos capturados
  en `VMLayout` + attach de los restaurados con la misma controladora/unidad).
- Éxito → se borran los VMDK viejos. Fallo → la reconfiguración es atómica
  (la VM conserva sus discos) y se limpian los ficheros nuevos. Rollback
  verificado en el lab.
- Al terminar puede arrancarse (`start_after_restore`, por defecto sí).

### Cross-instancia (cross-vCenter/ESXi)

`target_instance_id` designa una instancia VMware distinta (con su agente y
credenciales entregadas por rol `target`). Origen y destino pueden ser
vCenter o ESXi standalone independientes. El plano de control valida que la
instancia destino exista y tenga agente; el agente usa credenciales separadas
para leer del destino de almacenamiento y escribir en el hipervisor destino.

## 7. Break-Glass (sin plano de control)

Los destinos conservan manifiestos autocontenidos y blobs. Sin servidor:

1. **Descubrir**: `DiscoverStorageManifests` (la ISO de rescate y el agente la
   usan) lista los manifiestos de los namespaces `image/` **y `vm/`** del
   destino, ordenados por fecha, incluidos los manifiestos v2 VMware y sus
   cadenas.
2. **Identificar el punto**: cada manifiesto trae VM, fecha, `backup_type`,
   `chain` y sello SHA-256. Un incremental necesita su base y padres **en el
   mismo destino** (`parent_manifest_key`).
3. **Restaurar**: con un plano de control de reemplazo apuntando al mismo
   destino, `POST /admin/vmware/instances/{id}/restore` con `manifest_key`
   explícito (la UI del panel permite elegir el punto). Alternativamente la
   ruta bare-metal de la ISO puede volcar los discos capturados a dispositivos
   físicos (P2V): los streams cubren el disco completo.
4. **Verificar**: los sellos (`tooling.manifest_sha256`) permiten comprobar
   integridad fuera del servidor; el SHA-256 por disco permite verificación
   byte-exacta tras el restore.

## 8. Seguridad

- Contraseñas selladas con `secrets.Box`; jamás en payloads, manifiestos ni
  logs (las URLs se sanitizan: `SanitizeURL` elimina el userinfo).
- Errores clasificados por código (`E_VMWARE_*` en `apps/agent/internal/jobs/
  vmware/errors.go`): `ManagedObjectNotFound` → `E_VMWARE_VM_NOT_FOUND`
  (un moref borrado no es un problema de conexión), `InvalidLogin` →
  `E_VMWARE_AUTH`, `RestrictedVersion` → `E_VMWARE_LICENSE_RESTRICTED`.
- Auditoría de todas las operaciones del panel (`vmware.instance.*`,
  `vmware.plan.*`).

## 9. Planes programados y RPO (fase 9)

- `POST/GET /api/v1/admin/vmware/plans`, `PUT/DELETE/POST …/plans/{id}` (run
  now). Modelo plano como SQL: cron + timezone + ventana opcional.
- El programador crea el job `BACKUP_VMWARE` cuando el plan vence (con
  bloqueo anti-concurrencia por VM y por agente) y avanza `NextRunAt`.
- `rpo_hours`: alerta `rpo_breached` por VM cuando no hay punto válido dentro
  del objetivo (auto-resolución al entrar un punto fresco).
- Un plan incremental encadena con el último punto de la VM en el MISMO
  destino; la primera ejecución de la cadena debe ser full.

## 10. Panel (fase 9)

Página **VMware** (`/vmware`): instancias (alta, prueba de conexión,
inventario), VMs con estado/invitado/discos/CBT, backup manual
(full/incremental + consistencia + retención), planes programados (run now,
borrar), puntos de restauración VMware con badges de cadena
(`full`/`incremental #n`, consistencia, verificación) y asistente de
restauración (nueva VM o in situ con confirmación destructiva).

## 11. Limitaciones conocidas (documentadas, no ocultas)

1. **Lectura completa del origen** en cada backup (full e incremental): sin
   VDDK no hay lectura por rangos vía NFC.
2. **RDM/raw**: preservados pero no respaldados (CBT tampoco los soporta en
   algunos modos); excluidos con motivo.
3. **vTPM/VMs cifradas**: indicador en el manifiesto. Adjuntar un vTPM al restaurar o migrar hacia VMware **exige vCenter Server con un Key Provider configurado** (no es posible directamente contra ESXi standalone, ni restaurando un backup ni migrando desde Proxmox). Además, el estado criptográfico no se recupera sin el KMS original (BitLocker puede pedir la clave de recuperación).
4. **ESXi standalone**: `ExportSnapshot` degradado (fallback con snapshot
   activo); `OvfManager` degradado (restore por datastore HTTP); **no soporta vTPM** (ni en restore de backup con TPM ni en migración directa Proxmox → ESXi con TPM).
5. **vcsim**: no implementa `ExportVm` real ni `QueryChangedDiskAreas`; los
   tests unitarios cubren clasificación y gestión, el E2E real es el lab.
6. **Object Lock + cadenas**: ver §5 (retención ≥ cadena).
7. **Snapshots ajenos**: con snapshots previos, el export sirve el estado
   aplanado actual; el reconfig para CBT puede estar bloqueado por el host
   (degradación declarada a full).

## 12. Validación

- Unitarios: `vmware_backup_test.go`, `vmware_incremental_test.go` (captura
  incremental real sobre destino en memoria: herencia de blobs, cobertura y
  reconstrucción byte a byte), `cbt_sim_test.go` (vcsim: EnsureCBT,
  clasificación), `errors_test.go`, `vmware_restore*` (layout/swap/rollback),
  planos de control (`vmware_incremental_test.go`, `vmware_plans_test.go`).
- Lab (opt-in, credenciales por entorno, nunca en el repo):
  `vmware/lab_test.go`, `vmware/lab_snapshot_test.go`,
  `jobs/vmware_lab_incremental_test.go` (`TestLabVMwareIncrementalBackup`:
  full con ChangeIds → incremental encadenado o degradación declarada).

## 13. Licencias y marcas

- El proveedor usa **govmomi** (github.com/vmware/govmomi, Apache-2.0): sin
  VDDK ni binarios propietarios de VMware, así que no hay restricciones de
  redistribución del SDK (la licencia Apache-2.0 permite uso, modificación y
  redistribución con conservación de avisos; su §6 no concede derechos de
  marca). Atribución en `THIRD_PARTY_NOTICES.md` y `NOTICE`, verificada en CI
  por `scripts/check-third-party-notices.sh`.
- **Uso de los nombres «VMware», «ESXi», «vSphere» y «vCenter»**: únicamente
  de forma **descriptiva** (uso nominal) para indicar compatibilidad e
  interoperabilidad — es la práctica estándar del sector de backup (Veeam,
  Nakivo, Restic, etc.). Reglas del proyecto:
  1. Nunca usar los nombres como parte del nombre del producto, dominio o
     repositorio (es «BDR», no «BDR-VMware»).
  2. Nunca usar logos ni materiales de marca de VMware/Broadcom.
  3. Nunca insinuar afiliación, patrocinio o certificación («VMware Ready»
     exige programa oficial); si un día se requiere el símbolo ®/™, va al
     pie, no al titular.
  4. No copiar textos de marketing de VMware; descripciones propias.
- Con ese uso descriptivo el riesgo legal es bajo: la marca se agota en
  identificar el producto de su titular, no en impedir que terceros digan
  «este software funciona con VMware ESXi». Los términos de licencia de ESXi
  aplican a quien instala ESXi, no a una herramienta externa que habla con su
  API documentada (la misma que usan vCenter y el resto del ecosistema).

## 14. Restauración cross-hipervisor (VMware ↔ Proxmox ↔ físico)

Los tres proveedores capturan **contenido de disco raw**: la restauración
cruzada comparte la vía de subida/escritura y solo sintetiza la topología de
la VM. El endpoint unificado es `POST /api/v1/admin/restore/cross` (fase C2)
y el asistente vive en *Puntos de restauración → botón «Cruce»* (fase C3).

| Origen → Destino | Job | Topología |
|---|---|---|
| VMware → Proxmox | `RESTORE_VM` (agente del nodo PVE) | `synthesizeVMwareToPVE`: bloque `VM` desde el bloque `vmware` |
| Proxmox → VMware | `RESTORE_VMWARE` (worker con datastore HTTP + `CreateVM_Task`) | `synthesizeCrossToVMware`: bloque `vmware` desde `qm config` |
| Físico/VSS → VMware | `RESTORE_VMWARE` | ídem, desde `restore_hints` + `security` |
| Físico/VSS → Proxmox | `RESTORE_VM` (P2V clásico) | ya existente (`synthesizeP2VConfig`) |

Reglas y limitaciones (todas advertidas en el asistente y en el resultado):

1. **Siempre se crea una VM nueva** (`mode=new`): el `in_place` entre
   hipervisores no existe. LXC excluido (vzdump no es contenido raw).
2. **La controladora/bus lo elige el operador**: → Proxmox: `sata` (Windows
   arranca sin drivers), `scsi` (virtio-scsi, Linux), `virtio` (VirtIO Block,
   Linux); → VMware: `lsilogicsas` (arranca siempre), `pvscsi` (rápida,
   puede exigir drivers), `sata` (universal). Nunca hay un default silencioso
   en el endpoint: el asistente pregunta.
3. **El storage/datastore destino también lo pregunta el asistente**: en
   VMware desde el inventario del destino (con espacio libre), en Proxmox del
   `pvesm` del nodo. Sin valor por defecto en el endpoint.
4. **vTPM**: en VMware exige **vCenter Server con un Key Provider configurado** (Native Key Provider o KMS externo) y firmware EFI. **No es posible** restaurar un backup con TPM ni migrar directamente desde Proxmox (o físico/VSS) a un **ESXi standalone** con TPM. Además, el vTPM se crea **vacío** (el estado criptográfico no cruza hipervisores), por lo que BitLocker puede pedir la clave de recuperación.
5. **EFI/NVRAM**: el efidisk0/NVRAM se regenera; en el primer arranque puede
   haber que elegir el dispositivo de arranque en el menú (OVMF/BIOS boot
   manager).
6. **NICs**: MACs nuevas y desconectadas por defecto (evita conflictos de IP
   con la máquina original si sigue viva).
7. **Discos excluidos**: los RDM/raw de VMware no están en el backup y se
   advierten por nombre.
8. Windows puede pedir re-activación al cambiar el hardware virtual.
9. La ISO de rescate/break-glass cross queda como trabajo futuro (los
   manifiestos ya son descubribles por `DiscoverStorageManifests`).

## 15. Fase 11 (futuro, no implementado)

- Retención de cadena completa (extensión de Object Lock por blob heredado).
- Lectura incremental real del origen (VDDK o disklib alternativo).
- File-level restore desde puntos VMware (montaje de VMDK en el agente).
- vMotion/drs durante el backup (hoy el moref se resuelve en cada job).
