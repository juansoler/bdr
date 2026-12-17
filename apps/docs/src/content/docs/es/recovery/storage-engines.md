---
title: "Motores de almacenamiento"
description: "Dónde guarda BDR las copias: un repositorio Kopia real en ruta local, recurso SMB o S3 con Object Lock, compartido por todos los agentes o aislado por agente."
sidebar:
  order: 1
---

Toda copia que toma BDR acaba en un **repositorio**: un almacén cifrado y
deduplicado que el plano de control puede navegar, verificar y desde el que
puede restaurar. Esta página explica cómo funciona ese repositorio, las dos
formas de exponerlo a los agentes y los tres tipos de destino que puedes
registrar en el panel.

El repositorio no es una carpeta de tarballs. Es un **repositorio Kopia real**,
escrito por el binario fijo de Kopia que viaja con BDR; el plano de control lo
orquesta en lugar de reimplementarlo. Los planes de ficheros producen snapshots
de Kopia, mientras que los jobs de imagen, VM, LXC y bases de datos escriben sus
propios manifiestos y segmentos en los mismos destinos, de modo que una sola
política de almacenamiento cubre todo el parque.

## Qué garantiza el motor

| Propiedad | Qué significa para ti |
|---|---|
| Deduplicación por contenido | Los bloques idénticos se guardan una vez, sin importar cuántas máquinas o snapshots los contengan |
| Compresión zstd | El agente comprime los datos antes de que salgan de la máquina |
| Cifrado en cliente | Los datos se cifran antes de subirlos; el servidor almacena texto cifrado y no puede leerlo |
| Snapshots incrementales | Tras la primera ejecución, solo viajan al repositorio los bloques cambiados |
| Manifiestos inmutables | El layout de discos, el firmware y las pistas de restauración se registran y nunca se reescriben in situ |
| Motor fijado de versión | Kopia se ejecuta como subproceso con versión fijada, no como librería forkeada |

Las claves de cifrado forman parte de la custodia del plano de control, no del
destino: quien tenga el repositorio sin la clave tiene blobs ilegibles. Por eso
importa la ceremonia de la clave — véase
[Despliegue y seguridad](/bdr/docs/es/deployment/security/).

## Dos formas de exponer el repositorio

### Modo filesystem

En modo `filesystem` cada agente abre el repositorio directamente con la misma
contraseña de repositorio (`BDR_KOPIA_PASSWORD`). No hay servicio extra que
ejecutar ni certificado que repartir: el agente se conecta a la ruta local o al
destino S3, escribe sus snapshots y los lee de vuelta para restaurar.

La contrapartida es el aislamiento. Compartir la contraseña del repositorio
significa que cualquier agente puede leer cualquier snapshot de ese repositorio,
y una máquina revocada conserva una credencial válida hasta que se rote la
contraseña para todos. El modo filesystem encaja en un laboratorio, en un
despliegue de un solo inquilino o en un conjunto de máquinas que ya pertenecen
al mismo dominio de confianza.

### Kopia Repository Server

Con `BDR_KOPIA_KIND=server`, un **Kopia Repository Server** (KRS) se sitúa
delante del mismo repositorio por HTTPS. Cada agente recibe **su propio usuario
y contraseña** y solo ve sus propios snapshots. El plano de control gestiona
esos usuarios automáticamente:

| Evento en el panel | Qué le ocurre al usuario del KRS |
|---|---|
| Se entregan credenciales a un agente | Se crea el usuario con credenciales propias |
| Se rotan las credenciales | Se actualiza la contraseña; la antigua deja de funcionar |
| Se revoca el agente | Se borra su usuario del servidor |

El servidor necesita un certificado TLS y la huella que los agentes fijan.
Genera el certificado una vez, guárdalo en el volumen de datos y anuncia el
modo con tres variables:

```bash
export BDR_KOPIA_KIND=server
export BDR_KOPIA_SERVER_URL=https://bdr.example.test:51515
export BDR_KOPIA_SERVER_FP=sha256:...
```

`BDR_KOPIA_SERVER_URL` debe ser alcanzable **desde los agentes**, no solo desde
el propio servidor. La lista completa de variables está en
[Variables de entorno](/bdr/docs/es/reference/environment/).

Detalles operativos que conviene conocer:

- El servidor refresca su catálogo de usuarios periódicamente, así que un job
  que arranca justo tras una rotación puede fallar una vez y recuperarse en el
  siguiente intento.
- Revocar un usuario surte efecto a través de ese refresco; rotar las
  credenciales (`POST /admin/agents/{id}/repo-credentials/rotate`) es la forma
  inmediata de cortar a un agente.
- Kopia no liga el hostname en el handshake: unas credenciales robadas exponen
  los datos de ese agente desde cualquier host, pero nada más.
- El KRS es un punto único de fallo para los **backups**, no para las
  restauraciones break-glass: la ISO de rescate lee el destino directamente.

:::caution[Un repositorio, un dominio de confianza]
La ACL por usuario aísla manifiestos y políticas, no contenidos. Los contenidos
deduplicados son globales por content ID, así que un agente que conozca un ID
podría leer contenido de otro. Trata a todos los agentes de un repositorio como
pertenecientes al mismo dominio de confianza, o usa repositorios separados por
grupo.
:::

### Qué modo encaja

| | `filesystem` | `server` (KRS) |
|---|---|---|
| Credenciales | Una contraseña de repositorio para todos los agentes | Un usuario y contraseña por agente |
| Visibilidad | Cada agente ve todos los snapshots | Cada agente ve solo los suyos |
| Servicio extra | Ninguno | Contenedor o servicio KRS, puerto `51515` |
| TLS | No necesario para el repositorio | Certificado y huella fijada |
| Revocación | Rotar la contraseña compartida | Borrar o rotar el usuario de ese agente |
| Ideal para | Laboratorio, un solo dominio de confianza, mínima huella | Producción con varios equipos o inquilinos |

Ambos modos usan el mismo formato de repositorio en disco, así que la elección
va sobre quién puede llegar a los datos, no sobre qué se almacena.

## Destinos

Un destino es donde vive el repositorio. El panel registra tres formas:

| Destino | `kind` | Cómo escribe BDR | Object Lock | Uso típico |
|---|---|---|---|---|
| Ruta local / NAS | `filesystem` | Repositorio Kopia directo; segmentos de imagen como ficheros | No | Restauraciones rápidas en la LAN |
| Recurso SMB | `filesystem` (`//server/share`) | Cliente SMB nativo, sin montaje | No | Servidores de ficheros Windows existentes |
| S3 compatible | `s3` | Subidas multipart, reanudables entre días | `GOVERNANCE` (opcional) | Copia fuera del sitio y defensa anti-ransomware |

### Rutas locales y NAS

Una ruta física es un directorio absoluto en un disco, una exportación NFS
montada o un volumen NAS, opcionalmente con un prefijo que se convierte en
subdirectorio. La ruta debe ser alcanzable tanto desde el plano de control (que
navega y verifica) como desde los agentes que escriben en ella.

Es el destino de menor latencia y el hogar natural del repositorio principal.
No tiene Object Lock: la inmutabilidad depende de la retención del propio
repositorio y de los snapshots del NAS, así que protege el volumen en la capa de
almacenamiento si necesitas un rollback que el software de backup no pueda
deshacer.

### Recursos SMB

Un destino SMB se escribe como `//server/share[/sub]` o `smb://…`. BDR usa un
cliente SMB nativo con autenticación NTLM (usuario, contraseña cifrada y dominio
AD/workgroup opcional), de modo que el recurso **no se monta** y no hace falta
root en el host.

- Válido para backups de imagen, VM y LXC, verificación y borrado.
- La réplica del repositorio por SMB usa `kopia sync-to rclone`, que requiere
  `rclone` en el servidor.
- **No** expone un repositorio Kopia directo, así que los planes de ficheros
  necesitan S3 o una ruta local. Los planes de imagen y VM no se ven afectados.

### S3 y Object Lock

Un destino S3 guarda endpoint, bucket, credenciales cifradas, prefijo y una
política opcional de Object Lock. Las subidas son multipart y por segmento, con
un timeout por intento en lugar de un tope global, así que un enlace lento no
aborta un disco grande. Ceph RGW y los endpoints compatibles con Hetzner son las
implementaciones validadas.

Dos propiedades convierten a S3 en el tramo externo de un diseño 3-2-1:

- **Reanudación entre días.** Una subida interrumpida continúa donde se quedó,
  reutilizando los objetos ya subidos por clave y SHA-256. Una transferencia de
  varios días por un enlace doméstico no vuelve a empezar de cero tras un corte.
- **Object Lock `GOVERNANCE`.** Una vez que un objeto se escribe con un periodo
  de retención, borrarlo se deniega a los usuarios normales hasta que el periodo
  expire — incluso para el propio software de backup.

El bucket no lo crea BDR ni Kopia: debe existir **con Object Lock habilitado y
versioning activo**. En la mayoría de proveedores Object Lock no puede
habilitarse a posteriori, así que crea el bucket bien la primera vez.

| Modo | Protección | Reversible | Cuándo usarlo |
|---|---|---|---|
| `GOVERNANCE` | Borrado bloqueado para usuarios normales | Sí, con credenciales privilegiadas | Predeterminado para defensa anti-ransomware |
| `COMPLIANCE` | Nadie puede acortar ni borrar antes de expirar | No | Solo cuando lo exige un requisito legal |

:::tip[Ajusta el periodo de bloqueo a la retención que prometes]
Un bloqueo que sobrevive a la política GFS deja versiones que nadie puede
borrar, y las pagas. Un bloqueo más corto que la ventana de retención deja
borrables las copias más antiguas. Decide ambos números a la vez y mide el
crecimiento en el panel.
:::

Object Lock protege frente a credenciales de API robadas y frente a una cuenta
de backup comprometida. No protege frente al compromiso total de la cuenta del
proveedor; documenta ese límite en lugar de asumir lo contrario.

## Máquinas virtuales y bases de datos

Los jobs de VM y bases de datos no usan el modelo de snapshots de Kopia, pero sí
los mismos destinos:

- **VMs y LXC de Proxmox** transmiten en streaming a S3, SMB o ruta local —
  véase [Proxmox VE y PBS](/bdr/docs/es/workloads/proxmox/).
- **VMware** transmite discos a un destino, con cadenas full e incrementales por
  CBT — véase [VMware ESXi/vCenter](/bdr/docs/es/workloads/vmware/).
- Los backups orquestados por **PBS** viven en el datastore de PBS. Su datastore
  S3 necesita una caché local persistente de 64–128 GiB, solo lo puede usar una
  instancia PBS a la vez y no documenta Object Lock; la inmutabilidad ahí es una
  decisión de política de bucket o de segundo PBS.
- **SQL Server y PostgreSQL** escriben backups nativos y volcados en S3, SMB o
  ruta local — véase [SQL Server](/bdr/docs/es/workloads/sql-server/) y
  [PostgreSQL](/bdr/docs/es/workloads/postgresql/).

## Réplica y 3-2-1: qué es roadmap

El producto actual escribe cada plan en el destino que elijas. Ya puedes
mantener una copia en S3 haciendo que S3 sea el destino de los jobs que lo
necesiten, con Object Lock en el bucket.

**La réplica programada del repositorio principal a S3 con Object Lock, la
verificación de cadenas y el modelo 3-2-1 completo son roadmap de Fase 3**, no
una función disponible. La primitiva `sync-to` de Kopia existe y es la base
sobre la que se diseña, pero el job orquestado —singleton, ventana exclusiva,
alertas de retraso y propagación de borrados alineada con GFS— no está
disponible hoy. No escribas un runbook que cuente con ella.

## Operación diaria

| Tarea | Dónde |
|---|---|
| Ver tamaño y crecimiento del repositorio | Panel → uso del repositorio / destino |
| Verificar puntos de restauración | **Restore points → Verify** (véase [Verificación de recuperabilidad](/bdr/docs/es/recovery/verification/)) |
| Ajustar cuánto viven las copias | Retención del plan (véase [Programación y retención GFS](/bdr/docs/es/recovery/retention/)) |
| Rotar credenciales | Ficha del agente → rotar credenciales del repositorio |
| Restaurar sin el plano de control | ISO de rescate (véase [Procedimientos de restauración](/bdr/docs/es/recovery/restore/)) |

Alerta cuando un repositorio se acerque a su capacidad y cuando un destino deje
de aceptar escrituras; un repositorio lleno no corrompe datos, pero deja de
protegerlos.
