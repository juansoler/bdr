---
title: Instala el servidor desde el binario
description: "Instala el servidor de BDR de forma nativa en Linux, macOS o Windows con el instalador firmado: un binario, panel embebido y un servicio persistente."
sidebar:
  order: 2
---

Si prefieres no usar contenedores, cada release publica un instalador nativo
por plataforma. Monta el mismo servidor que el [stack de Docker](/bdr/docs/es/quick-start/docker/):
un único binario `bdr-control` con el panel web embebido, el binario de Kopia
incluido y un servicio del sistema que mantiene todo en marcha entre reinicios.

## Requisitos

- Linux (amd64, arm64 o arm), macOS o Windows, con permisos de root o
  administrador.
- Conectividad de red desde los agentes.

| Puerto | Uso |
|---|---|
| TCP `8080` | Panel web y API REST |
| TCP `8443` | Listener de agentes (mTLS) |
| TCP `51515` | Kopia Repository Server (opcional) |

En producción, pon TLS delante del panel: el stack de Compose trae Caddy para
eso, mientras que en una instalación nativa termina TLS con tu propio proxy
inverso. El checklist está en la [guía de producción](/bdr/docs/es/deployment/production/).

## Linux y macOS

Descarga el instalador, revísalo y ejecútalo — dos pasos separados:

```bash
curl -fsSL https://github.com/juansoler/bdr/releases/latest/download/install-linux.sh -o install.sh
less install.sh          # always review before running
sudo bash install.sh
```

:::caution[Descarga a fichero y ejecuta]
No colapses los pasos. `bash <(curl …)` con sudo falla porque sudo cierra los
descriptores de fichero extra, y `curl … | bash` con sudo enmascara los errores
de descarga tras un confuso `curl: (23)`. Guardar el script en un fichero te
permite además leerlo con `less` antes de ejecutarlo.
:::

## Windows

En PowerShell, como administrador:

```powershell
irm https://github.com/juansoler/bdr/releases/latest/download/install-windows.ps1 -OutFile install-windows.ps1
notepad install-windows.ps1
.\install-windows.ps1
```

Descarga, revisa el script en el editor y ejecútalo desde la misma consola.

## Qué hace el instalador

- Instala el binario `bdr-control` — en Linux el layout queda bajo
  `/opt/bdr/bin`, con el usuario del servicio como propietario, para que las
  actualizaciones puedan reemplazar el binario renombrando ficheros.
- Genera los secretos del servidor (Linux y macOS: `/etc/bdr/bdr.env`).
- Inicializa el repositorio Kopia una sola vez; el paso es idempotente, así que
  relanzar el instalador no recrea ni reinicia el repositorio.
- Exporta `BDR_KOPIA_KIND` y `BDR_KOPIA_REPO_PATH` en el entorno del servicio,
  para que el plano de control encuentre siempre su repositorio.
- Crea y arranca un servicio del sistema: systemd en Linux, launchd en macOS y
  un servicio de Windows con recuperación automática tras fallos.

## Primer acceso

En Linux y macOS, lee el token de arranque del fichero de secretos del
servidor:

```bash
sudo grep BDR_ADMIN_TOKEN /etc/bdr/bdr.env
```

Abre `http://<servidor>:8080` y entra con ese token — en Windows, con el token
de administración generado durante la instalación. Después crea una cuenta
personal (TOTP opcional) en **Settings → Users**.

## Verifica la release (recomendado)

```bash
# 1 · Checksums (download the assets with their real names first)
curl -fsSLO https://github.com/juansoler/bdr/releases/latest/download/SHA256SUMS
shasum -a 256 -c SHA256SUMS          # or: sha256sum -c SHA256SUMS

# 2 · The update channel is Ed25519-signed; the public key ships embedded in bdr-control
curl -fsSL -O https://github.com/juansoler/bdr/releases/latest/download/latest.json{,.sig}

# 3 · Build provenance (GitHub attestations)
gh attestation verify bdr-control-linux-amd64.tar.gz -R juansoler/bdr
```

:::tip[¿El curl devuelve 404?]
Los assets de un repositorio privado no se pueden descargar sin autenticación.
Usa el CLI de GitHub (`gh release download -R juansoler/bdr -p
install-linux.sh`) o añade un token en la cabecera:
`curl -H "Authorization: Bearer $GITHUB_TOKEN" -fsSL <url> -o install.sh`.
:::

## Actualizaciones

El servidor consulta el canal de releases firmado con Ed25519 y te **notifica**
en el panel: nada se instala sin tu confirmación. Los agentes se actualizan
solos cuando están ociosos, verificando el SHA-256 del binario antes de
sustituirlo. Mira [cómo funcionan las actualizaciones](/bdr/docs/es/deployment/upgrades/).

## Desinstalación

Los desinstaladores detienen el servicio y eliminan los binarios, y por defecto
conservan el estado, los secretos y el repositorio Kopia. Con `--purge` /
`-Purge` borran todo tras una confirmación — las copias en NAS o S3 externos
quedan siempre fuera de su alcance. Los scripts por sistema operativo y los
comandos manuales equivalentes están en
[deploy/uninstall/README.md](https://github.com/juansoler/bdr/blob/main/deploy/uninstall/README.md).

## Siguientes pasos

- [Añade un equipo y lanza tu primera copia de seguridad](/bdr/docs/es/quick-start/first-backup/) — enrola un agente y protege un equipo real.
- [Despliegue en producción](/bdr/docs/es/deployment/production/) — endurece el servidor antes de escalar.
