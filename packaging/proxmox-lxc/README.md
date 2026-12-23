# Proxmox VE LXC (`bdr-control`) — Community Scripts y ProxMenux

Soporte para desplegar el servidor **BDR Self-Hosted (`bdr-control`)** en un
contenedor LXC sin privilegios sobre Proxmox VE (Debian 12, 2 vCPU, 2 GiB RAM,
16 GiB disco).

## Cómo encajan Community Scripts y ProxMenux

- **`community-scripts/ProxmoxVE`** es el catálogo estándar de scripts LXC
  (`ct/` + `install/` + `frontend/public/json/`). Los scripts nuevos entran
  primero por el repositorio de pruebas **`community-scripts/ProxmoxVED`**.
- **`MacRimi/ProxMenux`** (`proxmenux.com`) integra y lanza los scripts de
  `community-scripts` desde su menú interactivo (no mantiene un catálogo LXC
  separado). Una vez aceptado en `community-scripts`, `bdr-control` aparece
  automáticamente también en ProxMenux.

## Uso inmediato (sin esperar al PR externo)

En el shell de cualquier nodo Proxmox VE (como `root`):

```bash
curl -fsSL https://raw.githubusercontent.com/juansoler/bdr/main/packaging/proxmox-lxc/create-lxc.sh -o /tmp/bdr-lxc.sh
less /tmp/bdr-lxc.sh   # revisa antes de ejecutar
bash /tmp/bdr-lxc.sh
```

Variables opcionales: `BDR_CT_ID`, `BDR_CT_HOSTNAME`, `BDR_CT_CORES`,
`BDR_CT_RAM`, `BDR_CT_DISK`, `BDR_CT_STORAGE`, `BDR_CT_TEMPLATE_STORAGE`,
`BDR_CT_BRIDGE`, `BDR_CT_IP`, `BDR_CT_GW`, `BDR_VERSION`.

Al terminar:
- Panel web: `http://<IP_LXC>:8080`
- Token de administración: `pct exec <CT_ID> -- grep '^BDR_ADMIN_TOKEN=' /etc/bdr/bdr.env`
- Puertos: `8080` (panel/API), `8443` (mTLS de agentes), `51515` (Kopia Repository Server opcional).

## Ficheros listos para PR en `community-scripts`

| Fichero en este repo | Destino en `community-scripts/ProxmoxVED` |
|---|---|
| `ct/bdr-control.sh` | `ct/bdr-control.sh` |
| `install/bdr-control-install.sh` | `install/bdr-control-install.sh` |
| `json/bdr-control.json` | `json/bdr-control.json` (categoría `7`: *Backup & Recovery*) |

> **Nota sobre requisitos de admisión:** `community-scripts/ProxmoxVED` exige
> para nuevos scripts al menos **6 meses de antigüedad** y **1.000+ estrellas**
> en GitHub (además de pruebas en un host Proxmox VE real y declaración de uso
> de IA). Hasta cumplir esos requisitos, la vía oficial recomendada es
> `create-lxc.sh`.

### Pasos para enviarlo

1. Haz fork de `https://github.com/community-scripts/ProxmoxVED`.
2. Copia los tres ficheros de la tabla en las rutas equivalentes.
3. Abre una PR siguiendo su guía de contribución; una vez validado y promovido a
   `community-scripts/ProxmoxVE`, estará disponible en ambos catálogos
   (`community-scripts` y **ProxMenux**).

Todos los scripts reutilizan el instalador oficial `install-linux.sh` de las
releases de `juansoler/bdr`, con verificación estricta contra `SHA256SUMS`,
inicialización idempotente de Kopia y servicio `systemd`.
