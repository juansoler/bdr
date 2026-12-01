# Medio Oficial de Rescate (`bdr-rescue-amd64.iso`)

`bdr-rescue-amd64.iso` es la imagen híbrida **BIOS + UEFI** publicada en cada release de BDR para restaurar equipos completos (*bare-metal*) en hardware nuevo o máquinas virtuales vacías.

## Cómo se obtiene

1. **Desde el panel web de `bdr-control`**:
   - En **Puntos de recuperación (`/restore-points`)** → botón **«Restaurar»** sobre cualquier punto de imagen completa.
   - En **Equipos (`/agents`)** → botón **«Medio de rescate (ISO)»**.
   - En **Sistema (`/settings` → Copia)** → sección **«Medio de arranque Bare-Metal»**.
   - Si el administrador deposita `bdr-rescue-amd64.iso` dentro de `--downloads-dir` (`/opt/bdr/agents/bdr-rescue-amd64.iso`), el servidor la entrega directamente en red local (entornos *air-gapped*); si no, redirige a la release oficial de GitHub de la misma versión.
2. **Directamente desde GitHub Releases**:
   - `https://github.com/juansoler/bdr/releases/latest/download/bdr-rescue-amd64.iso` (verificable contra `SHA256SUMS` y `latest.json` firmado con Ed25519).

## Construcción reproducible en local

Requisitos: `bash`, `python3`, `curl`, `gzip`, `tar`, `xorriso` y el binario compilado `bdr-agent` para `linux/amd64`.

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
  -o dist/bdr-agent-linux-amd64 ./apps/agent/cmd/bdr-agent

./scripts/build-rescue-iso.sh 0.18.0 dist/bdr-agent-linux-amd64 dist/bdr-rescue-amd64.iso
```
