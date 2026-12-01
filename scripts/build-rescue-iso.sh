#!/usr/bin/env bash
# =============================================================================
# build-rescue-iso.sh — construye la ISO oficial híbrida BIOS+UEFI bdr-rescue.
#
# Toma como base verificada alpine-standard-3.21.3-x86_64.iso (kernel linux-lts
# completo con drivers físicos NVMe/SATA/RAID/VirtIO/NICs), inyecta un overlay
# apkovl con bdr-agent, utilidades de particionado/arranque extraídas de Alpine
# v3.21 (lsblk, sgdisk, efibootmgr, ntfs-3g, parted) y auto-inicio en tty1 del
# asistente `bdr-agent rescue`, y reempaqueta con `xorriso -boot_image any replay`
# preservando intactos los sectores de arranque MBR isohybrid + El Torito UEFI.
#
# Uso:
#   ./scripts/build-rescue-iso.sh <version> <ruta-bdr-agent-linux-amd64> <salida.iso>
# =============================================================================
set -euo pipefail

VERSION=${1:?versión requerida, p. ej. 0.18.0}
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

CACHE_DIR="${BDR_ISO_CACHE_DIR:-${TMPDIR:-/tmp}/bdr-iso-cache}"
mkdir -p "$CACHE_DIR"
BASE_ISO="$CACHE_DIR/$ALPINE_ISO_NAME"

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
  echo "== descargando $ALPINE_ISO_NAME…"
  curl -fsSL "$ALPINE_ISO_URL" -o "$BASE_ISO.part"
  if ! verify_sha256 "$BASE_ISO.part" "$ALPINE_ISO_SHA256"; then
    rm -f "$BASE_ISO.part"
    echo "error: SHA-256 de $ALPINE_ISO_NAME no coincide con el valor fijado" >&2
    exit 1
  fi
  mv "$BASE_ISO.part" "$BASE_ISO"
fi

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

OVL="$WORK/ovl"
APK_DL="$WORK/apks"
mkdir -p "$OVL/usr/local/bin" "$OVL/etc/local.d" "$OVL/etc/runlevels/sysinit" \
         "$OVL/etc/runlevels/boot" "$OVL/etc/runlevels/default" "$OVL/etc/runlevels/shutdown" \
         "$OVL/root" "$APK_DL"

# 1. Resolver y desempaquetar herramientas de particionado, UEFI y NTFS desde Alpine v3.21.
echo "== resolviendo paquetes auxiliares Alpine ($ALPINE_BRANCH)…"
python3 - "$ALPINE_MIRROR" "$APK_DL" <<'PY'
import io, os, sys, tarfile, urllib.request

mirror, out_dir = sys.argv[1], sys.argv[2]
repos = ["main", "community"]
wanted_roots = ["lsblk", "gptfdisk", "efibootmgr", "ntfs-3g", "parted"]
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
    dst = os.path.join(out_dir, fname)
    with urllib.request.urlopen(url, timeout=60) as r, open(dst, "wb") as fh:
        fh.write(r.read())
    print(f"  + {fname}")
PY

APK_UNPACK="$WORK/apk_unpack"
mkdir -p "$APK_UNPACK"
for apk in "$APK_DL"/*.apk; do
  if [[ -f "$apk" ]]; then
    gzip -dc "$apk" 2>/dev/null | tar -xf - -C "$APK_UNPACK" 2>/dev/null || true
  fi
done
rm -f "$APK_UNPACK"/.PKGINFO "$APK_UNPACK"/.SIGN* "$APK_UNPACK"/.post-* "$APK_UNPACK"/.pre-* "$APK_UNPACK"/.trigger
# Copiar solo usr/, sbin/ y lib/ de las herramientas auxiliares sin pisar busybox/musl.
for sub in usr sbin lib; do
  if [[ -d "$APK_UNPACK/$sub" ]]; then
    mkdir -p "$OVL/$sub"
    cp -R "$APK_UNPACK/$sub/." "$OVL/$sub/"
  fi
done
rm -f "$OVL/sbin/init" "$OVL/lib"/ld-musl* "$OVL/lib"/libc.musl*

# 2. Instalar bdr-agent y scripts de arranque automático del asistente en tty1.
cp "$AGENT_BIN" "$OVL/usr/local/bin/bdr-agent"
chmod 0755 "$OVL/usr/local/bin/bdr-agent"

cat > "$OVL/usr/local/bin/bdr-rescue-tty" <<'SH'
#!/bin/sh
export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
export TERM="${TERM:-linux}"

if grep -qw "bdr.mode=shell" /proc/cmdline 2>/dev/null; then
  clear
  echo "  Consola de diagnostico BDR Rescue (ejecuta 'bdr-agent rescue' para abrir el asistente)"
  exec /bin/ash -l
fi

# Esperar brevemente hasta que alguna interfaz obtenga IP por DHCP para mostrarla en cabecera.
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

/usr/local/bin/bdr-agent rescue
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
chmod 0755 "$OVL/usr/local/bin/bdr-rescue-tty"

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
  lsblk                  Lista los discos fisicos detectados
  ip addr                Muestra las tarjetas de red e IPs asignadas

Consolas disponibles:
  Alt+F1 (tty1)          Asistente interactivo BDR Rescue
  Alt+F2 / Alt+F3        Consolas root de diagnostico
EOF

cat > "$OVL/etc/inittab" <<'EOF'
::sysinit:/sbin/openrc sysinit
::sysinit:/sbin/openrc boot
::wait:/sbin/openrc default

tty1::respawn:/usr/local/bin/bdr-rescue-tty
tty2::respawn:/bin/ash -l
tty3::respawn:/bin/ash -l
tty4::askfirst:/bin/ash -l
ttyS0::respawn:/sbin/getty -L 115200 ttyS0 vt100

::ctrlaltdel:/sbin/reboot
::shutdown:/sbin/openrc shutdown
EOF

# Enlaces de servicios OpenRC necesarios cuando existe un apkovl en el medio.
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

# 3. Empaquetar bdr-rescue.apkovl.tar.gz con propietario root:root (0:0) portable.
APKOVL="$WORK/bdr-rescue.apkovl.tar.gz"
python3 - "$OVL" "$APKOVL" <<'PY'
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

# 4. Menús de arranque BIOS (Syslinux) y UEFI (GRUB).
cat > "$WORK/grub.cfg" <<EOF
set timeout=3
set default=0

menuentry "BDR Rescue v${VERSION} - Restaurar equipo completo (Asistente)" {
    linux /boot/vmlinuz-lts modules=loop,squashfs,sd-mod,usb-storage,nvme quiet
    initrd /boot/initramfs-lts
}

menuentry "BDR Rescue v${VERSION} - Consola de diagnostico (shell root)" {
    linux /boot/vmlinuz-lts modules=loop,squashfs,sd-mod,usb-storage,nvme bdr.mode=shell quiet
    initrd /boot/initramfs-lts
}
EOF

cat > "$WORK/syslinux.cfg" <<EOF
TIMEOUT 30
PROMPT 1
DEFAULT bdr-rescue

LABEL bdr-rescue
    MENU LABEL BDR Rescue v${VERSION} - Restaurar equipo completo
    LINUX /boot/vmlinuz-lts
    INITRD /boot/initramfs-lts
    APPEND modules=loop,squashfs,sd-mod,usb-storage,nvme quiet

LABEL bdr-shell
    MENU LABEL BDR Rescue v${VERSION} - Consola de diagnostico
    LINUX /boot/vmlinuz-lts
    INITRD /boot/initramfs-lts
    APPEND modules=loop,squashfs,sd-mod,usb-storage,nvme bdr.mode=shell quiet
EOF

cat > "$WORK/README-BDR.txt" <<EOF
BDR Rescue ISO v${VERSION} (x86_64 BIOS + UEFI Hybrid)
======================================================
Graba esta imagen en un pendrive USB (Rufus en modo DD, Balena Etcher, Ventoy o dd)
o montala como unidad virtual en iDRAC / iLO / IPMI / Proxmox / VMware.

Al arrancar se iniciara automaticamente el asistente de restauracion bare-metal.
EOF

# Localizar rutas exactas de grub.cfg y syslinux.cfg dentro de la ISO base.
GRUB_PATHS=$(xorriso -indev "$BASE_ISO" -find / -name "grub.cfg" 2>/dev/null | grep '^/' || true)
SYSLINUX_PATHS=$(xorriso -indev "$BASE_ISO" -find / -name "syslinux.cfg" 2>/dev/null | grep '^/' || true)

mkdir -p "$(dirname "$OUT_ISO")"
rm -f "$OUT_ISO"

MAP_ARGS=(
  -map "$APKOVL" /bdr-rescue.apkovl.tar.gz
  -map "$WORK/README-BDR.txt" /README-BDR.txt
)
for gp in $GRUB_PATHS; do
  MAP_ARGS+=(-map "$WORK/grub.cfg" "$gp")
done
for sp in $SYSLINUX_PATHS; do
  MAP_ARGS+=(-map "$WORK/syslinux.cfg" "$sp")
done

echo "== generando ISO híbrida BIOS+UEFI en $OUT_ISO…"
xorriso \
  -abort_on FAILURE \
  -overwrite on \
  -indev "$BASE_ISO" \
  -outdev "$OUT_ISO" \
  "${MAP_ARGS[@]}" \
  -boot_image any replay \
  -commit >/dev/null

ls -lh "$OUT_ISO"
echo "ISO generada correctamente: $OUT_ISO"
