# Recuperación bare-metal: desplegar una imagen en un equipo nuevo

Guía operativa para el ciclo completo: capturar el equipo íntegro (particiones
de arranque incluidas) → custodiar la imagen → arrancar el equipo nuevo con la
**ISO oficial `bdr-rescue-amd64.iso`** → restaurar en streaming directo a disco
y arrancar con la misma información y configuración.

---

## 1. Captura (equipo origen)

1. Instala el agente en el equipo («Instalar agente» en **Equipos**).
2. **Planes → Crear plan → Tipo: Imagen completa** y elige un destino de
   almacenamiento (**S3**, **SMB** o **ruta física/NAS**):
   - **Discos a capturar** (opcional, p. ej. `0` o `0, 1`; vacío = todos los discos fijos).
   - **Carpetas excluidas** (opcional, p. ej. `C:\DATA`): en Windows el agente
     captura mediante instantáneas **VSS** (`vss_volumes`), convierte en ceros
     `pagefile.sys`, `hiberfil.sys`, `swapfile.sys`, el espacio libre NTFS y las
     carpetas excluidas, y tras restaurar conserva la carpeta raíz vacía con sus
     permisos originales.
3. Asigna el plan al equipo y lanza el backup (manual o programado).

---

## 2. Dónde obtiene o descarga el usuario la ISO de rescate

La imagen híbrida **BIOS + UEFI** (`bdr-rescue-amd64.iso`, ~230 MB) es universal
(una misma ISO sirve para restaurar equipos Windows y Linux) y puede descargarse
en cualquier momento desde tres sitios del panel web o desde el canal oficial:

1. **Al restaurar una imagen**: **Puntos de recuperación (`/restore-points`)** →
   pulsa **«Restaurar equipo»** en el punto de imagen → **Paso 1: Descargar ISO de rescate**.
2. **Para preparar un pendrive USB con antelación**:
   - **Equipos (`/agents`)** → botón superior **«Medio de rescate (ISO)»**.
   - **Sistema (`/settings` → Copia)** → sección **«Medio de arranque Bare-Metal»**.
3. **Redes cerradas (*air-gapped*)**: si el administrador deposita
   `bdr-rescue-amd64.iso` dentro del directorio `--downloads-dir` del servidor
   (por defecto `/opt/bdr/agents/bdr-rescue-amd64.iso`), `bdr-control` la sirve
   directamente en LAN con soporte de reanudación HTTP `Range`. Si no está en
   local, `/api/v1/download/rescue-iso` redirige automáticamente a la release
   oficial de GitHub de la misma versión.
4. **Descarga directa desde GitHub Releases**:
   `https://github.com/juansoler/bdr/releases/latest/download/bdr-rescue-amd64.iso`
   (verificable con `SHA256SUMS` y `latest.json` firmado con Ed25519).

### Preparar el medio de arranque

- **Equipo físico (USB de 1 GB o más)**: grábala con **Balena Etcher**,
  **Ventoy**, **Rufus** (eligiendo *modo DD*) o desde Linux/macOS:
  ```sh
  sudo dd if=bdr-rescue-amd64.iso of=/dev/sdX bs=4M status=progress oflag=sync
  ```
- **Servidor con gestión fuera de banda o máquina virtual**: monta
  `bdr-rescue-amd64.iso` como CD/DVD virtual en **iDRAC, iLO, IPMI, Proxmox VE,
  VMware o Hyper-V** y arranca desde ella.

---

## 3. Restauración en el equipo nuevo

Al encender el equipo destino desde `bdr-rescue-amd64.iso`, el sistema configura
la red automáticamente por DHCP y abre en `tty1` el asistente **`BDR Rescue`**
(`bdr-agent rescue`). Elige uno de los dos modos:

### Opción A — Modo Asistido con código del panel (Recomendado)

No necesitas copiar claves de S3 ni de SMB en la consola del equipo nuevo:

1. En el panel web (**Puntos de recuperación → Restaurar equipo**), pulsa
   **«Generar código de rescate»**. Obtendrás un código de un solo uso con
   formato `BDR-XXXX-XXXX-XXXX` (válido por defecto 2 horas).
2. En la pantalla del equipo nuevo, elige **[1] Con código de rescate del panel BDR**,
   introduce la **URL del servidor BDR** y el código **`BDR-XXXX-XXXX-XXXX`**.
3. Revisa el resumen del equipo origen (discos, tamaño y modo de arranque
   `UEFI`/`BIOS`), asigna cada disco del backup al disco físico destino (el USB
   de rescate aparece protegido para evitar sobrescribirlo) y confirma
   escribiendo `RESTAURAR`.

### Opción B — Modo Autónomo Break-Glass (sin servidor BDR)

Si el servidor `bdr-control` tampoco estuviera disponible ante un desastre total:

1. En el asistente de la ISO, elige **[2] Modo autónomo Break-Glass**.
2. Selecciona el tipo de destino donde residen las copias (**S3**, **SMB
   `//servidor/recurso`** o **carpeta/USB local**), introduce las credenciales y
   el asistente escaneará automáticamente todos los manifiestos `manifest-*.json`
   disponibles ordenados por fecha.
3. Elige el equipo y punto de recuperación deseado, mapea los discos físicos y
   escribe `RESTAURAR`.

### Qué hace el motor durante la restauración

- **Streaming directo sin espacio intermedio**: descarga cada segmento de 64 MiB
  (con 7 reintentos automáticos ante cortes de red) y lo escribe en su offset
  exacto del disco físico destino; las regiones marcadas `Zero` se escriben a
  cero localmente sin transferir datos.
- **Verificación física bit a bit (`VerifyTargetDisk`)**: descarta la caché de
  páginas del kernel, relee físicamente los sectores escritos y comprueba el
  `SHA-256` de cada segmento y el `Disk.SHA256` lineal completo. Si no quieres
  esperar la relectura (discos muy grandes), **pulsa ESC** durante la
  restauración: se omite la verificación, el proceso continúa y el resumen
  final lo indica. En modo desatendido equivale a `--no-verify`.
- **Poda segura y reparación de arranque**: limpia el interior de las carpetas
  excluidas (`PruneExcludedPaths`), reubica la cabecera GPT secundaria al final
  del disco si el nuevo disco es de mayor tamaño (`sgdisk -e`) y registra en la
  NVRAM UEFI una entrada que apunta al **cargador real de la ESP restaurada**
  (monta la partición y busca `shimx64.efi`, `grubx64.efi`, `systemd-bootx64.efi`
  o `bootmgfw.efi`; prioriza el shim para no romper Secure Boot). Si el disco
  no tenía ninguna entrada, la nueva se coloca la primera de `BootOrder`; si ya
  había, se respeta el orden. Cuando no encuentra cargador en una imagen Linux
  avisa con el comando exacto para registrarlo a mano en lugar de copiar un
  grub que no arrancaría.
- **Auditoría**: en modo asistido, notifica al servidor el resultado final, que
  queda registrado en la cadena de auditoría como `baremetal.restored`.

---

## 4. Automatización CLI / PXE y comandos manuales

El asistente admite parámetros por línea de comandos del kernel (`bdr.server=...`,
`bdr.code=...`, `bdr.disk_map=0=/dev/nvme0n1`, `bdr.yes=1`) o invocación directa
desde cualquier entorno Linux Live:

```sh
curl -fsSL "https://bdr.empresa.local/api/v1/download/agent/linux-amd64" -o /tmp/bdr-agent
chmod 0755 /tmp/bdr-agent
sudo /tmp/bdr-agent rescue \
  --server "https://bdr.empresa.local" \
  --code "BDR-XXXX-XXXX-XXXX" \
  --disk-map "0=/dev/nvme0n1" --yes
```

Para flujos desconectados con descarga previa a disco intermedio siguen
disponibles `bdr-agent image-fetch` y `bdr-agent image-write --segments-dir DIR
--target /dev/sda [--disk 0] --yes`.

---

## 5. Primer arranque y consideraciones

- **Retira el USB o desmonta la ISO virtual** antes de reiniciar.
- **Coincidencia BIOS / UEFI**: arranca el equipo nuevo en el mismo modo de
  firmware (`UEFI` o `BIOS`) que tenía el equipo origen (el asistente avisa en
  pantalla si difieren).
- **Tamaño de disco**: cada disco físico destino debe tener capacidad `>=` al
  disco original capturado. Si es mayor, el sistema arrancará con el tamaño de
  partición original y puedes extender el volumen desde Windows (`diskpart` /
  Administración de discos) o Linux (`growpart` + `resize2fs`/`xfs_growfs`).
- **BitLocker / LUKS**: la captura a nivel de bloque conserva los sectores
  cifrados; al arrancar en hardware distinto ten a mano la clave de recuperación.
