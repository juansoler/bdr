# Desinstalación de bdr-agent vía chocolatey. Misma semántica que
# deploy/uninstall/uninstall-agent.ps1: detiene y elimina el servicio, quita
# el binario y CONSERVA C:\ProgramData\BDR (agent.json con la API key,
# identidad mTLS y caché de Kopia). Las copias del repositorio del servidor
# no se tocan: revoca el agente desde el panel (Equipos → <host> → Revocar)
# para limpiar su estado en el control y sus restore points.
$ErrorActionPreference = 'Continue'

$svc = Get-Service bdr-agent -ErrorAction SilentlyContinue
if ($svc) {
  Write-Host "== eliminando el servicio bdr-agent…"
  # El borrado elimina la clave del servicio, incluida la configuración de
  # recuperación del SCM y la variable de entorno BDR_NO_SELFUPDATE.
  & sc.exe delete bdr-agent | Out-Null
  Start-Sleep -Seconds 2
}

# Procesos vivos de instalaciones sin servicio.
Get-Process bdr-agent -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue

$agentExe = Join-Path "$env:ProgramFiles\BDR" 'bdr-agent.exe'
if (Test-Path $agentExe) {
  Write-Host "== eliminando binario…"
  Remove-Item -Force $agentExe
}
# El directorio de instalación se comparte con bdr-control: solo se quita si
# ha quedado vacío.
$installDir = "$env:ProgramFiles\BDR"
if ((Test-Path $installDir) -and -not (Get-ChildItem $installDir -Force)) {
  Remove-Item -Force $installDir
}

Write-Host ""
Write-Host "== bdr-agent desinstalado =="
$dataDir = "$env:ProgramData\BDR"
if ((Test-Path (Join-Path $dataDir 'agent.json'))) {
  Write-Host "conservado: $dataDir (agent.json, identidad mTLS, caché de Kopia)."
  Write-Host "Bórralo a mano si no vas a volver a instalar el agente en este equipo."
}
Write-Host "nota: el equipo sigue apareciendo en el panel — revócalo desde"
Write-Host "      Equipos → <host> → Revocar para limpiar su estado en el control."
