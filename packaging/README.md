# Packaging — Chocolatey, Homebrew y Dokploy

Publicación de `bdr-agent`, `bdrctl` y la plantilla oficial de Dokploy.
Todos los canales se actualizan **solo** desde el workflow Release
(`.github/workflows/release.yml`), en los jobs `packaging-choco`,
`packaging-brew` y `packaging-dokploy` que corren tras publicar la release
(con `workflow_dispatch` se puede elegir un canal concreto mediante `target`).

| Canal | Paquete | Comando |
|---|---|---|
| chocolatey.org | `bdr-agent` | `choco install bdr-agent --params "'/Server:http://SERVIDOR:8080 /Token:TOKEN'"` |
| Tap `juansoler/homebrew-bdr` | `bdr-agent`, `bdrctl` | `brew install juansoler/bdr/bdr-agent juansoler/bdr/bdrctl` |
| Catálogo `Dokploy/templates` | `blueprints/bdr` | PR automático a `canary` desde `juansoler/templates` |

## Cómo funciona

- **Nada va embebido en los paquetes**: los binarios se descargan de la
  release de GitHub fijada por versión y se verifican contra la `SHA256SUMS`
  de esa misma release (el job la descarga de la release recién publicada y
  rechaza continuar si un activo falta).
- **Autoactualización deshabilitada** (`BDR_NO_SELFUPDATE=1`): en
  instalaciones gestionadas por un gestor de paquetes, la fuente de verdad de
  la versión es `choco upgrade` / `brew upgrade`, nunca el propio binario. El
  flag lo implementa el agente (`bdr-agent run --no-selfupdate`, o la
  variable de entorno que fijan el servicio de Windows y el bloque `service`
  de la fórmula).
- **Enrolamiento**: Chocolatey acepta parámetros (`/Server` `/Token`
  `/Fingerprint`) y deja el servicio Windows `bdr-agent` en marcha con
  recuperación del SCM, idéntico al instalador generado por el panel. En brew
  el enrolamiento es un paso manual documentado en los caveats de la fórmula
  (`bdr-agent register … && brew services start juansoler/bdr/bdr-agent`).
  En ambos casos `agent.json` y la identidad mTLS se conservan en
  upgrades/reinstalaciones (un re-enrolamiento crearía un EQUIPO NUEVO en el
  panel; para mover un equipo, «Reconectar» desde su ficha).

## Chocolatey (`chocolatey/bdr-agent/`)

- `bdr-agent.nuspec` + `tools/chocolatey{Install,BeforeModify,Uninstall}.ps1`
  con los marcadores `__BDR_VERSION__` (nuspec) y `__BDR_AGENT_SHA256__`
  (instalador). El job los sustituye antes de `choco pack`.
- El paquete va sin binario: chocolatey.org lo modera mejor así y evita
  resubir megas en cada versión. El checksum estricto falla la instalación si
  el activo no coincide.
- Push a `https://push.chocolatey.org/` con el secreto `CHOCO_API_KEY`.
  La **primera** versión del paquete pasa moderación humana (cuenta
  verificada en chocolatey.org); las siguientes se publican solas.
- Test local (con una release ya publicada): sustituye los marcadores en una
  copia y `choco pack`.

## Homebrew (`homebrew/`)

- `bdr-agent.rb.template` y `bdrctl.rb.template`: el job los renderiza con
  `sed` (versión + SHAs darwin/linux) y verifica que no queda ningún marcador
  y que son Ruby válido (`ruby -c`) antes de publicarlos.
- El tap es el repo `juansoler/homebrew-bdr` (Homebrew exige el prefijo
  `homebrew-`). El push usa el secreto `TAP_TOKEN`: un PAT fino con permiso
  **Contents: read and write** SOLO sobre ese repo. Sin secreto, el job avisa
  y no falla la release.
- `brew livecheck juansoler/bdr/bdr-agent` funciona: las fórmulas llevan
  bloque `livecheck` contra la última release de GitHub.

## Dokploy (`dokploy/`)

- `docker-compose.yml.template`, `meta.json.template`, `template.toml`,
  `instructions.md` y `bdr.svg`: el job `packaging-dokploy` comprueba que
  `ghcr.io/juansoler/bdr-control:vX.Y.Z` existe en GHCR, renderiza
  `__BDR_VERSION__` y valida el JSON (`jq`) y la sintaxis compose
  (`docker compose config -q`).
- Sincroniza `juansoler/templates:canary` con `Dokploy/templates:canary` y hace
  push a la rama fija reutilizable `chore/bdr-template`: si ya hay un PR
  abierto lo actualiza in-place con la nueva versión; si el anterior se
  mergeó, abre uno nuevo.
- Usa el secreto `DOKPLOY_PR_TOKEN`: un **Classic PAT** con scope `public_repo`
  (necesario para abrir PRs cross-fork en `Dokploy/templates`). Sin secreto,
  el job valida la plantilla, avisa y no falla la release.

## Versionado

No toques aquí versiones a mano: todo se deriva del tag `vX.Y.Z` de la
release. Los marcadores quedan en el repo a propósito — son los que el job
sustituye en el momento del pack.
