# =============================================================================
# chocolateyInstall.ps1 — paquete de Chocolatey del agente BDR.
#
# El binario NUNCA va embebido en el paquete: se descarga de la release de
# GitHub fijada por la versión del paquete y se verifica contra el SHA-256
# publicado en esa release (sustituido por el job de packaging de la release).
#
# Uso (PowerShell como administrador):
#   choco install bdr-agent --params "'/Server:http://SERVIDOR:8080 /Token:TOKEN'"
#   choco install bdr-agent          # solo el binario + instrucciones
# Parámetros: /Server URL  /Token TOKEN (uno de un solo uso del panel)
#             /Fingerprint sha256:HEX (mTLS opcional)
#
# Idempotente: si el servicio bdr-agent ya existe (instalación previa choco o
# del panel), actualiza el binario en su sitio y conserva el enrolamiento
# (agent.json e identidad mTLS en C:\ProgramData\BDR).
# =============================================================================
$ErrorActionPreference = 'Stop'

$installDir = "$env:ProgramFiles\BDR"
$dataDir = "$env:ProgramData\BDR"
$agentExe = Join-Path $installDir 'bdr-agent.exe'
$version = $env:chocolateyPackageVersion
$url = "https://github.com/juansoler/bdr/releases/download/v$version/bdr-agent-windows-amd64.exe"
# __BDR_AGENT_SHA256__ lo sustituye release.yml con el SHA-256 oficial del
# binario de esta versión; fallar aquí aborta la instalación (strict checksum).
$checksum = '__BDR_AGENT_SHA256__'

$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  throw "La instalación de bdr-agent requiere un PowerShell como administrador."
}
# El sentinela del guard va POR CONCATENACIÓN: si lo escribiera literal, el
# .Replace() del CI reescribiría también esta comparación y el guard fallaría
# SIEMPRE (mordió a la moderación de v0.29.0: "checksum no resuelto" con el
# checksum perfectamente resuelto).
$sentinel = '__BDR_AGENT' + '_SHA256__'
if ($checksum -eq $sentinel) {
  throw "checksum no resuelto: el paquete debe construirse con el job de packaging de release.yml."
}

$pp = Get-PackageParameters
$server = $pp['Server']
$token = $pp['Token']
$fingerprint = $pp['Fingerprint']

Write-Host "== BDR Agent $version"

# Upgrade en caliente: parar el servicio para poder reemplazar el binario.
$service = Get-Service bdr-agent -ErrorAction SilentlyContinue
$wasRunning = $false
if ($service) {
  $wasRunning = ($service.Status -eq 'Running')
  if ($wasRunning) {
    Write-Host "== parando el servicio bdr-agent existente…"
    Stop-Service bdr-agent -Force
    # El SCM tarda en liberar el binario tras Stop-Service.
    $deadline = (Get-Date).AddSeconds(30)
    do {
      Start-Sleep -Milliseconds 500
      $svc = Get-Service bdr-agent
    } while ($svc.Status -ne 'Stopped' -and (Get-Date) -lt $deadline)
  }
}

New-Item -ItemType Directory -Force -Path $installDir, $dataDir | Out-Null

Write-Host "== descargando bdr-agent-windows-amd64.exe (v$version)…"
Get-ChocolateyWebFile -PackageName 'bdr-agent' -FileFullPath $agentExe `
  -Url $url -Checksum $checksum -ChecksumType 'sha256'

# Enrolamiento (solo con /Server y /Token, y sin enrolamiento previo: un
# re-enrolamiento crearía un EQUIPO NUEVO en el panel; para mover el equipo
# usa la acción «Reconectar» de su ficha o BDR_FORCE_REENROLL=1).
if ($server -and $token) {
  if ((Test-Path (Join-Path $dataDir 'agent.json')) -and ($env:BDR_FORCE_REENROLL -ne '1')) {
    Write-Warning "Este equipo ya tiene un agente enrolado en ${dataDir}: se conserva. Para enrolarlo en otro servidor usa la acción «Reconectar» del panel, o define BDR_FORCE_REENROLL=1 antes de reinstalar (crea un equipo nuevo)."
  } else {
    if ($env:BDR_FORCE_REENROLL -eq '1') {
      Write-Warning "BDR_FORCE_REENROLL=1: se olvida el enrolamiento anterior (config e identidad mTLS)."
      Remove-Item (Join-Path $dataDir 'agent.json'), (Join-Path $dataDir 'agent.key'), (Join-Path $dataDir 'agent.crt'), (Join-Path $dataDir 'ca.crt') -Force -ErrorAction SilentlyContinue
    }
    Write-Host "== enrolando el equipo en $server…"
    $enrollArgs = @('register', '--server', $server, '--data-dir', $dataDir)
    if ($fingerprint) { $enrollArgs += @('--server-fingerprint', $fingerprint) }
    # El token va como argumento del proceso hijo (memoria del proceso, no
    # se escribe en disco); el binario guarda agent.json con permisos 0600.
    $out = & $agentExe @enrollArgs --token $token 2>&1
    if ($LASTEXITCODE -ne 0) {
      throw "El enrolamiento falló (código $LASTEXITCODE). Comprueba el token de un solo uso y la conexión: $out"
    }
    Write-Host "   equipo enrolado."
  }
}

# Servicio de Windows con recuperación automática del SCM (mismo patrón que
# el instalador del panel). En instalaciones gestionadas por chocolatey la
# autoactualización queda deshabilitada vía entorno del servicio: la versión
# la actualiza `choco upgrade bdr-agent`, nunca el binario por su cuenta.
if (-not (Get-Service bdr-agent -ErrorAction SilentlyContinue)) {
  New-Service -Name bdr-agent -DisplayName 'BDR Agent' `
    -BinaryPathName "`"$agentExe`" run --data-dir `"$dataDir`"" `
    -StartupType Automatic | Out-Null
}
$svcReg = 'HKLM:\SYSTEM\CurrentControlSet\Services\bdr-agent'
# El SCM lee las variables de entorno del servicio del valor REG_MULTI_SZ
# «Environment» directamente sobre la clave del servicio (no de una subclave).
# Preservamos entradas previas (p. ej. BDR_SQL_STAGING, BDR_PG_PASSWORD) y
# reemplazamos/añadimos BDR_NO_SELFUPDATE=1.
$existingEnv = @()
$envProp = Get-ItemProperty -Path $svcReg -Name 'Environment' -ErrorAction SilentlyContinue
if ($envProp -and $null -ne $envProp.Environment) {
  $existingEnv = @($envProp.Environment | Where-Object { $_ -and ($_ -notmatch '^BDR_NO_SELFUPDATE=') })
}
$newEnv = [string[]]($existingEnv + 'BDR_NO_SELFUPDATE=1')
Set-ItemProperty -Path $svcReg -Name 'Environment' -Value $newEnv -Type MultiString
sc.exe failure bdr-agent reset= 86400 actions= restart/5000/restart/10000/restart/300000 | Out-Null
sc.exe description bdr-agent 'Agente BDR: heartbeat, copias de seguridad y restauración' | Out-Null

if ((Get-Service bdr-agent).Status -ne 'Running' -and ($wasRunning -or ($server -and $token))) {
  try {
    Start-Service bdr-agent -ErrorAction Stop
    Write-Host "== servicio bdr-agent en marcha."
  } catch {
    Write-Warning "el servicio no arrancó: $_"
    Write-Host "intenta manualmente: Start-Service bdr-agent"
  }
}

if (-not ($server -and $token) -and -not (Test-Path (Join-Path $dataDir 'agent.json'))) {
  Write-Host ""
  Write-Host "Falta el enrolamiento. Genera un token en el panel («Añadir equipo») y ejecuta:"
  Write-Host "  choco install bdr-agent -y --params ""'/Server:http://SERVIDOR:8080 /Token:TOKEN'"""
  Write-Host "o directamente (sin servicio nuevo, este ya existe):"
  Write-Host "  & '$agentExe' register --server http://SERVIDOR:8080 --token TOKEN --data-dir '$dataDir'"
  Write-Host "y después: Start-Service bdr-agent"
}
