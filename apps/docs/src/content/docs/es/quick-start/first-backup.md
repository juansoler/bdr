---
title: Añade un equipo y lanza tu primera copia de seguridad
description: Enrola tu primer agente desde el panel, organiza los equipos en grupos y planes y comprueba que tu primer punto de restauración es recuperable.
sidebar:
  order: 3
---

Con el servidor en marcha — [Docker](/bdr/docs/es/quick-start/docker/) o
[binario nativo](/bdr/docs/es/quick-start/binary-install/) — ya puedes proteger tu primer equipo. El
flujo es el mismo en todas las plataformas: genera un instalador de un solo uso
desde el panel, ejecútalo en el equipo, colócalo en grupos y planes, y
comprueba que el primer punto de restauración es realmente recuperable.

## 1 · Genera el instalador en el panel

En el panel, abre **Computers → Add computer**, elige la plataforma y copia el
one-liner que genera. El token de enrolamiento viaja embebido en el comando y
es de un solo uso: cada instalador sirve exactamente una vez, para un equipo.

En el equipo a proteger — Linux:

```bash
# Two steps: download to a file and run (works with or without sudo)
curl -fsSL "https://bdr.example/api/v1/download/installer/linux-amd64/<TOKEN>" -o /tmp/bdr-install.sh && sudo bash /tmp/bdr-install.sh
```

Windows — PowerShell como administrador:

```powershell
irm "https://bdr.example/api/v1/download/installer/windows-amd64/<TOKEN>.ps1" | iex
```

:::caution[Los instaladores son de un solo uso y no re-ejecutables]
Si el equipo ya tiene un agente enrolado, el instalador **pregunta** en una
terminal interactiva si quieres olvidar el servidor anterior y enrolar el
equipo en el nuevo — al confirmar, borra la configuración y la identidad mTLS
antiguas. Sin terminal interactiva aborta, para no crear un equipo duplicado.
Fuerza un enrolamiento nuevo con `BDR_FORCE_REENROLL=1` solo si de verdad
quieres una segunda entrada para esa máquina.
:::

El agente se instala como servicio del sistema en el equipo: systemd en Linux,
launchd en macOS y un servicio de Windows con recuperación automática tras
fallos.

:::tip[¿Prefieres Chocolatey o Homebrew?]
También puedes instalar `bdr-agent` mediante **Chocolatey** (Windows) o **Homebrew** (macOS/Linux, tap `juansoler/bdr`). Las instalaciones por gestor desactivan la auto-actualización (`BDR_NO_SELFUPDATE=1`) para actualizar con `choco upgrade` / `brew upgrade` — consulta [Gestores de paquetes](/bdr/docs/es/quick-start/package-managers/).
:::

## 2 · Enrolamiento e inventario

El agente se enrola por mTLS con el token de un solo uso, publica su primer
heartbeat y aparece en el panel segundos después. A la vez reporta un
inventario que se refresca al enrolar, periódicamente y cuando la máquina
cambia:

| Grupo | Qué incluye |
|---|---|
| Host | Nombre, sistema operativo, arquitectura, uptime, versión del agente |
| Discos | Modelo, serie, tamaño, bus, layout de particiones (GPT/MBR), puntos de montaje |
| Seguridad | Firmware (UEFI/BIOS), Secure Boot, presencia y versión de TPM |
| Cifrado de disco | BitLocker por volumen en Windows, LUKS en Linux |
| Red | Interfaces, MAC e IPs |

El inventario histórico se guarda por hash, para auditar y para los preflights
que las restauraciones ejecutan antes de tocar una máquina.

## 3 · Organiza con grupos y planes

La protección se configura una vez y se aplica en todas partes:

- **Grupos**: organizan los equipos en jerarquía; los planes se asignan a
  equipos concretos o a grupos enteros.
- **Planes**: llevan la programación y la política — expresión cron, ventanas
  de programación, retención GFS de los puntos de restauración, límites de
  recursos y verificación.

| Ajuste del plan | Qué controla |
|---|---|
| Programación | Expresión cron en la que se ejecuta el plan |
| Ventanas de programación | Franjas horarias en las que la tarea puede ejecutarse |
| Retención | Política GFS aplicada a los puntos de restauración |
| Límites | Prioridad de la tarea y límites de recursos |
| Verificación | Si el punto de restauración se verifica tras cada ejecución |

Como los planes son reutilizables y asignables, dar de alta el equipo número
cincuenta cuesta lo mismo que el primero: enrolarlo y asignarle el grupo.

## 4 · Lanza la primera copia

Lanza una copia ahora desde la ficha del equipo en el panel y sigue el
progreso de la tarea en vivo. También puedes vigilar el trabajo desde una
terminal con `bdrctl jobs watch <job-id>`. Al terminar, abre el punto de
restauración: el panel permite explorar sus ficheros y descargarlos uno a uno,
e indica si el punto pasó la verificación. Antes de fiarte de la programación,
comprueba que el punto de restauración aparece como recuperable.

## 5 · Si el agente aparece sin conexión

Un agente con certificado vigente puede aparecer sin conexión en el panel — la
causa habitual es que ya no resuelve o no alcanza al servidor. Mira primero el
log del agente en la máquina:

| Plataforma | Log |
|---|---|
| Windows | `C:\ProgramData\BDR\agent.log` |
| Linux / macOS | `agent.log` dentro del directorio de datos del agente |

Una línea como `dial tcp: lookup <host>: no such host` significa que el
endpoint del agente dejó de resolver (DNS). Corrige la resolución DNS o pulsa
**Reconnect** en la ficha del equipo del panel: genera un token que reenlaza
el agente existente sin borrar nada — se conservan identidad, grupos, planes e
historial.

:::tip[Reconnect en lugar de reinstalar]
Reejecutar un instalador sobre una máquina ya enrolada o pregunta si olvidar
el servidor antiguo o aborta. Para recuperar un agente existente que se quedó
sin conexión, **Reconnect** es el camino seguro: no se borra nada y el equipo
conserva su historial.
:::

## Siguientes pasos

- [Restaurar datos](/bdr/docs/es/recovery/restore/) — de ficheros sueltos a máquinas completas.
- [Referencia de configuración del agente](/bdr/docs/es/reference/agent-config/)
- [Despliegue en producción](/bdr/docs/es/deployment/production/) — endurece el servidor antes de escalar.
