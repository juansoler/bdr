# Ejecutado por chocolatey ANTES de un upgrade o uninstall: deja el servicio
# parado para que el binario se pueda reemplazar o eliminar. No toca el
# enrolamiento (agent.json e identidad mTLS en C:\ProgramData\BDR).
$ErrorActionPreference = 'Continue'
$svc = Get-Service bdr-agent -ErrorAction SilentlyContinue
if ($svc -and $svc.Status -eq 'Running') {
  Write-Host "== parando el servicio bdr-agent…"
  Stop-Service bdr-agent -Force
  $deadline = (Get-Date).AddSeconds(30)
  do {
    Start-Sleep -Milliseconds 500
    $svc = Get-Service bdr-agent
  } while ($svc.Status -ne 'Stopped' -and (Get-Date) -lt $deadline)
}
