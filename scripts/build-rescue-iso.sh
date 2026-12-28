#!/usr/bin/env bash
# =============================================================================
# build-rescue-iso.sh — construye la ISO oficial híbrida BIOS+UEFI bdr-rescue.
#
# Extrae alpine-standard-3.21.3-x86_64.iso (verificada por SHA-256), genera un
# overlay bdr-rescue.apkovl.tar.gz con bdr-agent y herramientas auxiliares
# aisladas en /opt/bdr (sin colisionar con alpine-base durante apk add),
# añade el cliente NetBird (binario oficial estático + openresolv) para unir
# el entorno live a una malla con setup key, actualiza syslinux.cfg (BIOS) y
# grub.cfg (UEFI) conservando el Volume ID que busca bootx64.efi, y empaqueta
# una imagen ISO9660 híbrida de SESIÓN ÚNICA (MBR isohybrid + El Torito BIOS +
# El Torito/GPT EFI).
#
# Uso:
#   ./scripts/build-rescue-iso.sh <version> <ruta-bdr-agent-linux-amd64> <salida.iso>
# =============================================================================
set -euo pipefail

VERSION=${1:?versión requerida, p. ej. 0.18.1}
AGENT_BIN=${2:?ruta de bdr-agent-linux-amd64 requerida}
OUT_ISO=${3:?ruta de salida .iso requerida}

VERSION="${VERSION#v}"

if [[ ! -f "$AGENT_BIN" ]]; then
  echo "error: no existe el binario de agente: $AGENT_BIN" >&2
  exit 1
fi
if ! command -v xorriso >/dev/null 2>&1; then
  echo "error: se requiere 'xorriso' (apt-get install xorriso / brew install xorriso)" >&2
  exit 1
fi

ALPINE_BRANCH="v3.21"
ALPINE_VER="3.21.3"
ALPINE_ISO_NAME="alpine-standard-${ALPINE_VER}-x86_64.iso"
ALPINE_ISO_URL="https://dl-cdn.alpinelinux.org/alpine/${ALPINE_BRANCH}/releases/x86_64/${ALPINE_ISO_NAME}"
ALPINE_ISO_SHA256="e5a5b9f57e9c258b69f9e3eecf10a169f7186cb1520c14fc955115099bea2a50"
ALPINE_MIRROR="https://dl-cdn.alpinelinux.org/alpine/${ALPINE_BRANCH}"

# Cliente NetBird: no está en los repositorios de Alpine 3.21, así que se
# incluye el binario oficial (Go estático, funciona en musl) con versión y
# SHA-256 fijados. Su única dependencia en runtime es openresolv (paquete
# Alpine), que se instala con sus rutas canónicas porque sus scripts se buscan
# entre sí en /usr/lib/resolvconf.
NETBIRD_VER="0.84.1"
NETBIRD_SHA256="f15fa32026307d58e41f8a7905d5f5448f902b3cb9af912f807fcc90aba18ded"
NETBIRD_URL="https://github.com/netbirdio/netbird/releases/download/v${NETBIRD_VER}/netbird_${NETBIRD_VER}_linux_amd64.tar.gz"
NETBIRD_TARBALL="netbird_${NETBIRD_VER}_linux_amd64.tar.gz"

CACHE_DIR="${BDR_ISO_CACHE_DIR:-${TMPDIR:-/tmp}/bdr-iso-cache}"
mkdir -p "$CACHE_DIR"
BASE_ISO="$CACHE_DIR/$ALPINE_ISO_NAME"
NETBIRD_TGZ="$CACHE_DIR/$NETBIRD_TARBALL"

verify_sha256() {
  local file="$1"
  local expected="$2"
  local got=""
  if command -v sha256sum >/dev/null 2>&1; then
    got=$(sha256sum "$file" | awk '{print $1}')
  else
    got=$(shasum -a 256 "$file" | awk '{print $1}')
  fi
  if [[ "$got" != "$expected" ]]; then
    return 1
  fi
  return 0
}

if [[ -f "$BASE_ISO" ]]; then
  if ! verify_sha256 "$BASE_ISO" "$ALPINE_ISO_SHA256"; then
    echo "caché de ISO base corrupta; volviendo a descargar…" >&2
    rm -f "$BASE_ISO"
  fi
fi

if [[ ! -f "$BASE_ISO" ]]; then
  echo "== descargando ${ALPINE_ISO_NAME}…"
  curl -fsSL "$ALPINE_ISO_URL" -o "$BASE_ISO.part"
  if ! verify_sha256 "$BASE_ISO.part" "$ALPINE_ISO_SHA256"; then
    rm -f "$BASE_ISO.part"
    echo "error: SHA-256 de $ALPINE_ISO_NAME no coincide con el valor fijado" >&2
    exit 1
  fi
  mv "$BASE_ISO.part" "$BASE_ISO"
fi

if [[ -f "$NETBIRD_TGZ" ]]; then
  if ! verify_sha256 "$NETBIRD_TGZ" "$NETBIRD_SHA256"; then
    echo "caché de NetBird corrupta; volviendo a descargar…" >&2
    rm -f "$NETBIRD_TGZ"
  fi
fi
if [[ ! -f "$NETBIRD_TGZ" ]]; then
  echo "== descargando NetBird v${NETBIRD_VER}…"
  curl -fsSL "$NETBIRD_URL" -o "$NETBIRD_TGZ.part"
  if ! verify_sha256 "$NETBIRD_TGZ.part" "$NETBIRD_SHA256"; then
    rm -f "$NETBIRD_TGZ.part"
    echo "error: SHA-256 de $NETBIRD_TARBALL no coincide con el valor fijado" >&2
    exit 1
  fi
  mv "$NETBIRD_TGZ.part" "$NETBIRD_TGZ"
fi

# Leer el Volume ID exacto del PVD de la ISO base: bootx64.efi en efi.img hace
# `search --no-floppy --set=root --label "<VOL_ID>"` para localizar /boot/grub.
VOL_ID=$(python3 - "$BASE_ISO" <<'PY'
import sys
with open(sys.argv[1], "rb") as fh:
    fh.seek(16 * 2048 + 40)
    print(fh.read(32).decode("ascii", errors="replace").strip())
PY
)
if [[ -z "$VOL_ID" ]]; then
  echo "error: no se pudo leer el Volume ID de $BASE_ISO" >&2
  exit 1
fi
echo "== Volume ID preservado para UEFI GRUB: '$VOL_ID'"

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# 1. Extraer el árbol completo de la ISO oficial para construir una ISO de SESIÓN ÚNICA.
ISO_ROOT="$WORK/iso_root"
mkdir -p "$ISO_ROOT"
echo "== extrayendo árbol base de Alpine…"
xorriso -osirrox on -indev "$BASE_ISO" -extract / "$ISO_ROOT" >/dev/null 2>&1
chmod -R u+w "$ISO_ROOT"

for req in "apks/.boot_repository" ".alpine-release" "boot/syslinux/isolinux.bin" "boot/syslinux/isohdpfx.bin" "boot/grub/efi.img"; do
  if [[ ! -e "$ISO_ROOT/$req" ]]; then
    echo "error: falta fichero crítico en árbol extraído: $req" >&2
    exit 1
  fi
done
rm -f "$ISO_ROOT"/*.apkovl.tar.gz

# 2. Preparar overlay bdr-rescue.apkovl.tar.gz aislando binarios/librerías en /opt/bdr
#    para no chocar con los ficheros gestionados por apk durante el arranque diskless.
OVL="$WORK/ovl"
APK_DL="$WORK/apks"
# openresolv se desempaqueta aparte, con sus rutas canónicas, en el overlay.
APK_DL_TREE="$WORK/apks_tree"
mkdir -p "$OVL/opt/bdr/bin" "$OVL/opt/bdr/lib" "$OVL/usr/local/bin" \
         "$OVL/etc/local.d" "$OVL/etc/profile.d" \
         "$OVL/etc/runlevels/sysinit" "$OVL/etc/runlevels/boot" \
         "$OVL/etc/runlevels/default" "$OVL/etc/runlevels/shutdown" \
         "$OVL/root" "$APK_DL" "$APK_DL_TREE"

echo "== resolviendo herramientas auxiliares Alpine ($ALPINE_BRANCH)…"
python3 - "$ALPINE_MIRROR" "$APK_DL" "$APK_DL_TREE" <<'PY'
import io, os, sys, tarfile, urllib.request

mirror, out_dir, tree_dir = sys.argv[1], sys.argv[2], sys.argv[3]
repos = ["main", "community"]
wanted_roots = ["lsblk", "sgdisk", "gptfdisk", "sfdisk", "efibootmgr", "ntfs-3g", "ntfs-3g-progs", "parted", "e2fsprogs", "e2fsprogs-extra", "xfsprogs", "dosfstools", "rsync", "openresolv"]
# Paquetes que van al overlay tal cual (rutas canónicas) en vez de aislados
# en /opt/bdr: openresolv hardcodea LIBEXECDIR=/usr/lib/resolvconf.
tree_pkgs = {"openresolv"}
skip_base = {
    "musl", "busybox", "busybox-binsh", "alpine-baselayout", "alpine-baselayout-data",
    "openrc", "apk-tools", "libc-utils", "scanelf", "ssl_client",
    "ca-certificates-bundle", "alpine-keys", "zlib",
}

by_name = {}
provides = {}

for repo in repos:
    url = f"{mirror}/{repo}/x86_64/APKINDEX.tar.gz"
    with urllib.request.urlopen(url, timeout=60) as resp:
        raw = resp.read()
    with tarfile.open(fileobj=io.BytesIO(raw), mode="r:gz") as tf:
        idx = tf.extractfile("APKINDEX").read().decode("utf-8", errors="replace")
    for block in idx.split("\n\n"):
        rec = {"repo": repo, "deps": [], "prov": []}
        for line in block.splitlines():
            if line.startswith("P:"):
                rec["name"] = line[2:].strip()
            elif line.startswith("V:"):
                rec["ver"] = line[2:].strip()
            elif line.startswith("D:"):
                rec["deps"] = line[2:].strip().split()
            elif line.startswith("p:"):
                rec["prov"] = line[2:].strip().split()
        if "name" in rec and "ver" in rec:
            by_name[rec["name"]] = rec
            provides[rec["name"]] = rec["name"]
            for p in rec["prov"]:
                k = p.split("=")[0].strip()
                if k:
                    provides.setdefault(k, rec["name"])

def clean_dep(tok):
    if tok.startswith("!"):
        return ""
    for sep in (">=", "<=", "=", "~", "<", ">"):
        if sep in tok:
            tok = tok.split(sep, 1)[0]
    return tok.strip()

queue = list(wanted_roots)
resolved = []
seen = set()

while queue:
    cur = queue.pop(0)
    pkg_name = provides.get(cur, cur)
    if not pkg_name or pkg_name in seen or pkg_name in skip_base:
        continue
    seen.add(pkg_name)
    rec = by_name.get(pkg_name)
    if not rec:
        continue
    resolved.append(rec)
    for d in rec["deps"]:
        cd = clean_dep(d)
        if cd:
            queue.append(cd)

for rec in resolved:
    fname = f"{rec['name']}-{rec['ver']}.apk"
    url = f"{mirror}/{rec['repo']}/x86_64/{fname}"
    dst = os.path.join(tree_dir if rec["name"] in tree_pkgs else out_dir, fname)
    with urllib.request.urlopen(url, timeout=60) as r, open(dst, "wb") as fh:
        fh.write(r.read())
    print(f"  + {fname}")
PY

APK_UNPACK="$WORK/apk_unpack"
mkdir -p "$APK_UNPACK"

# Un .apk v2 concatena varios miembros gzip independientes (.SIGN + .PKGINFO + data);
# un `tar -xf -` estándar se detiene tras el bloque EOF del primer miembro (.SIGN).
# Descomprimimos cada miembro gzip por separado con zlib.decompressobj.
# Cada argumento <dir-apks>=<dir-destino> desempaqueta los .apk del primer
# directorio en el segundo: las herramientas auxiliares van a un directorio
# intermedio (luego se reubican en /opt/bdr) y openresolv va directo al
# overlay con sus rutas canónicas.
python3 - "$APK_DL=$APK_UNPACK" "$APK_DL_TREE=$OVL" <<'PY'
import glob, io, os, shutil, sys, tarfile, zlib

skip_meta = (".PKGINFO", ".SIGN", ".trigger", ".pre-", ".post-")

def unpack_apk(apk_path, unpack_dir):
    data = open(apk_path, "rb").read()
    while data:
        dec = zlib.decompressobj(16 + zlib.MAX_WBITS)
        member_tar = dec.decompress(data) + dec.flush()
        data = dec.unused_data
        if not member_tar:
            break
        try:
            tf = tarfile.open(fileobj=io.BytesIO(member_tar), mode="r:")
        except tarfile.TarError:
            continue
        with tf:
            for m in tf.getmembers():
                n = m.name.lstrip("./")
                if not n or n.startswith(skip_meta) or ".." in n.split("/"):
                    continue
                target = os.path.join(unpack_dir, n)
                if m.isdir():
                    os.makedirs(target, exist_ok=True)
                elif m.issym():
                    os.makedirs(os.path.dirname(target), exist_ok=True)
                    if os.path.lexists(target):
                        os.unlink(target)
                    os.symlink(m.linkname, target)
                elif m.isfile():
                    os.makedirs(os.path.dirname(target), exist_ok=True)
                    if os.path.lexists(target):
                        os.unlink(target)
                    src = tf.extractfile(m)
                    if src is not None:
                        with open(target, "wb") as out:
                            shutil.copyfileobj(src, out)
                        os.chmod(target, m.mode & 0o777)

for pair in sys.argv[1:]:
    apk_dir, unpack_dir = pair.split("=", 1)
    for apk_path in sorted(glob.glob(os.path.join(apk_dir, "*.apk"))):
        unpack_apk(apk_path, unpack_dir)
PY

# Reubicar ejecutables y librerías compartidas en /opt/bdr/{bin,lib} (preservando enlaces relativos).
python3 - "$APK_UNPACK" "$OVL/opt/bdr/bin" "$OVL/opt/bdr/lib" <<'PY'
import os, shutil, sys

unpack, dst_bin, dst_lib = sys.argv[1], sys.argv[2], sys.argv[3]

for bdir in ("bin", "sbin", "usr/bin", "usr/sbin"):
    src = os.path.join(unpack, bdir)
    if not os.path.isdir(src):
        continue
    for name in os.listdir(src):
        if name in ("busybox", "sh", "init"):
            continue
        sp = os.path.join(src, name)
        dp = os.path.join(dst_bin, name)
        if os.path.lexists(dp):
            os.unlink(dp)
        if os.path.islink(sp):
            target = os.readlink(sp)
            os.symlink(os.path.basename(target), dp)
        elif os.path.isfile(sp):
            shutil.copy2(sp, dp)
            os.chmod(dp, 0o755)

for ldir in ("lib", "usr/lib"):
    src = os.path.join(unpack, ldir)
    if not os.path.isdir(src):
        continue
    for name in os.listdir(src):
        if name.startswith(("ld-musl", "libc.musl")):
            continue
        sp = os.path.join(src, name)
        if not (".so" in name):
            continue
        dp = os.path.join(dst_lib, name)
        if os.path.lexists(dp):
            os.unlink(dp)
        if os.path.islink(sp):
            target = os.readlink(sp)
            os.symlink(os.path.basename(target), dp)
        elif os.path.isfile(sp):
            shutil.copy2(sp, dp)
PY

cp "$AGENT_BIN" "$OVL/opt/bdr/bin/bdr-agent"
chmod 0755 "$OVL/opt/bdr/bin/bdr-agent"
ln -sf /opt/bdr/bin/bdr-agent "$OVL/usr/local/bin/bdr-agent"
mkdir -p "$OVL/sbin"
ln -sf /opt/bdr/bin/ntfs-3g "$OVL/sbin/mount.ntfs-3g"

# Cliente NetBird: solo el binario (el tarball trae además licencias y
# changelog; su licencia se referencia en THIRD_PARTY_NOTICES.md). Va
# aislado como el resto de utilidades y se arranca bajo demanda desde el
# asistente (`netbird service run`), nunca en el boot.
echo "== incluyendo NetBird v${NETBIRD_VER}…"
tar -xzf "$NETBIRD_TGZ" -C "$WORK" netbird
cp "$WORK/netbird" "$OVL/opt/bdr/bin/netbird"
chmod 0755 "$OVL/opt/bdr/bin/netbird"

cat > "$OVL/opt/bdr/bin/bdr-netbird-log" <<'SH'
#!/bin/sh
# Salida reciente del daemon y del cliente NetBird (diagnóstico de la opción 4
# del asistente cuando la unión a la malla falla).
found=0
for f in /var/log/netbird/daemon.log /var/log/netbird/client.log; do
  if [ -f "$f" ]; then
    found=1
    echo "=== $f (últimas 80 líneas) ==="
    tail -n 80 "$f"
    echo
  fi
done
if [ "$found" -eq 0 ]; then
  echo "Sin logs de NetBird: el daemon aún no se ha arrancado (asistente, opción 4)."
fi
SH
chmod 0755 "$OVL/opt/bdr/bin/bdr-netbird-log"

cat > "$OVL/etc/profile.d/bdr.sh" <<'SH'
export PATH="/opt/bdr/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export LD_LIBRARY_PATH="/opt/bdr/lib:/usr/lib:/lib"
SH
chmod 0644 "$OVL/etc/profile.d/bdr.sh"

cat > "$OVL/opt/bdr/bin/bdr-rescue-tty" <<'SH'
#!/bin/sh
export PATH="/opt/bdr/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export LD_LIBRARY_PATH="/opt/bdr/lib:/usr/lib:/lib"
export TERM="${TERM:-linux}"

if grep -qw "bdr.mode=shell" /proc/cmdline 2>/dev/null; then
  clear
  echo "  Consola de diagnostico BDR Rescue (ejecuta 'bdr-agent rescue' para abrir el asistente)"
  exec /bin/ash -l
fi

i=0
while [ "$i" -lt 6 ]; do
  if ip -4 addr show scope global 2>/dev/null | grep -q "inet "; then
    break
  fi
  if [ "$i" -eq 0 ]; then
    printf "\r  Esperando concesion DHCP en interfaces de red..."
  fi
  sleep 1
  i=$((i + 1))
done
clear

/opt/bdr/bin/bdr-agent rescue
rc=$?
if [ "$rc" -eq 10 ]; then
  echo ""
  echo "  Consola de diagnostico BDR Rescue — escribe 'exit' o 'bdr-agent rescue' para volver al asistente."
  exec /bin/ash -l
fi

echo ""
printf "  Pulsa Enter para volver al asistente (o escribe 'shell' para abrir consola): "
read -r ans || ans=""
if [ "$ans" = "shell" ]; then
  exec /bin/ash -l
fi
SH
chmod 0755 "$OVL/opt/bdr/bin/bdr-rescue-tty"

cat > "$OVL/etc/local.d/10-bdr-net.start" <<'SH'
#!/bin/sh
ip link set lo up 2>/dev/null || true
for devpath in /sys/class/net/*; do
  iface=$(basename "$devpath")
  if [ "$iface" = "lo" ]; then
    continue
  fi
  ip link set "$iface" up 2>/dev/null || true
  udhcpc -b -t 3 -T 2 -A 10 -i "$iface" >/dev/null 2>&1 &
done
exit 0
SH
chmod 0755 "$OVL/etc/local.d/10-bdr-net.start"

# Reloj: la ISO no trae cliente de hora y el RTC puede venir sin poner (VM
# nueva, pila agotada). S3 firma con la hora local y rechaza desfases >15 min.
# Se sincroniza en segundo plano (no retrasa el arranque ni el banner) contra
# bdr.ntp= o pool.ntp.org, reintentando mientras DHCP/resolv.conf arrancan.
cat > "$OVL/etc/local.d/11-bdr-clock.start" <<'SH'
#!/bin/sh
srv=""
for tok in $(cat /proc/cmdline 2>/dev/null); do
  case "$tok" in
    bdr.ntp=*) srv=${tok#bdr.ntp=} ;;
    bdr.ntp_server=*) srv=${tok#bdr.ntp_server=} ;;
    bdr.ntpserver=*) srv=${tok#bdr.ntpserver=} ;;
  esac
done
if [ -z "$srv" ]; then srv=pool.ntp.org; fi
if ! command -v ntpd >/dev/null 2>&1; then exit 0; fi
(
  i=0
  while [ "$i" -lt 15 ]; do
    if ntpd -n -q -p "$srv" >/dev/null 2>&1; then
      echo "bdr-clock: reloj sincronizado con $srv" > /dev/ttyS0 2>/dev/null || true
      exit 0
    fi
    i=$((i+1))
    sleep 2
  done
  echo "bdr-clock: sin NTP alcanzable ($srv); usa la opcion 5 del asistente" > /dev/ttyS0 2>/dev/null || true
) &
exit 0
SH
chmod 0755 "$OVL/etc/local.d/11-bdr-clock.start"

# Señal de verificación automática de arranque para tests en QEMU (puerto serie ttyS0).
cat > "$OVL/etc/local.d/99-bdr-ready.start" <<'SH'
#!/bin/sh
export PATH="/opt/bdr/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export LD_LIBRARY_PATH="/opt/bdr/lib:/usr/lib:/lib"
if [ -c /dev/ttyS0 ]; then
  ver=$(/opt/bdr/bin/bdr-agent version 2>&1 || echo "ERR")
  lsb=$(lsblk --version 2>&1 || echo "ERR")
  sgd=$(sgdisk --version 2>&1 | head -n 1 || echo "ERR")
  efi=$(efibootmgr --version 2>&1 || echo "ERR")
  ntf=$(ntfs-3g --version 2>&1 | head -n 1 || echo "ERR")
  sfd=$(sfdisk --version 2>&1 | head -n 1 || echo "ERR")
  r2f=$(resize2fs -V 2>&1 | head -n 1 || echo "ERR")
  ntr=$(ntfsresize --version 2>&1 | head -n 1 || echo "ERR")
  rsy=$(rsync --version 2>&1 | head -n 1 || echo "ERR")
  # NetBird (opción 4 del asistente): binario, su dependencia openresolv y
  # los módulos del kernel que necesita (túnel wireguard y firewall nftables
  # por netlink; sin nf_tables `netbird up` falla al no haber iptables).
  nbv=$(/opt/bdr/bin/netbird version 2>&1 || echo "ERR")
  rsv=$(resolvconf --version 2>&1 | head -n 1 || echo "ERR")
  if modprobe wireguard >/dev/null 2>&1; then wg=ok; else wg=ERR; fi
  if modprobe nf_tables >/dev/null 2>&1; then nft=ok; else nft=ERR; fi
  if modprobe fuse >/dev/null 2>&1; then fse=ok; else fse=ERR; fi
  if modprobe nbd max_part=16 >/dev/null 2>&1; then nbd=ok; else nbd=ERR; fi
  printf "\nBDR_RESCUE_BOOT_OK agent=%s | %s | %s | %s | %s | %s | %s | %s | %s | netbird=%s | resolvconf=%s | wireguard=%s | nf_tables=%s | fuse=%s | nbd=%s\n" \
    "$ver" "$lsb" "$sgd" "$efi" "$ntf" "$sfd" "$r2f" "$ntr" "$rsy" "$nbv" "$rsv" "$wg" "$nft" "$fse" "$nbd" > /dev/ttyS0 2>/dev/null || true
fi
exit 0
SH
chmod 0755 "$OVL/etc/local.d/99-bdr-ready.start"

echo "bdr-rescue" > "$OVL/etc/hostname"

cat > "$OVL/etc/motd" <<EOF

  BDR Rescue Environment v${VERSION}
  Ejecuta 'bdr-agent rescue' para abrir el asistente de restauracion bare-metal.

EOF

cat > "$OVL/root/LEEME.txt" <<EOF
BDR Rescue Environment v${VERSION}
==================================

Comandos principales:
  bdr-agent rescue       Abre el asistente guiado (con codigo BDR o modo Break-Glass)
  bdr-agent clone        Clonado directo disco a disco (opcion 6 del asistente)
  lsblk                  Lista los discos fisicos detectados
  ip addr                Muestra las tarjetas de red e IPs asignadas
  netbird status         Estado de la malla NetBird (union por setup key: opcion 4 del asistente)
  bdr-netbird-log        Salida del daemon NetBird para diagnostico

Consolas disponibles:
  Alt+F1 (tty1)          Asistente interactivo BDR Rescue
  Alt+F2 / Alt+F3        Consolas root de diagnostico
EOF

cat > "$OVL/etc/inittab" <<'EOF'
::sysinit:/sbin/openrc sysinit
::sysinit:/sbin/openrc boot
::wait:/sbin/openrc default

tty1::respawn:/opt/bdr/bin/bdr-rescue-tty
tty2::respawn:/bin/ash -l
tty3::respawn:/bin/ash -l
tty4::askfirst:/bin/ash -l
ttyS0::respawn:/sbin/getty -L 115200 ttyS0 vt100

::ctrlaltdel:/sbin/reboot
::shutdown:/sbin/openrc shutdown
EOF

for svc in devfs dmesg mdev hwdrivers modloop; do
  ln -sf "/etc/init.d/$svc" "$OVL/etc/runlevels/sysinit/$svc"
done
for svc in modules sysctl hostname bootmisc; do
  ln -sf "/etc/init.d/$svc" "$OVL/etc/runlevels/boot/$svc"
done
ln -sf "/etc/init.d/local" "$OVL/etc/runlevels/default/local"
for svc in mount-ro killprocs; do
  ln -sf "/etc/init.d/$svc" "$OVL/etc/runlevels/shutdown/$svc"
done

python3 - "$OVL" "$ISO_ROOT/bdr-rescue.apkovl.tar.gz" <<'PY'
import os, sys, tarfile

src_dir, out_tar = sys.argv[1], sys.argv[2]

def reset_owner(ti):
    ti.uid = 0
    ti.gid = 0
    ti.uname = "root"
    ti.gname = "root"
    return ti

with tarfile.open(out_tar, "w:gz", format=tarfile.GNU_FORMAT) as tf:
    for entry in sorted(os.listdir(src_dir)):
        tf.add(os.path.join(src_dir, entry), arcname=entry, filter=reset_owner)
PY

# 3. Configurar menús de arranque UEFI (GRUB) y BIOS (Syslinux/Isolinux).
BOOT_MODULES="loop,squashfs,fuse,nbd,ntfs3,sd-mod,usb-storage,sr_mod,cdrom,nvme,ahci,virtio_blk,virtio_scsi,virtio_net"

cat > "$ISO_ROOT/boot/grub/grub.cfg" <<EOF
set timeout=3
set default=0

menuentry "BDR Rescue v${VERSION} - Restaurar equipo completo" {
	linux	/boot/vmlinuz-lts modules=${BOOT_MODULES} quiet
	initrd	/boot/initramfs-lts
}

menuentry "BDR Rescue v${VERSION} - Consola de diagnostico (shell root)" {
	linux	/boot/vmlinuz-lts modules=${BOOT_MODULES} bdr.mode=shell quiet
	initrd	/boot/initramfs-lts
}
EOF

cat > "$ISO_ROOT/boot/syslinux/syslinux.cfg" <<EOF
TIMEOUT 30
PROMPT 1
DEFAULT bdr

LABEL bdr
MENU LABEL BDR Rescue v${VERSION} - Restaurar equipo completo
KERNEL /boot/vmlinuz-lts
INITRD /boot/initramfs-lts
FDTDIR /boot/dtbs-lts
APPEND modules=${BOOT_MODULES} quiet

LABEL shell
MENU LABEL BDR Rescue v${VERSION} - Consola de diagnostico
KERNEL /boot/vmlinuz-lts
INITRD /boot/initramfs-lts
FDTDIR /boot/dtbs-lts
APPEND modules=${BOOT_MODULES} bdr.mode=shell quiet
EOF

cat > "$ISO_ROOT/README-BDR.txt" <<EOF
BDR Rescue ISO v${VERSION} (x86_64 BIOS + UEFI Hybrid)
======================================================
Graba esta imagen en un pendrive USB (Balena Etcher, Ventoy, Rufus en modo DD o dd)
o montala como unidad virtual en iDRAC / iLO / IPMI / Proxmox / VMware / VirtualBox.

Al arrancar se iniciara automaticamente el asistente de restauracion bare-metal.

Servidor solo alcanzable por NetBird: opcion 4 del asistente (setup key) o parametro
de kernel bdr.netbird_key=<clave> para unirse a la malla antes de canjear el codigo.

Reloj desviado (S3 rechaza con "difference between the request time"): opcion 5 del
asistente, o parametro de kernel bdr.ntp=<servidor NTP>. La ISO intenta pool.ntp.org
al arrancar y, antes de canjear el codigo, ajusta el reloj con la hora del servidor BDR.

Verificacion SHA-256 tras escribir: pulsa ESC durante el proceso para omitirla. El
resumen final indica si el disco se verifico o si la verificacion se omitio.

Clonado disco a disco (Disco A -> Disco B): opcion 6 del asistente o
'bdr-agent clone --source /dev/sda --target /dev/sdb'. Permite mantener el
esquema exacto, ajustar proporcionalmente (ampliar o reducir), expandir solo la
ultima particion o personalizar el tamano de cada particion.
EOF

mkdir -p "$(dirname "$OUT_ISO")"
rm -f "$OUT_ISO"

# 4. Generar ISO9660 híbrida de SESIÓN ÚNICA desde cero (idéntica arquitectura a mkimg.base.sh de Alpine).
echo "== empaquetando ISO hibrida de sesion unica (BIOS + UEFI) en ${OUT_ISO}..."
xorriso -as mkisofs \
  -quiet \
  -o "$OUT_ISO" \
  -V "$VOL_ID" \
  -J -R -l \
  -b boot/syslinux/isolinux.bin \
  -c boot/syslinux/boot.cat \
  -no-emul-boot \
  -boot-load-size 4 \
  -boot-info-table \
  -isohybrid-mbr "$ISO_ROOT/boot/syslinux/isohdpfx.bin" \
  -eltorito-alt-boot \
  -e boot/grub/efi.img \
  -no-emul-boot \
  -isohybrid-gpt-basdat \
  "$ISO_ROOT"

ls -lh "$OUT_ISO"
echo "ISO generada correctamente: $OUT_ISO"
