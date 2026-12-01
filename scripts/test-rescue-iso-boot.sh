#!/usr/bin/env bash
# =============================================================================
# test-rescue-iso-boot.sh — verifica el arranque real de bdr-rescue-amd64.iso
# en QEMU tanto en modo Legacy BIOS como en modo UEFI (EDK2 / OVMF), llegando
# hasta espacio de usuario (OpenRC default + ejecución real de bdr-agent y lsblk).
# =============================================================================
set -euo pipefail

ISO=${1:?uso: test-rescue-iso-boot.sh <ruta.iso>}
if [[ ! -f "$ISO" ]]; then
  echo "error: no existe $ISO" >&2
  exit 1
fi
if ! command -v qemu-system-x86_64 >/dev/null 2>&1; then
  echo "error: falta qemu-system-x86_64" >&2
  exit 1
fi

OVMF_CODE=""
for cand in \
  /usr/share/OVMF/OVMF_CODE_4M.fd \
  /usr/share/OVMF/OVMF_CODE.fd \
  /usr/share/ovmf/OVMF.fd \
  /opt/homebrew/share/qemu/edk2-x86_64-code.fd \
  /usr/local/share/qemu/edk2-x86_64-code.fd; do
  if [[ -f "$cand" ]]; then
    OVMF_CODE="$cand"
    break
  fi
done
if [[ -z "$OVMF_CODE" ]]; then
  echo "error: no se encontró firmware UEFI OVMF/EDK2" >&2
  exit 1
fi

ACCEL_ARGS=(-cpu max)
MAX_WAIT=120
if [[ -w /dev/kvm ]]; then
  ACCEL_ARGS=(-accel kvm -cpu host)
  MAX_WAIT=60
fi

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

run_boot_case() {
  local name="$1"
  shift
  local log="$TMP/$name.log"
  : > "$log"
  echo "== probando arranque [$name] (timeout ${MAX_WAIT}s)…"

  qemu-system-x86_64 \
    "${ACCEL_ARGS[@]}" \
    -m 1024 \
    -smp 2 \
    -display none \
    -no-reboot \
    -serial "file:$log" \
    "$@" >/dev/null 2>&1 &
  local qpid=$!

  local elapsed=0
  local ok=0
  while (( elapsed < MAX_WAIT )); do
    if grep -q "BDR_RESCUE_BOOT_OK" "$log" 2>/dev/null; then
      ok=1
      break
    fi
    if ! kill -0 "$qpid" 2>/dev/null; then
      break
    fi
    sleep 1
    elapsed=$((elapsed + 1))
  done

  kill "$qpid" 2>/dev/null || true
  wait "$qpid" 2>/dev/null || true

  if (( ok == 1 )); then
    local line
    line=$(grep "BDR_RESCUE_BOOT_OK" "$log" | head -n 1 | tr -d '\r')
    if [[ "$line" == *"not found"* || "$line" == *"ERR"* || "$line" == *"Error loading shared library"* ]]; then
      echo "   ✗ [$name] Arrancó pero faltan herramientas en el entorno: $line" >&2
      exit 1
    fi
    echo "   ✓ [$name] OK en ${elapsed}s → $line"
  else
    echo "   ✗ [$name] FALLÓ tras ${elapsed}s. Últimas líneas de serie:" >&2
    tail -n 40 "$log" >&2 || true
    exit 1
  fi
}

# 1. Legacy BIOS desde CD-ROM virtual (Isolinux El Torito).
run_boot_case "bios-cdrom" \
  -cdrom "$ISO" -boot d

# 2. UEFI (OVMF/EDK2) desde CD-ROM virtual (El Torito EFI).
run_boot_case "uefi-cdrom" \
  -drive "if=pflash,format=raw,readonly=on,file=$OVMF_CODE" \
  -cdrom "$ISO" -boot d

# 3. UEFI (OVMF/EDK2) arrancando la ISO como disco USB/bloque híbrido (GPT/MBR isohybrid).
cp "$ISO" "$TMP/usb-stick.raw"
run_boot_case "uefi-usb-hybrid" \
  -drive "if=pflash,format=raw,readonly=on,file=$OVMF_CODE" \
  -drive "file=$TMP/usb-stick.raw,format=raw,if=virtio"

echo "== todos los tests de arranque de la ISO pasaron (BIOS CD, UEFI CD y UEFI USB híbrido)"
