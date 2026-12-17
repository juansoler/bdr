---
title: "Bare metal e ISO de rescate"
description: "Captura de imagen completa de equipos físicos y recuperación con la ISO de rescate oficial: bare metal, P2V a Proxmox y break-glass sin plano de control."
sidebar:
  order: 6
---

El motor de imagen captura máquinas enteras — particiones de arranque
incluidas — y la ISO de rescate oficial (`bdr-rescue-amd64.iso`) las devuelve:
al mismo hardware u otro distinto, dentro de una VM de Proxmox, o sin ningún
plano de control cuando todo lo demás ha fallado (break-glass).

## Captura de imagen

El agente captura una imagen completa en un plan de tipo **Full image**
(**Plans → Create plan**), eligiendo el destino (**S3**, **SMB** o ruta
física/NAS) y, opcionalmente, qué discos capturar (p. ej. `0` o `0, 1`;
vacío = todos los discos fijos).

| Modo | Plataforma | Qué captura | Consistencia |
|---|---|---|---|
| `vss_volumes` | Windows | Layout del disco en crudo + cada volumen desde VSS (incluidas ESP y recovery) | Aplicación |
| `raw_disk` | Windows | El disco físico completo, incluido espacio no asignado y ciphertext (BitLocker) | Crash |
| `lvm_volumes` | Linux | Layout + cada volumen lógico desde snapshot LVM | Aplicación |
| `btrfs_volumes` | Linux | Layout + subvolúmenes desde snapshot | Aplicación |
| `zfs_volumes` | Linux | Layout + datasets desde snapshot | Aplicación |
| `crash_direct` | Linux ext4/XFS sin LVM | Layout + lectura directa | Crash (advertencia explícita) |

El modo lo elige el plan; el agente puede degradar si el plan lo permite. El
modo Windows por defecto (`vss_volumes`) preserva **GPT/MBR/ESP/MSR/WinRE**:
la tabla de particiones, los GUID y todas las particiones críticas de arranque
viajan en el manifiesto.

### Streams, exclusión y verificación

- Los datos se capturan como **streams dispersos de 4/16 MiB con SHA-256**:
  las regiones a cero no se transfieren (se escriben a cero al restaurar) y
  cada segmento se verifica antes de escribirse.
- La exclusión de carpetas usa el **bitmap NTFS**: las carpetas excluidas
  (p. ej. `C:\DATA`) se ponen a cero en la subida — junto con
  `pagefile.sys`, `hiberfil.sys`, `swapfile.sys` y el espacio libre NTFS — y
  se podan al restaurar, donde la carpeta raíz sobrevive con sus permisos
  originales.
- El manifiesto, inmutable, registra el layout de discos, la postura de
  seguridad (modo de arranque, Secure Boot, TPM, BitLocker/LUKS con su estado
  de custodia) y las pistas de restauración (firmware esperado, necesidades
  de VirtIO, bus/NIC del primer arranque). Las ejecuciones interrumpidas se
  reanudan por segmento.

La restauración a nivel de fichero de estas máquinas está en
[Ficheros Windows y VSS](/bdr/docs/es/workloads/files-vss/); las opciones de almacenamiento, en
[Motores de almacenamiento](/bdr/docs/es/recovery/storage-engines/).

## La ISO de rescate

`bdr-rescue-amd64.iso` es una imagen **híbrida BIOS+UEFI de sesión única**
(~230 MB): la misma ISO restaura equipos Windows y Linux. Se descarga desde:

1. **Restore points → Restore computer → Step 1: Download rescue ISO**, al
   restaurar un punto de imagen.
2. **Computers → Rescue media (ISO)** o
   **Settings → Backup → Bare-metal boot media**, para preparar un pendrive
   con antelación.
3. Redes air-gapped: deposita la ISO en el `--downloads-dir` del servidor;
   `bdr-control` la sirve en LAN con reanudación HTTP `Range`. Si no está en
   local, el endpoint de descarga redirige a la release de GitHub
   correspondiente.
4. Directamente de GitHub Releases:
   [bdr-rescue-amd64.iso](https://github.com/juansoler/bdr/releases/latest/download/bdr-rescue-amd64.iso)
   (verificable con `SHA256SUMS`).

Grábala en un USB de 1 GB o más con Balena Etcher, Ventoy, Rufus (modo DD) o
`dd` directamente:

```bash
sudo dd if=bdr-rescue-amd64.iso of=/dev/sdX bs=4M status=progress oflag=sync
```

En servidores con gestión fuera de banda, móntala como CD/DVD virtual en
iDRAC, iLO, IPMI — o adjúntala a una VM en Proxmox, VMware o Hyper-V.

## Restaurar con la TUI

Arranca el equipo destino desde la ISO: la red se configura por DHCP y el
asistente **BDR Rescue** (`bdr-agent rescue`) abre en `tty1`, con dos modos.

### Modo asistido (recomendado)

1. En el panel (**Restore points → Restore computer**), pulsa
   **Generate rescue code**: un código de un solo uso `BDR-XXXX-XXXX-XXXX`,
   válido por defecto 2 horas.
2. Elige **[1] Con código de rescate del panel BDR**, introduce la URL del
   servidor y el código.
3. Revisa el resumen del origen (discos, tamaños, modo de arranque
   `UEFI`/`BIOS`), mapea cada disco del backup a un disco físico destino — el
   USB de rescate aparece protegido — y confirma escribiendo `RESTAURAR`.

### Qué hace el motor

- **Streaming directo, sin espacio intermedio**: cada segmento de 64 MiB se
  descarga (7 reintentos automáticos ante cortes de red) y se escribe en su
  offset exacto; las regiones `Zero` se escriben a cero localmente sin
  transferir datos.
- **Verificación física bit a bit**: se descarta la caché de páginas del
  kernel, se releen los sectores escritos y se comprueba el SHA-256 de cada
  segmento y el SHA-256 lineal del disco completo. **ESC** durante la
  restauración omite la relectura (el resumen final lo indica); en modo
  desatendido equivale a `--no-verify`.
- **Poda y reparación de arranque**: se limpian por dentro las carpetas
  excluidas, la cabecera GPT secundaria se reubica al final de un disco mayor
  (`sgdisk -e`) y, en UEFI, se registra en la NVRAM una entrada que apunta al
  **cargador real dentro de la ESP restaurada** (`shimx64.efi`, `grubx64.efi`,
  `systemd-bootx64.efi` o `bootmgfw.efi`; se prioriza el shim para no romper
  Secure Boot). Si no había entradas, la nueva va primera en `BootOrder`; si
  las había, se respeta el orden.
- **Auditoría**: el modo asistido notifica el resultado al servidor,
  registrado como `baremetal.restored`.

### Red: NetBird y el reloj

- Si el servidor vive en una malla NetBird, la opción **4** del asistente
  une el entorno live a la malla con una **setup key** antes de canjear el
  código. La clave solo se pasa al proceso (`NB_SETUP_KEY`) y nunca se
  escribe a disco; el hostname `bdr-rescue-<4 hex>` evita sustituir el peer
  del equipo original.
- S3 rechaza peticiones con un reloj desfasado más de 15 minutos: el live
  sincroniza la hora al arrancar (contra `bdr.ntp` o `pool.ntp.org`), antes
  de canjear el código (con la cabecera `Date` del servidor — funciona en
  redes aisladas) y a mano con la opción **5**.

### Automatización CLI

El asistente acepta parámetros por cmdline del kernel (`bdr.server=…`,
`bdr.code=…`, `bdr.disk_map=0=/dev/nvme0n1`, `bdr.yes=1`) para flujos PXE, o
se invoca directamente desde cualquier Linux live:

```bash
curl -fsSL "https://bdr.example/api/v1/download/agent/linux-amd64" -o /tmp/bdr-agent
chmod 0755 /tmp/bdr-agent
sudo /tmp/bdr-agent rescue \
  --server "https://bdr.example" \
  --code "BDR-XXXX-XXXX-XXXX" \
  --disk-map "0=/dev/nvme0n1" --yes
```

Los flujos totalmente desconectados pueden pre-descargar con
`bdr-agent image-fetch` y escribir con
`bdr-agent image-write --segments-dir DIR --target /dev/sda [--disk 0]
--yes`.

## Rutas de restauración

| Ruta | Cuándo | Cómo |
|---|---|---|
| Bare metal | Mismo hardware o sustituto | ISO de rescate → TUI → mapeo de discos → restauración en streaming + reparación de arranque |
| P2V a Proxmox | Meter la máquina en una VM | Restaura el punto de imagen como VM desde el panel (OVMF/SeaBIOS, vTPM) — ver [Proxmox VE y PBS](/bdr/docs/es/workloads/proxmox/) |
| ISO de rescate dentro de una VM | El agente PVE no está disponible | Crea una VM vacía, arranca la ISO y restaura dentro sobre `/dev/sda` o `/dev/vda` |
| Break-glass | El plano de control está caído | Opción **[2]** de la TUI contra NAS/S3 — ver abajo |

## Break-glass: restaurar sin el plano de control (RF-23)

Si el servidor, su base de datos o el front-end del repositorio ya no están,
la ISO alcanza el destino directamente:

1. Elige **[2] Modo autónomo Break-Glass** en el asistente.
2. Selecciona el tipo de destino donde viven las copias — **S3**, **SMB**
   (`//servidor/recurso`) o **carpeta/USB local** — e introduce sus
   credenciales.
3. El asistente escanea todos los `manifest-*.json` encontrados, ordenados
   por fecha; elige el equipo y el punto, mapea los discos y escribe
   `RESTAURAR`.

La ISO no incrusta **ningún secreto**: el material de claves custodiado se
introduce en tiempo de ejecución (la clave maestra puede reconstruirse con
shares Shamir, 3 de 5). La custodia de claves se describe en
[Despliegue y seguridad](/bdr/docs/es/deployment/security/). Tras un break-glass,
registra el incidente y rota la clave — volviendo a repartir los shares.

:::caution[El mapeo de discos es definitivo]
La restauración sobrescribe los discos físicos que mapees. El asistente
muestra la identidad de cada disco y protege el USB de rescate, pero revisa
el mapeo antes de escribir `RESTAURAR`.
:::

## Primer arranque

- Retira el USB (o desmonta la ISO virtual) antes de reiniciar.
- Arranca en el **mismo modo de firmware** que el origen (`UEFI`/`BIOS`); el
  asistente avisa si difieren.
- Cada disco destino debe ser **al menos tan grande** como el capturado; si
  es mayor, se conservan los tamaños de partición originales y puedes
  extender los volúmenes después (`diskpart` en Windows, `growpart` +
  `resize2fs`/`xfs_growfs` en Linux).
- La captura a nivel de bloque preserva el ciphertext de BitLocker/LUKS: ten
  a mano la clave de recuperación al arrancar en hardware distinto.

:::tip[Verifica antes de necesitarlo]
Ensaya una restauración de una máquina pequeña — o una prueba de arranque en
una VM aislada — mientras todo funciona. La verificación de recuperabilidad
se describe en [Restauración](/bdr/docs/es/recovery/restore/).
:::
