---
title: Gestores de paquetes (Chocolatey y Homebrew)
description: Instala, enrola, actualiza y ejecuta bdr-agent y bdrctl en Windows, macOS y Linux usando Chocolatey y Homebrew.
sidebar:
  order: 4
---

Además de los instaladores *one-liner* de un solo uso del panel, BDR publica paquetes oficiales para **Chocolatey** (Windows) y **Homebrew** (macOS y Linux). En estas instalaciones el gestor de paquetes es la fuente de verdad de la versión.

| Canal | Paquetes | Plataformas | Gestor de servicio |
|---|---|---|---|
| Chocolatey (`community.chocolatey.org`) | `bdr-agent` | Windows (`amd64`) | Windows SCM (`bdr-agent`) |
| Tap de Homebrew (`juansoler/bdr`) | `bdr-agent`, `bdrctl` | macOS (`amd64`, `arm64`) · Linux (`amd64`, `arm64`, `armv7`) | `brew services` (launchd / systemd) |

## Windows — Chocolatey

Ejecuta PowerShell **como administrador**.

### Instalar y enrolar en un paso

Genera un token de enrolamiento de un solo uso en el panel (**Equipos → Añadir equipo**) y pasa `/Server` y `/Token` como parámetros del paquete:

```powershell
choco install bdr-agent --params "'/Server:https://bdr.ejemplo /Token:<TOKEN>'"
```

Con fijación opcional de huella mTLS del servidor:

```powershell
choco install bdr-agent --params "'/Server:https://bdr.ejemplo /Token:<TOKEN> /Fingerprint:sha256:<HEX>'"
```

### Instalar solo el binario y enrolar después

Si ejecutas `choco install bdr-agent` sin parámetros, descarga `bdr-agent.exe` en `C:\Program Files\BDR\bdr-agent.exe`, crea el servicio Windows `bdr-agent` (con recuperación automática del SCM y `BDR_NO_SELFUPDATE=1`) e imprime las instrucciones de enrolamiento:

```powershell
choco install bdr-agent
& "C:\Program Files\BDR\bdr-agent.exe" register --server https://bdr.ejemplo --token <TOKEN> --data-dir "C:\ProgramData\BDR"
Start-Service bdr-agent
```

### Actualizaciones y desinstalación

```powershell
# Actualizar: para el servicio bdr-agent, reemplaza el binario, conserva C:\ProgramData\BDR y rearranca
choco upgrade bdr-agent

# Desinstalar: detiene y elimina el servicio y el binario, conserva C:\ProgramData\BDR
choco uninstall bdr-agent
```

:::caution[Reejecutar en un equipo ya enrolado]
Si `C:\ProgramData\BDR\agent.json` ya existe, el instalador de Chocolatey conserva el enrolamiento y la identidad mTLS existentes para no crear equipos duplicados en el panel. Usa **Reconectar** en la ficha del equipo para mover un agente existente, o define `$env:BDR_FORCE_REENROLL = '1'` solo si quieres un enrolamiento nuevo de forma intencionada.
:::

## macOS y Linux — Homebrew

El tap oficial `juansoler/bdr` publica las fórmulas de `bdr-agent` y `bdrctl`.

### Instalar `bdrctl` (CLI del plano de control)

```bash
brew install juansoler/bdr/bdrctl
bdrctl version
```

### Instalar, enrolar y arrancar `bdr-agent`

Genera un token de un solo uso en el panel (**Equipos → Añadir equipo**) y ejecuta:

```bash
brew install juansoler/bdr/bdr-agent
bdr-agent register --server https://bdr.ejemplo --token <TOKEN> --data-dir "$(brew --prefix)/var/bdr"
brew services start juansoler/bdr/bdr-agent
```

### Actualizaciones y desinstalación

```bash
# Actualizar agente y CLI
brew update
brew upgrade bdr-agent bdrctl
brew services restart juansoler/bdr/bdr-agent

# Desinstalar (conserva $(brew --prefix)/var/bdr)
brew services stop juansoler/bdr/bdr-agent
brew uninstall juansoler/bdr/bdr-agent
```

## Seguridad y control de versiones (`BDR_NO_SELFUPDATE=1`)

- **Sin binarios embebidos:** ni Chocolatey ni Homebrew incluyen binarios dentro del paquete. Cada instalación descarga el binario oficial de la release de GitHub correspondiente y verifica su **SHA-256** contra el `SHA256SUMS` de esa release.
- **Auto-actualización desactivada:** tanto el servicio Windows de Chocolatey (`HKLM\SYSTEM\CurrentControlSet\Services\bdr-agent\Environment`) como el bloque `service` de Homebrew fijan `BDR_NO_SELFUPDATE=1`. El agente ignora las ofertas de auto-actualización del plano de control para que las versiones avancen únicamente mediante `choco upgrade` o `brew upgrade`.
- **Avisos en el panel activos:** el panel sigue mostrando cuando la versión del agente difiere de la del servidor para que sepas cuándo actualizar con tu gestor de paquetes.

## Páginas relacionadas

- [Añade un equipo y lanza tu primera copia de seguridad](/bdr/docs/es/quick-start/first-backup/)
- [Referencia de configuración del agente](/bdr/docs/es/reference/agent-config/)
- [Referencia de la CLI `bdrctl`](/bdr/docs/es/reference/cli/)
- [Actualizaciones y canal de releases](/bdr/docs/es/deployment/upgrades/)
