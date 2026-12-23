#!/usr/bin/env bash
# =============================================================================
# create-lxc.sh — Crea un contenedor LXC con BDR Self-Hosted (bdr-control)
# directamente desde el shell de un nodo Proxmox VE.
#
# Uso (como root en el host Proxmox VE):
#   curl -fsSL https://raw.githubusercontent.com/juansoler/bdr/main/packaging/proxmox-lxc/create-lxc.sh -o /tmp/bdr-lxc.sh
#   less /tmp/bdr-lxc.sh
#   bash /tmp/bdr-lxc.sh
#
# Variables opcionales (entorno):
#   BDR_CT_ID        ID del contenedor (por defecto: siguiente libre via pvesh)
#   BDR_CT_HOSTNAME  hostname (por defecto: bdr-control)
#   BDR_CT_CORES     CPUs (por defecto: 2)
#   BDR_CT_RAM       RAM en MiB (por defecto: 2048)
#   BDR_CT_DISK      disco en GiB (por defecto: 16)
#   BDR_CT_STORAGE   storage de rootfs (por defecto: local-lvm)
#   BDR_CT_TEMPLATE_STORAGE storage de plantillas (por defecto: local)
#   BDR_CT_BRIDGE    bridge de red (por defecto: vmbr0)
#   BDR_CT_IP        IP CIDR (por defecto: dhcp)
#   BDR_CT_GW        gateway (solo si IP estática)
#   BDR_VERSION      versión de BDR (por defecto: latest)
# =============================================================================
set -euo pipefail

[[ $EUID -eq 0 ]] || { echo "ejecuta como root en el host Proxmox VE" >&2; exit 1; }
command -v pct >/dev/null 2>&1 || { echo "este script debe ejecutarse en un nodo Proxmox VE (falta pct)" >&2; exit 1; }
command -v pveam >/dev/null 2>&1 || { echo "falta pveam" >&2; exit 1; }

CT_ID="${BDR_CT_ID:-$(pvesh get /cluster/nextid)}"
CT_HOST="${BDR_CT_HOSTNAME:-bdr-control}"
CT_CORES="${BDR_CT_CORES:-2}"
CT_RAM="${BDR_CT_RAM:-2048}"
CT_DISK="${BDR_CT_DISK:-16}"
CT_STORAGE="${BDR_CT_STORAGE:-local-lvm}"
TMPL_STORAGE="${BDR_CT_TEMPLATE_STORAGE:-local}"
CT_BRIDGE="${BDR_CT_BRIDGE:-vmbr0}"
CT_IP="${BDR_CT_IP:-dhcp}"
CT_GW="${BDR_CT_GW:-}"
BDR_VERSION="${BDR_VERSION:-}"

echo "== actualizando catálogo de plantillas LXC (Debian 12)…"
pveam update >/dev/null
TMPL="$(pveam available -section system | awk '/debian-12-standard_/ {print $2}' | sort -V | tail -1)"
[[ -n "$TMPL" ]] || { echo "no se encontró la plantilla debian-12-standard en pveam" >&2; exit 1; }
if ! pveam list "$TMPL_STORAGE" | grep -q "$TMPL"; then
  echo "== descargando ${TMPL} en ${TMPL_STORAGE}…"
  pveam download "$TMPL_STORAGE" "$TMPL"
fi

NET="name=eth0,bridge=${CT_BRIDGE},ip=${CT_IP}"
if [[ -n "$CT_GW" && "$CT_IP" != "dhcp" ]]; then
  NET="${NET},gw=${CT_GW}"
fi

echo "== creando LXC ${CT_ID} (${CT_HOST}: ${CT_CORES} vCPU, ${CT_RAM} MiB RAM, ${CT_DISK} GiB en ${CT_STORAGE})…"
pct create "$CT_ID" "${TMPL_STORAGE}:vztmpl/${TMPL}" \
  --hostname "$CT_HOST" \
  --cores "$CT_CORES" \
  --memory "$CT_RAM" \
  --swap 512 \
  --rootfs "${CT_STORAGE}:${CT_DISK}" \
  --net0 "$NET" \
  --unprivileged 1 \
  --features nesting=1 \
  --onboot 1 \
  --start 1

echo "== esperando red en el contenedor ${CT_ID}…"
CT_ADDR=""
for _ in $(seq 1 30); do
  CT_ADDR="$(pct exec "$CT_ID" -- hostname -I 2>/dev/null | awk '{print $1}' || true)"
  if [[ -n "$CT_ADDR" ]]; then break; fi
  sleep 2
done
[[ -n "$CT_ADDR" ]] || { echo "no se obtuvo IP en el contenedor ${CT_ID}; revisa DHCP/red" >&2; exit 1; }

echo "== instalando dependencias y bdr-control dentro del LXC ${CT_ID} (${CT_ADDR})…"
INSTALL_ARGS="--public-host ${CT_ADDR}"
if [[ -n "$BDR_VERSION" ]]; then
  INSTALL_ARGS="${INSTALL_ARGS} --version ${BDR_VERSION}"
fi
pct exec "$CT_ID" -- env DEBIAN_FRONTEND=noninteractive bash -c "
  set -euo pipefail
  apt-get update -qq
  apt-get install -y -qq --no-install-recommends curl ca-certificates openssl
  curl -fsSL https://github.com/juansoler/bdr/releases/latest/download/install-linux.sh -o /tmp/bdr-install.sh
  bash /tmp/bdr-install.sh ${INSTALL_ARGS}
  rm -f /tmp/bdr-install.sh
"

echo ""
echo "== BDR Self-Hosted (bdr-control) instalado en LXC ${CT_ID} =="
echo "   Panel web:    http://${CT_ADDR}:8080"
echo "   Admin token:  pct exec ${CT_ID} -- grep '^BDR_ADMIN_TOKEN=' /etc/bdr/bdr.env"
echo "   Actualizar:   desde el panel ('Update now') o re-ejecutando install-linux.sh dentro del LXC"
