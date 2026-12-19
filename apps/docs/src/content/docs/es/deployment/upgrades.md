---
title: Actualizaciones y canal de releases
description: Cómo publica BDR releases firmadas, avisa en el panel y deja que confirmes las actualizaciones del servidor mientras los agentes se actualizan solos.
sidebar:
  order: 3
---

BDR publica sus releases en GitHub junto a un manifiesto firmado criptográficamente, `latest.json` más `latest.json.sig`. El plano de control lee ese manifiesto, lo compara con su propia versión y **te avisa** en el panel. En el servidor no se instala nada sin tu confirmación: la decisión es siempre humana. Los agentes funcionan de otra manera: cuando el control les ofrece un binario más nuevo se actualizan ellos mismos mientras están inactivos, verificando lo que descargan.

Esta página explica el canal, lo que muestra el panel y cómo aplicar una actualización en cada modo de instalación: instalador nativo, stack Docker Compose y agentes. Las instalaciones nuevas empiezan por [Instalación del binario](/bdr/docs/es/quick-start/binary-install/) o [Despliegue en producción](/bdr/docs/es/deployment/production/).

## El canal de releases firmado

Cada release publica los artefactos versionados de cada plataforma —bundles del servidor, binarios de agentes, instaladores, ISO de rescate— junto a dos ficheros de canal:

| Fichero | Contenido |
|---|---|
| `latest.json` | Manifiesto de la release más reciente: versión, canal, fecha de publicación, enlace a las notas y, por plataforma, la URL de descarga y el SHA-256 de cada artefacto |
| `latest.json.sig` | Firma Ed25519 separada sobre los bytes exactos de `latest.json` |
| `SHA256SUMS` | Sumas de comprobación de los artefactos de la release, para verificación manual |

La clave pública que verifica el canal va **embebida en `bdr-control`** (y en los agentes); la clave privada de firma vive offline en el proceso de release, nunca en los servidores ni en el repositorio. El control descarga `https://github.com/juansoler/bdr/releases/latest/download/latest.json` con su `.sig`, rechaza un manifiesto cuya firma no corresponda a la clave embebida (sin firma válida no hay resultado) y solo entonces compara versiones. Si hay una versión más nueva se anota en la auditoría y se anuncia en el panel; si la firma o la descarga no cuadran, el canal se limita a informar de un error y se queda el último estado conocido.

Puedes inspeccionar el canal a mano en cualquier momento:

```bash
# 1 · Sumas de comprobación: descarga los artefactos con su nombre real
curl -fsSLO https://github.com/juansoler/bdr/releases/latest/download/SHA256SUMS
shasum -a 256 -c SHA256SUMS          # o: sha256sum -c SHA256SUMS

# 2 · Canal de actualizaciones firmado (clave pública embebida, packages/updatekey)
curl -fsSL -O https://github.com/juansoler/bdr/releases/latest/download/latest.json{,.sig}
```

:::tip[Usa siempre `-L` con `curl` contra URLs de releases]
GitHub sirve los artefactos de release mediante una redirección al almacenamiento; sin `-L` descargas ficheros de cero bytes y toda comprobación contra ellos falla por un motivo que no es real. `shasum -c` resuelve los nombres tal y como figuran en `SHA256SUMS`, así que baja cada artefacto con su nombre real antes de verificar.
:::

## El servidor avisa, tú decides

El control consulta el canal al arrancar y periódicamente después. Cuando se publica una release más nueva, el panel muestra un aviso con el texto **Update vX.Y.Z available**, la versión que está en marcha, un enlace a las notas de la versión y un botón **Update now**. El texto es intencionado: *notified; nothing installs without your confirmation*. El propio chequeo queda auditado (`update.available`), así que queda registrado el momento en que se detectó la release aunque tardes en aplicarla.

El panel nunca instala la actualización por su cuenta, y ningún temporizador en segundo plano lo hace tampoco. Cuando pulsas **Update now**, el servidor audita el intento (`update.install.started`), descarga el bundle del servidor para su plataforma desde el manifiesto, lo compara con el SHA-256 declarado en el manifiesto firmado, prepara el reemplazo y registra el resultado (`update.install.staged` o `update.install.failed`). Una descarga fallida o una suma que no cuadra dejan intacta la instalación en marcha.

## Aplicar una actualización del servidor

La forma de aplicar la actualización depende de cómo se instaló el servidor. En cualquier modo, haz antes una copia de la base de datos si el salto es grande o incluye migraciones, y verifica la cadena de auditoría al terminar.

### Instalación nativa (Linux, macOS, Windows)

En Linux y macOS, **Update now** en el panel hace todo el trabajo para una instalación nativa:

1. Descarga el bundle del servidor para la plataforma del host y verifica su SHA-256 contra el manifiesto firmado.
2. Extrae los binarios nuevos y sustituye el ejecutable en marcha, conservando el binario anterior como `.old` para una vuelta atrás manual.
3. Reejecuta el proceso en el mismo sitio, de modo que systemd o launchd ven el mismo servicio con un binario nuevo dentro.

El intercambio ocurre al final: si algo falla antes, el binario y los servicios actuales quedan exactamente como estaban. El usuario del servicio debe ser dueño del directorio del binario (el instalador usa `/opt/bdr/bin` precisamente por eso), porque la actualización renombra ficheros junto al ejecutable.

En Windows el `.exe` en marcha no puede reemplazarse a sí mismo, así que el aviso del panel es el disparador de un paso manual: aplica la release ejecutando el instalador de esa release (PowerShell como administrador). Volver a ejecutar el instalador conserva el directorio de datos y los secretos ya generados; solo los crea si faltan.

Si en Linux o macOS prefieres no usar la actualización desde el panel, volver a ejecutar el script instalador de la release descargada es la alternativa manual equivalente, y también conserva tus datos y secretos.

Tras el reinicio, confirma la versión y la salud, y verifica la cadena de auditoría:

```bash
curl -k https://bdr.<dominio>/healthz
curl -kL https://bdr.<dominio>/api/v1/admin/audit/verify -H "Authorization: Bearer $BDR_ADMIN_TOKEN"
```

### Stack Docker Compose

En el stack de producción con Compose el servidor se compila desde el checkout del repositorio, así que las actualizaciones siguen el runbook en lugar del botón del panel:

```bash
git pull && docker compose -f docker-compose.prod.yml build
docker compose -f docker-compose.prod.yml stop control
./scripts/backup-control-db.sh            # copia ANTES de arrancar la versión nueva
docker compose -f docker-compose.prod.yml up -d
docker compose -f docker-compose.prod.yml logs control | grep -i migración
```

El panel va embebido en `control`, así que parar `control` es el paso que importa. Si activaste el perfil `server` para el Kopia Repository Server, añade `--profile server` al `up` como se indica en [Despliegue en producción](/bdr/docs/es/deployment/production/). Las migraciones de la base son incrementales y las aplica `control` al arrancar; haz el volcado antes de levantar la versión nueva y, si alguna release necesita revertirse, restaura ese volcado anterior tal como se explica en [Despliegue en producción](/bdr/docs/es/deployment/production/).

:::caution[Las migraciones no se deshacen sin el volcado]
El control aplica las migraciones pendientes al arrancar. Volver los contenedores a una imagen anterior no las revierte, así que el paso `./scripts/backup-control-db.sh` antes de `up -d` es lo que hace posible una vuelta atrás. Conserva el volcado hasta haber confirmado que la versión nueva está sana.
:::

## Los agentes se actualizan solos

A los agentes se les actualiza desde el plano de control, no a mano. El control compara la versión del agente con el manifiesto firmado y ofrece el binario correspondiente (con su SHA-256) en la respuesta del heartbeat. Cuando el agente está inactivo descarga el binario por su canal mTLS, verifica el SHA-256, sustituye su propio ejecutable de forma atómica —conservando el anterior como `.old`— y se reinicia: en el mismo sitio en Linux y macOS, con un reinicio limpio del servicio en Windows.

- **Nunca a mitad de un trabajo.** Si hay una copia o una restauración en curso, la actualización ofrecida espera al siguiente heartbeat inactivo; una actualización forzada se pospone en lugar de interrumpir el trabajo.
- **Actualización forzada desde el panel.** La ficha de cada agente muestra la versión en marcha y la del control; si difieren, el panel ofrece **Force update** y el resultado aparece en la fila **Forced update**. El agente sigue aplicando la oferta solo cuando está inactivo, con la misma verificación de firma y suma de comprobación.
- **Reinstalar también sirve.** Ejecutar el instalador o paquete de la plataforma con la release más nueva también actualiza el agente; su configuración y su identidad mTLS se conservan en el directorio de datos.
- **Agentes por gestor de paquetes (`BDR_NO_SELFUPDATE=1`).** Los agentes instalados vía [Chocolatey o Homebrew](/bdr/docs/es/quick-start/package-managers/) desactivan la auto-actualización para que el gestor siga siendo la fuente de verdad (`choco upgrade bdr-agent` / `brew upgrade bdr-agent`).

Como el agente verifica el SHA-256 declarado en el manifiesto que el control firmó, una descarga manipulada o truncada se rechaza y el binario antiguo se queda en su sitio. Si una versión nueva del agente se comportara mal, el binario `.old` que está a su lado es el camino de vuelta atrás manual.

## Versionado y reglas del canal

BDR usa versiones semánticas (`X.Y.Z`) y el canal solo avanza:

- `latest.json` describe siempre la release publicada más reciente, y el control solo acepta una versión estrictamente más nueva que la que ejecuta. Nunca ofrecerá una release antigua a un servidor que ya va por delante.
- Las releases nuevas se numeran al alza desde la última etiqueta publicada; un arreglo sobre una versión ya publicada pasa a ser el siguiente parche, no una republicación de la etiqueta antigua. Por eso verás que el panel siempre avanza.
- Revertir es una acción de instalación, no del canal: restaura el volcado anterior de la base y el binario anterior (la copia `.old` o el instalador de la release anterior) si necesitas volver atrás.

## Qué actualiza cada pieza

| Componente | Cómo se actualiza | Cómo lo confirmas |
|---|---|---|
| Control nativo Linux/macOS | **Update now** en el aviso del panel: bundle verificado contra el SHA-256 del manifiesto, binario cambiado conservando `.old`, proceso reejecutado en el mismo sitio | El aviso desaparece, `/healthz` responde ok, la auditoría queda en verde |
| Control nativo Windows | Ejecutar el instalador de la release como administrador (el `.exe` en marcha no puede reemplazarse a sí mismo) | Servicio en marcha, `/healthz` responde ok |
| Control en stack Docker Compose | Recompilar y recrear desde el checkout del repositorio, después de un volcado de la base | Líneas de migración en el log del control, `/healthz` responde ok |
| Agentes | Autoactualización al estar inactivos con la comprobación SHA-256, o **Force update** en la ficha del agente | La versión del agente coincide con la del control |
| Agentes (Chocolatey / Homebrew) | `choco upgrade bdr-agent` o `brew upgrade bdr-agent` (`BDR_NO_SELFUPDATE=1` omite la auto-actualización) | La versión del agente coincide con la del control |

## Si hay que volver atrás

La vuelta atrás es manual y deliberada, porque las migraciones no se revierten solas. En el stack Compose, restaura el volcado de la base tomado antes de actualizar y recupera el binario o la imagen anteriores:

```bash
docker compose -f docker-compose.prod.yml stop control
./scripts/backup-control-db.sh restore ./data/db-backups/bdr-AAAAMMDD-HHMM.dump
# devuelve el binario o la imagen anteriores del servidor a su sitio y después:
docker compose -f docker-compose.prod.yml up -d
```

En una instalación nativa, el binario anterior del servidor está junto al actual como `.old`; en un agente pasa lo mismo en su directorio de instalación. El canal seguirá anunciando la release más nueva después: **Update now** es decisión tuya, así que el aviso no te obliga a volver a ella.

Sin clave pública utilizable, o con el canal de actualizaciones desactivado, el control simplemente no consulta. Si el panel informa de un error de canal, la versión en marcha no se toca hasta que el canal vuelva a responder: un canal caído nunca es motivo para instalar nada.
