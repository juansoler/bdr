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
		return nil, nil, fmt.Errorf("a Proxmox storage is required to create the P2V VM")
	}
	if len(manifest.Disks) == 0 {
		return nil, nil, fmt.Errorf("the image manifest contains no disks")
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
	// Salvaguarda física: si los discos del manifiesto llevan tabla MBR y no
	// tienen ninguna partición ESP, OVMF nunca podrá arrancarlos (aunque la UI
	// o un manifiesto antiguo pidiesen "uefi" por defecto).
	if firmware == "uefi" && !manifestHasESP(manifest) && strings.EqualFold(manifest.Disks[0].Table, "mbr") {
		firmware = "bios"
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
		return nil, nil, fmt.Errorf("unsupported disk bus for P2V: %q (use sata or scsi)", bus)
	}
	if bus == "sata" && len(manifest.Disks) > 6 {
		return nil, nil, fmt.Errorf("the QEMU SATA controller supports at most 6 disks (image has %d); use the scsi bus", len(manifest.Disks))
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
		return nil, nil, fmt.Errorf("unsupported network model for P2V: %q", netModel)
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
		targetBytes, _, _ := resolveDiskResize(d.Index, d.TotalBytes, payload.DiskResizes, payload.DiskResizeMode)
		gib := bytesToCeilGiB(targetBytes)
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

// manifestHasESP indica si algún disco del manifiesto declara una partición ESP.
func manifestHasESP(manifest pkgimg.Manifest) bool {
	for _, d := range manifest.Disks {
		for _, p := range d.Partitions {
			if p.Role == pkgimg.RoleESP && p.Size > 0 {
				return true
			}
		}
	}
	return false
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

// synthesizeVMwareToPVE construye la configuración de una VM Proxmox a partir
// de un manifiesto v2 de VMware (restauración cross-hipervisor): la topología
// origen (CPU/RAM/firmware/Secure Boot/vTPM/invitado) viene del bloque vmware,
// y el operador puede sobrescribir bus de disco, red y tamaños por payload.
// Devuelve el bloque VM y el mapa diskIndex -> clave qm para escribir los
// segmentos sin pisar efidisk0 ni tpmstate0. Las NICs nacen DESCONECTADAS
// (link_down=1) salvo petición explícita: la VM de VMware puede seguir viva y
// una IP duplicada rompería la red.
func synthesizeVMwareToPVE(manifest pkgimg.Manifest, payload contracts.RestoreVMJobPayload, storage string) (*pkgimg.VM, map[int]string, error) {
	vmMeta := manifest.VMware
	if vmMeta == nil || len(manifest.Disks) == 0 {
		return nil, nil, fmt.Errorf("the VMware manifest has no disks to restore")
	}
	if strings.TrimSpace(storage) == "" {
		return nil, nil, fmt.Errorf("a Proxmox storage is required to create the restored VM")
	}

	isWindows := strings.EqualFold(manifest.Host.OSFamily, "windowsGuest") ||
		strings.Contains(strings.ToLower(manifest.Host.OSFamily), "windows")

	firmware := strings.TrimSpace(strings.ToLower(payload.Firmware))
	if firmware == "" {
		firmware = strings.TrimSpace(strings.ToLower(vmMeta.Firmware))
	}
	if firmware != "bios" {
		firmware = "uefi"
	}

	// Bus elegido en el asistente: sata (seguro para Windows sin drivers),
	// scsi (virtio-scsi, recomendado para Linux) o virtio (VirtIO Block,
	// Linux con drivers).
	bus := strings.TrimSpace(strings.ToLower(payload.DiskBus))
	if bus == "" {
		if isWindows {
			bus = "sata"
		} else {
			bus = "scsi"
		}
	}
	switch bus {
	case "sata":
		if len(manifest.Disks) > 6 {
			return nil, nil, fmt.Errorf("the QEMU SATA controller supports at most 6 disks (manifest has %d); use scsi or virtio", len(manifest.Disks))
		}
	case "scsi":
		if len(manifest.Disks) > 31 {
			return nil, nil, fmt.Errorf("the QEMU SCSI controller supports at most 31 disks (manifest has %d)", len(manifest.Disks))
		}
	case "virtio":
		if len(manifest.Disks) > 16 {
			return nil, nil, fmt.Errorf("the QEMU VirtIO Block controller supports at most 16 disks (manifest has %d); use scsi", len(manifest.Disks))
		}
	default:
		return nil, nil, fmt.Errorf("unsupported disk bus for cross-restore to Proxmox: %q (use sata, scsi or virtio)", bus)
	}

	// Tamaño: override del operador, si no el del origen, si no defecto.
	cores := payload.Cores
	if cores <= 0 {
		cores = vmMeta.Hardware.NumCPU
	}
	if cores <= 0 {
		cores = 4
	}
	memMiB := payload.MemoryMiB
	if memMiB <= 0 {
		memMiB = int(vmMeta.Hardware.MemoryMB)
	}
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
		return nil, nil, fmt.Errorf("unsupported network model for cross-restore to Proxmox: %q (use e1000 or virtio)", netModel)
	}

	vmName := sanitizePVEName(payload.TargetName)
	if vmName == "" {
		base := sanitizePVEName(vmMeta.Name)
		if base == "" {
			base = sanitizePVEName(manifest.Host.Hostname)
		}
		if base == "" {
			base = "restored-vm"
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
		} else if vmMeta.SecureBoot {
			preEnrolled = "1"
		}
		cfg["efidisk0"] = fmt.Sprintf("%s:1,efitype=4m,pre-enrolled-keys=%s", storage, preEnrolled)
	} else {
		cfg["bios"] = "seabios"
	}

	// vTPM: petición explícita del operador, o la VM origen lo tenía y es un
	// Windows con EFI. El ESTADO del TPM de VMware NO migra: BitLocker puede
	// pedir la clave de recuperación.
	wantTPM := isWindows && firmware == "uefi" && vmMeta.TPM
	if payload.TPM != nil {
		wantTPM = *payload.TPM
	}
	if wantTPM {
		cfg["tpmstate0"] = fmt.Sprintf("%s:1,version=v2.0", storage)
	}

	// NICs: una por cada red declarada en el bloque vmware (mínimo 1), todas
	// en el bridge destino y desconectadas salvo petición.
	nicCount := len(vmMeta.Networks)
	if nicCount <= 0 {
		nicCount = 1
	}
	for i := 0; i < nicCount && i < 8; i++ {
		netSpec := fmt.Sprintf("%s,bridge=%s,link_down=1", netModel, bridge)
		if payload.NetLinkDown != nil && !*payload.NetLinkDown {
			netSpec = fmt.Sprintf("%s,bridge=%s", netModel, bridge)
		}
		cfg[fmt.Sprintf("net%d", i)] = netSpec
	}

	diskKeyMap := make(map[int]string, len(manifest.Disks))
	bootKey := ""
	for pos, d := range manifest.Disks {
		k := fmt.Sprintf("%s%d", bus, pos)
		targetBytes, _, _ := resolveDiskResize(d.Index, d.TotalBytes, payload.DiskResizes, payload.DiskResizeMode)
		gib := bytesToCeilGiB(targetBytes)
		spec := fmt.Sprintf("%s:%d", storage, gib)
		if bus == "scsi" {
			spec += ",discard=on,iothread=1"
		} else if bus == "virtio" {
			spec += ",discard=on"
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
	return "", fmt.Errorf("no active storage with 'images' content found in Proxmox")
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
				log.Warn("warning sgdisk -e in P2V", "dev", dev, "error", err.Error(), "out", out)
			}
		}
	}
	if _, err := exec.LookPath("partprobe"); err == nil {
		_, _ = runProbe(15, "partprobe", dev)
	} else if _, err := exec.LookPath("blockdev"); err == nil {
		_, _ = runProbe(15, "blockdev", "--rereadpt", dev)
	}

	// La ESP de la VM no tiene NVRAM propia: OVMF arranca desde EFI/Boot, así
	// que se copia allí el cargador real que contiene la partición restaurada.
	finalizeESPForVM(ctx, dev, disk, manifest, func(msg string) {
		if log != nil {
			log.Warn(msg)
		}
	})
}
