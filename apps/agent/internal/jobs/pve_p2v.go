package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
)

// synthesizeP2VConfig construye la configuración de una VM Proxmox (equivalente
// a qm config) a partir de un manifiesto de imagen física/VSS (kind="image"),
// devolviendo también el mapa diskIndex -> clave de disco qm ("sata0", "scsi0"…)
// para escribir los segmentos sin pisar efidisk0 ni tpmstate0.
func synthesizeP2VConfig(manifest pkgimg.Manifest, payload contracts.RestoreVMJobPayload, storage string) (*pkgimg.VM, map[int]string, error) {
	if strings.TrimSpace(storage) == "" {
		return nil, nil, fmt.Errorf("se requiere un storage de Proxmox para crear la VM P2V")
	}
	if len(manifest.Disks) == 0 {
		return nil, nil, fmt.Errorf("el manifiesto de imagen no contiene discos")
	}

	isWindows := strings.EqualFold(manifest.Host.OSFamily, "windows")
	firmware := strings.TrimSpace(strings.ToLower(payload.Firmware))
	if firmware == "" {
		firmware = strings.TrimSpace(strings.ToLower(manifest.Security.BootMode))
	}
	if firmware == "" {
		firmware = strings.TrimSpace(strings.ToLower(manifest.RestoreHints.ExpectedFirmware))
	}
	if firmware != "bios" {
		firmware = "uefi"
	}

	bus := strings.TrimSpace(strings.ToLower(payload.DiskBus))
	if bus == "" {
		if isWindows {
			bus = "sata"
		} else {
			bus = "scsi"
		}
	}
	if bus != "sata" && bus != "scsi" {
		return nil, nil, fmt.Errorf("bus de disco no soportado para P2V: %q (usa sata o scsi)", bus)
	}
	if bus == "sata" && len(manifest.Disks) > 6 {
		return nil, nil, fmt.Errorf("el controlador SATA de QEMU admite máximo 6 discos (imagen tiene %d); usa bus scsi", len(manifest.Disks))
	}

	cores := payload.Cores
	if cores <= 0 {
		cores = 4
	}
	memMiB := payload.MemoryMiB
	if memMiB <= 0 {
		memMiB = 4096
	}

	bridge := strings.TrimSpace(payload.NetBridge)
	if bridge == "" {
		bridge = "vmbr0"
	}
	netModel := strings.TrimSpace(strings.ToLower(payload.NetModel))
	if netModel == "" {
		if isWindows {
			netModel = "e1000"
		} else {
			netModel = "virtio"
		}
	}
	if netModel != "e1000" && netModel != "virtio" {
		return nil, nil, fmt.Errorf("modelo de red no soportado para P2V: %q", netModel)
	}

	vmName := sanitizePVEName(payload.TargetName)
	if vmName == "" {
		base := sanitizePVEName(manifest.Host.Hostname)
		if base == "" {
			base = "restored-host"
		}
		vmName = base + "-pve"
	}

	cfg := map[string]string{
		"name":    vmName,
		"cores":   strconv.Itoa(cores),
		"memory":  strconv.Itoa(memMiB),
		"machine": "q35",
		"cpu":     "host",
		"scsihw":  "virtio-scsi-pci",
	}
	if isWindows {
		cfg["ostype"] = "win11"
	} else {
		cfg["ostype"] = "l26"
		cfg["serial0"] = "socket"
	}

	if firmware == "uefi" {
		cfg["bios"] = "ovmf"
		preEnrolled := "0"
		if payload.SecureBoot != nil {
			if *payload.SecureBoot {
				preEnrolled = "1"
			}
		} else if manifest.Security.SecureBoot {
			preEnrolled = "1"
		}
		cfg["efidisk0"] = fmt.Sprintf("%s:1,efitype=4m,pre-enrolled-keys=%s", storage, preEnrolled)
	} else {
		cfg["bios"] = "seabios"
	}

	wantTPM := isWindows && firmware == "uefi"
	if payload.TPM != nil {
		wantTPM = *payload.TPM
	}
	if wantTPM {
		cfg["tpmstate0"] = fmt.Sprintf("%s:1,version=v2.0", storage)
	}

	netSpec := fmt.Sprintf("%s,bridge=%s", netModel, bridge)
	if payload.NetLinkDown != nil && *payload.NetLinkDown {
		netSpec += ",link_down=1"
	}
	cfg["net0"] = netSpec

	diskKeyMap := make(map[int]string, len(manifest.Disks))
	bootKey := ""
	for pos, d := range manifest.Disks {
		k := fmt.Sprintf("%s%d", bus, pos)
		gib := bytesToCeilGiB(d.TotalBytes)
		spec := fmt.Sprintf("%s:%d", storage, gib)
		if bus == "scsi" {
			spec += ",discard=on,iothread=1"
		}
		cfg[k] = spec
		diskKeyMap[d.Index] = k
		if d.Index == manifest.RestoreHints.SystemDisk || bootKey == "" {
			bootKey = k
		}
	}
	if bootKey != "" {
		cfg["boot"] = "order=" + bootKey
	}

	return &pkgimg.VM{
		Name:   vmName,
		Config: cfg,
	}, diskKeyMap, nil
}

func bytesToCeilGiB(b int64) int64 {
	const gib = int64(1) << 30
	if b <= gib {
		return 1
	}
	return (b + gib - 1) / gib
}

// sanitizePVEName adapta un hostname a las restricciones DNS/VM name de Proxmox.
func sanitizePVEName(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.':
			b.WriteRune(r)
		case r == '_' || r == ' ':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if len(out) > 63 {
		out = strings.Trim(out[:63], "-.")
	}
	return out
}

// defaultPVEImageStorage devuelve el primer storage activo del nodo con soporte
// de imágenes de disco ("images") vía pvesm status.
func defaultPVEImageStorage() (string, error) {
	if out, err := runProbe(30, "pvesm", "status", "--output-format", "json", "-content", "images"); err == nil {
		var rows []struct {
			Storage string `json:"storage"`
			Active  int    `json:"active"`
		}
		if json.Unmarshal([]byte(out), &rows) == nil {
			for _, r := range rows {
				if r.Storage != "" && r.Active != 0 {
					return r.Storage, nil
				}
			}
			if len(rows) > 0 && rows[0].Storage != "" {
				return rows[0].Storage, nil
			}
		}
	}
	out, err := runProbe(30, "pvesm", "status", "-content", "images")
	if err != nil {
		return "", fmt.Errorf("consultar storages PVE: %w", err)
	}
	for i, line := range strings.Split(out, "\n") {
		if i == 0 {
			continue
		}
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) >= 3 && strings.EqualFold(f[2], "active") {
			return f[0], nil
		}
	}
	return "", fmt.Errorf("no se encontró ningún storage activo con contenido 'images' en Proxmox")
}

// finalizeP2VDiskBoot ajusta la tabla GPT secundaria cuando el disco virtual de
// Proxmox es mayor que el disco físico original y deja en EFI/Boot el cargador
// real de la ESP para que OVMF arranque con un efidisk0 nuevo (sin NVRAM).
func finalizeP2VDiskBoot(
	ctx context.Context,
	dev string,
	devSize int64,
	disk pkgimg.Disk,
	manifest pkgimg.Manifest,
	log *logging.Logger,
) {
	if strings.EqualFold(disk.Table, "gpt") && devSize > disk.TotalBytes {
		if _, err := exec.LookPath("sgdisk"); err == nil {
			if out, err := runProbe(30, "sgdisk", "-e", dev); err != nil && log != nil {
				log.Warn("aviso sgdisk -e en P2V", "dev", dev, "error", err.Error(), "out", out)
			}
		}
	}

	// La ESP de la VM no tiene NVRAM propia: OVMF arranca desde EFI/Boot, así
	// que se copia allí el cargador real que contiene la partición restaurada.
	finalizeESPForVM(ctx, dev, disk, manifest, func(msg string) {
		if log != nil {
			log.Warn(msg)
		}
	})
}
