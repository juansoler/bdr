# AGENTS.md — memoria de sesión

Este fichero lo leen automáticamente las sesiones de OpenCode que trabajan en
este repositorio. Define el contexto mínimo y el **procedimiento obligatorio**
para que cualquier corrección o feature llegue publicada.

## Contexto esencial

- **Repo canónico:** `github.com/juansoler/bdr` (rama `main`), trabajo local en
  `~/Documents/bdr`.
- El directorio `~/Documents/backupTool` (fuera de este repo) es un
  **ARCHIVO histórico**: no
  trabajes ahí, no hagas commits ahí.
- Producto: `bdr-control` (binario único Go con panel Next.js embebido en
  `apps/server/internal/webui/out`) + `bdr-agent` multi-plataforma.
- Canal de releases: `latest.json` firmado con Ed25519. Los servidores
  **notifican** las actualizaciones en el panel (nunca auto-instalan).
- El workflow **Release** está protegido por el entorno `release`: cada
  ejecución requiere aprobación humana (Actions → *Review deployments*).
- `make-release.sh` exige `BDR_RELEASE_KEY` (secreto del entorno) y necesita
  el binario del panel ya exportado si tocaste `apps/web`.

## PROCEDIMIENTO OBLIGATORIO tras corregir un error o añadir una feature

1. **Verifica en verde:** `go build ./... && go test ./...`. Si tocaste el
   panel: `make web-build && go test ./apps/server/internal/webui/`.
2. **Versiona siempre que vaya a publicarse:** bump en
   `packages/version/version.go` + entrada en `CHANGELOG.md` (Keep a
   Changelog). Un cambio sin versionar no es publicable.
3. **Commit** (conventional commits) + **push a `main`**.
4. **Tag nuevo** `vX.Y.Z` + push del tag. **Nunca reutilices ni force-pushes
   un tag ya publicado**: confunde a los clientes y re-pide aprobación del
   entorno. Para arreglos sobre una versión publicada, sube a la siguiente
   patch.
5. **Avisa al usuario** de que debe aprobar la ejecución en
   https://github.com/juansoler/bdr/actions (*Review deployments → Approve*).
6. **Tras el verde**, cierra el círculo: la release debe tener los assets
   (`SHA256SUMS`, `latest.json`, `latest.json.sig`, bundles, instaladores) y
   el canal debe reflejar la versión nueva:
   `curl -sL https://github.com/juansoler/bdr/releases/latest/download/latest.json`
7. **Si el fallo afecta a una versión ya desplegada**, documenta primero el
   workaround inmediato para el usuario (comandos concretos) y después la
   release que lo corrige de raíz.
8. Si la corrección es del CI/infra de release y el release no depende de
   ella, dilo explícitamente al usuario (workflows CI y Release son
   independientes).

## Lecciones aprendidas — no repetir

- La matriz de `release.yml` debe fijar **GOOS/GOARCH explícitos** con
  `GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build …` — sin eso todos los
  binarios compilan para el host aunque el `-o` nombre otra plataforma.
- En scripts con `set -e`: **nunca `var=$( [ x ] && echo y )`** — el estado 1
  del `&&` aborta el script en silencio (asignaciones heredan el estado de la
  sustitución). Usa `if/fi`. Este patrón mordió dos veces (workflow e
  instalador).
- `curl` contra URLs de releases de GitHub necesita **`-L`** (redirect a S3);
  sin `-L` descarga ficheros de 0 bytes y todo lo que verifique contra ellos
  falla en falso.
- `shasum -c` resuelve los nombres **tal y como figuran en SHA256SUMS**:
  descarga los ficheros con su nombre real, no con un alias.
- Los one-liners del panel son **dos pasos**: `curl … -o /tmp/bdr-install.sh &&
  sudo bash /tmp/bdr-install.sh`. **Nunca `bash <(curl …)` con sudo** (sudo
  cierra los descriptores extra → "Bad file descriptor") ni `| bash` con
  sudo (enmascara errores con `curl: (23)`). Sistemas sin sudo (Debian
  minimal, pve): ejecutar directamente como root.
- El instalador nativo debe: inicializar el repositorio Kopia una vez
  (idempotente), exportar `BDR_KOPIA_KIND`/`BDR_KOPIA_REPO_PATH`, y en la
  unidad pasar `--kopia-binary` y `--downloads-dir` (systemd/launchd no ven
  `/opt/bdr/bin` en el PATH).
- Layout `/opt/bdr/bin` + `/opt/bdr/agents` con **chown al usuario del
  servicio**: la auto-actualización renombra ficheros dentro del directorio
  del binario (no basta con permisos del fichero).
- **Panel exportado ≠ placeholder commiteado**: el repo lleva en
  `apps/server/internal/webui/out/index.html` un PLACEHOLDER mínimo, nunca
  el export compilado de Next (sus chunks `/_next/` no existen en un
  checkout limpio y `TestPlaceholderNotCompiledExport` rompe el CI de ambos
  GOOS). El workflow de Release compila el panel por sí mismo. Tras exportar
  el panel en local (`npm run build` + copiar a `webui/out`), **restaura el
  placeholder antes de commitear**:
  `git restore --source=<commit verde> apps/server/internal/webui/out/index.html`,
  o evita `git add -A` justo después de un export. Mordido dos veces (fase 9
  y 0.25.x).
- Docker multi-stage: para cruzar artefactos entre fases usa `COPY --from`
  — un `cp` de `RUN` no ve el filesystem de otra fase.
- `govulncheck` en CI debe ir **fijado a versión** (no `@latest`): no
  reproducible y candidato a fallos esporádicos.
- Git en este equipo Windows puede fallar de forma **intermitente** con
  «Permission denied» al escribir `.git/objects/…` o `.git/index`: es el
  **antivirus en tiempo real**, no el repo ni Docker. Espera unos
  segundos y reintenta el `git add` (con backoff); no persigas causas
  fantasma (ACLs, locks de Docker).
  Si el bloqueo **persiste** (minutos, no segundos), hay dos workarounds
  que funcionan sin tocar el AV: git -c core.createObject=link para los
  objetos (el modo rename es lo que falla) y GIT_INDEX_FILE=<ruta fuera
  de .git> para construir el índice y copiarlo a .git/index con
  PowerShell; solo los renombres de git.exe quedan bloqueados. Al
  desaparecer el AV, retira core.createObject del .git/config.
- Un test que falla **solo a veces** en CI Linux (`-race`, runners de
  4 vCPU) y nunca en local se reproduce en contenedor limitando CPU:
  `docker run --cpus=2 golang:1.26.12-bookworm go test -race -count=1
  ./...` — y para ver el fallo exacto sin sesión de GitHub, el job
  publica el log completo como **anotación** (URL a 0x0.st).
- **NUNCA publiques una versión menor que la última tag publicada**: antes
  de numerar, revisa `git tag --sort=-creatordate | head -3`. Si el fix va
  sobre v0.10.0, es v0.10.1 — no v0.9.x. Numerar a la baja deja el fix fuera
  del canal (la release "latest" es la última publicada) y los servidores
  actualizados no vuelven atrás.
- Invoke-WebRequest en PowerShell 7+ devuelve **`Byte[]`** cuando el
  content-type es `application/octet-stream` — el que GitHub usa para los
  assets de releases. Un `-split` posterior parte la lista de NÚMEROS y
  ningún patrón de línea casa nunca: decodifica primero
  (`[Text.Encoding]::UTF8.GetString($r.Content)` si `-is [byte[]]`). Mordió
  al job packaging-choco de v0.29.0. En bash, `curl` sin `-L` sigue siendo
  su gemelo mortal.
- Chocolatey: un `choco push` con éxito deja el paquete **visible en su
  página web pero fuera del feed API** hasta que pasa moderación
  (automática, normalmente en horas; la primera versión de un maintainer
  nuevo puede ir a revisión manual). `choco install` falla con «package was
  not found» hasta entonces: no es un fallo del paquete.
- Chocolatey (paquete nuevo en moderación): si el verificador automático falla,
  CCR deja la versión en **`Waiting for Maintainer`** (no `Rejected`) e impide
  subir otra versión distinta devolviendo un `403` enmascarado por Cloudflare.
  Hay que hacer *self-reject* de la versión pendiente en su página de paquete
  (o re-subir esa misma versión). Además, el SCM de Windows lee las variables
  de entorno de un servicio del valor `REG_MULTI_SZ` `Environment` sobre
  `HKLM\SYSTEM\CurrentControlSet\Services\<svc>`, nunca de una subclave
  `\Environment`.
- Un sentinela que el CI sustituye con `.Replace()` **no puede usarse también
  en el guard que comprueba su sustitución**: el Replace reescribe la
  comparación y el guard falla SIEMPRE (v0.29.0: «checksum no resuelto» con
  el checksum resuelto — rechazado por el verificador de chocolatey.org).
  El guard debe comparar contra un sentinela construido por concatenación
  (`'__X' + '_Y__'`) para que sobreviva a la sustitución.
- NetBird: el primer "NetBird IP" de `netbird status --detail` es el del
  **servidor de gestión** (primer peer listado), NO el de la máquina propia.
  La identidad propia está en `netbird status` (líneas `FQDN:` y
  `NetBird IP:`). Para `--public-url` usa el FQDN propio de NetBird
  (`<host>.netbird.cloud`) — lo resuelve el DNS de la malla y es estable.
- Agente «sin conexión» con certificado vigente en el panel: mirar primero
  el log del agente (`C:\ProgramData\BDR\agent.log` · `<data-dir>/agent.log`).
  `dial tcp: lookup <host>: no such host` = el endpoint del agente dejó de
  resolver (DNS): parchear DNS o usar **«Reconectar»** en la ficha del
  equipo —reenlaza conservando identidad, grupos y planes—. Re-ejecutar el
  instalador de «Añadir equipo» con config existente pregunta en terminal
  interactiva si olvidar el servidor antiguo y enrolar en el nuevo (borra
  `agent.json` + identidad mTLS); sin terminal aborta salvo
  `BDR_FORCE_REENROLL=1`. Desde 0.16.49 el agente además se
  autorrecupera: tras 5 heartbeats fallidos reintenta contra su URL de
  enrolamiento y adopta la `--agent-url` vigente anunciada por el servidor.
- La instalación del agente Windows genera servicio con recuperación
  automática (SCM); la de Linux systemd y la de macOS launchd — no mezclar
  tareas programadas con servicios.
- **Web pública** (`https://juansoler.github.io/bdr/`): vive en `site/`
  (HTML/CSS/JS sin build). `scripts/build-site.sh` genera `_site/`
  (ignorado) inyectando la versión de `packages/version/version.go` en los
  marcadores `__BDR_VERSION__`/`__BDR_TAG__`, y `pages.yml` publica ese
  artefacto. **No hay rama `gh-pages`** ni build que commitear. Un cambio que
  solo toque `site/` no afecta al binario: no lleva bump ni tag. Requisito
  único del repo: Settings → Pages → Source = *GitHub Actions* (sin eso
  `configure-pages` falla con «Get Pages site failed»). Rutas siempre
  relativas: el sitio se sirve bajo el subpath `/bdr/`.
- **Pages: subir y desplegar van en jobs separados** (`build` → `deploy`).
  `deploy-pages` lista los artefactos de la ejecución al arrancar; en el
  mismo job que la subida puede verla vacía y fallar con «No artifacts named
  "github-pages"» (actions/deploy-pages#451) aunque GitHub esté
  «operational». No es un fallo del sitio. Y **no re-ejecutes a ciegas una
  ejecución fallida**: una segunda subida a la misma ejecución deja dos
  artefactos con el mismo nombre y el despliegue aborta por duplicado
  («Multiple artifacts»). Por eso `build` reutiliza el artefacto si ya
  existe y `deploy` reintenta tras 20 s. Para empezar de cero, *Run
  workflow* (ejecución nueva), no «Re-run».
- Para verificar el responsive de la web, `chrome --headless --window-size`
  en macOS **recorta** por debajo de ~500 px (mínimo de ventana) y hace
  parecer que hay desbordamiento cuando no lo hay. Medir y capturar por CDP
  (`Emulation.setDeviceMetricsOverride` con `mobile: false`) y comparar
  `documentElement.scrollWidth` con `innerWidth` a 320/390/768/1440.
- **Compose lee el `.env` del directorio del fichero compose** (`-f`), no del
  de trabajo, y **no ejecuta nada** dentro: un `cat > .env <<'EOF'` con el
  delimitador entrecomillado escribe los `$(openssl …)` literalmente. El stack
  de producción parte de `deploy/.env.example`: las obligatorias van vacías
  (`${VAR:?}` solo exige «no vacío»; un valor de ejemplo arrancaría con un
  secreto conocido) y se valida con `docker compose -f
  docker-compose.prod.yml config -q` —única verificación en local, porque el
  proyecto se llama `bdr` y un `run`/`up` crearía los volúmenes reales—. `run`
  interpola todos los servicios: cualquiera exige las obligatorias de todo el
  stack. Y `BDR_DB_PASSWORD` en hex: un `/` del base64 rompe la URL
  `postgres://…` del `--db-url`.
