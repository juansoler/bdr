// Package rescue implementa el descubrimiento seguro de hardware y el asistente
// interactivo/CLI de restauración bare-metal (bdr-agent rescue), diseñado para
// ejecutarse como interfaz principal al arrancar la ISO oficial bdr-rescue o
// cualquier entorno Linux Live.
package rescue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CandidateDisk describe un disco físico detectado en el equipo destino.
type CandidateDisk struct {
	Name          string // sda, nvme0n1…
	Path          string // /dev/sda, /dev/nvme0n1…
	Model         string
	Serial        string
	SizeBytes     int64
	Removable     bool
	ReadOnly      bool
	BlockedReason string // no vacío si contiene el medio live montado o es de solo lectura
}

// Usable indica si el disco puede elegirse como destino de escritura destructiva.
func (d CandidateDisk) Usable() bool {
	return d.BlockedReason == "" && d.SizeBytes > 0 && !d.ReadOnly
}

// CurrentFirmwareMode detecta si el entorno live actual arrancó en UEFI o BIOS.
func CurrentFirmwareMode() string {
	if runtime.GOOS == "linux" {
		if _, err := os.Stat("/sys/firmware/efi"); err == nil {
			return "uefi"
		}
		return "bios"
	}
	return "desconocido"
}

// ActiveNetworkSummary devuelve las interfaces activas y sus direcciones IP.
func ActiveNetworkSummary() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil || len(addrs) == 0 {
			continue
		}
		var ips []string
		for _, a := range addrs {
			s := a.String()
			if strings.HasPrefix(s, "fe80:") {
				continue
			}
			ips = append(ips, s)
		}
		if len(ips) > 0 {
			out = append(out, fmt.Sprintf("%s: %s", iface.Name, strings.Join(ips, ", ")))
		}
	}
	return out
}

// KernelCmdlineParams recoge parámetros opcionales inyectados por arranque PXE/VM
// (bdr.server=..., bdr.code=..., bdr.disk_map=..., bdr.insecure=1,
// bdr.netbird_key=... para unirse a la malla NetBird antes de canjear,
// bdr.ntp=... para sincronizar el reloj de un entorno aislado).
type KernelCmdlineParams struct {
	ServerURL   string
	Code        string
	DiskMap     string
	InsecureTLS bool
	AutoConfirm bool
	NetBirdKey  string
	NTPServer   string
}

// ReadKernelCmdline lee /proc/cmdline en Linux (ignora errores en otros SO).
func ReadKernelCmdline() KernelCmdlineParams {
	raw, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return KernelCmdlineParams{}
	}
	return ParseKernelCmdline(string(raw))
}

// ParseKernelCmdline extrae los parámetros bdr.* de una línea de comandos del kernel.
func ParseKernelCmdline(line string) KernelCmdlineParams {
	var p KernelCmdlineParams
	for _, tok := range strings.Fields(line) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			if tok == "bdr.insecure" {
				p.InsecureTLS = true
			}
			continue
		}
		v = strings.Trim(v, `"'`)
		switch k {
		case "bdr.server":
			p.ServerURL = v
		case "bdr.code", "bdr.token", "bdr.restore_token":
			p.Code = v
		case "bdr.disk_map", "bdr.disks":
			p.DiskMap = v
		case "bdr.insecure":
			p.InsecureTLS = v == "1" || strings.EqualFold(v, "true")
		case "bdr.yes":
			p.AutoConfirm = v == "1" || strings.EqualFold(v, "true")
		case "bdr.netbird_key", "bdr.netbird_setup_key":
			p.NetBirdKey = v
		case "bdr.ntp", "bdr.ntp_server", "bdr.ntpserver":
			p.NTPServer = v
		}
	}
	return p
}

// DiscoverCandidateDisks enumera los discos de bloque del sistema y marca como
// bloqueados aquellos que tengan particiones montadas (incluido el USB/ISO de rescate).
func DiscoverCandidateDisks() ([]CandidateDisk, error) {
	if runtime.GOOS != "linux" {
		return nil, fmt.Errorf("la detección automática de discos físicos requiere Linux (SO actual: %s)", runtime.GOOS)
	}
	mounted := mountedBlockDevices()

	if disks, err := discoverViaLsblk(mounted); err == nil && len(disks) > 0 {
		return disks, nil
	}
	return discoverViaSysBlock(mounted)
}

type lsblkNode struct {
	Name       string      `json:"name"`
	Size       json.Number `json:"size"`
	Type       string      `json:"type"`
	Removable  any         `json:"rm"`
	ReadOnly   any         `json:"ro"`
	Model      string      `json:"model"`
	Serial     string      `json:"serial"`
	MountPoint string      `json:"mountpoint"`
	Children   []lsblkNode `json:"children"`
}

func asBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "1" || strings.EqualFold(x, "true")
	case float64:
		return x != 0
	default:
		return false
	}
}

func discoverViaLsblk(mounted map[string]string) ([]CandidateDisk, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "lsblk", "-b", "-J", "-o", "NAME,SIZE,TYPE,RM,RO,MODEL,SERIAL,MOUNTPOINT")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	var parsed struct {
		Blockdevices []lsblkNode `json:"blockdevices"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		return nil, err
	}
	var res []CandidateDisk
	for _, d := range parsed.Blockdevices {
		if d.Type != "disk" {
			continue
		}
		if strings.HasPrefix(d.Name, "loop") || strings.HasPrefix(d.Name, "ram") || strings.HasPrefix(d.Name, "zram") || strings.HasPrefix(d.Name, "sr") {
			continue
		}
		sz, _ := d.Size.Int64()
		devPath := "/dev/" + d.Name
		ro := asBool(d.ReadOnly)
		rm := asBool(d.Removable)
		reason := ""
		if ro {
			reason = "solo lectura"
		}
		if mnt := checkNodeMounted(d, mounted); mnt != "" {
			reason = "en uso / medio de rescate (" + mnt + ")"
		}
		res = append(res, CandidateDisk{
			Name:          d.Name,
			Path:          devPath,
			Model:         strings.TrimSpace(d.Model),
			Serial:        strings.TrimSpace(d.Serial),
			SizeBytes:     sz,
			Removable:     rm,
			ReadOnly:      ro,
			BlockedReason: reason,
		})
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Path < res[j].Path })
	return res, nil
}

func checkNodeMounted(n lsblkNode, mounted map[string]string) string {
	if strings.TrimSpace(n.MountPoint) != "" {
		return strings.TrimSpace(n.MountPoint)
	}
	if m, ok := mounted["/dev/"+n.Name]; ok {
		return m
	}
	for _, c := range n.Children {
		if m := checkNodeMounted(c, mounted); m != "" {
			return m
		}
	}
	return ""
}

func discoverViaSysBlock(mounted map[string]string) ([]CandidateDisk, error) {
	entries, err := os.ReadDir("/sys/block")
	if err != nil {
		return nil, err
	}
	var res []CandidateDisk
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") ||
			strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "sr") || strings.HasPrefix(name, "dm-") {
			continue
		}
		base := filepath.Join("/sys/block", name)
		sectors := readIntFile(filepath.Join(base, "size"))
		if sectors <= 0 {
			continue
		}
		ro := readIntFile(filepath.Join(base, "ro")) == 1
		rm := readIntFile(filepath.Join(base, "removable")) == 1
		model := readStrFile(filepath.Join(base, "device/model"))
		serial := readStrFile(filepath.Join(base, "device/serial"))
		devPath := "/dev/" + name

		reason := ""
		if ro {
			reason = "solo lectura"
		}
		for mdev, mp := range mounted {
			if mdev == devPath || strings.HasPrefix(mdev, devPath) {
				reason = "en uso / medio de rescate (" + mp + ")"
				break
			}
		}
		res = append(res, CandidateDisk{
			Name:          name,
			Path:          devPath,
			Model:         model,
			Serial:        serial,
			SizeBytes:     sectors * 512,
			Removable:     rm,
			ReadOnly:      ro,
			BlockedReason: reason,
		})
	}
	sort.Slice(res, func(i, j int) bool { return res[i].Path < res[j].Path })
	return res, nil
}

func mountedBlockDevices() map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		dev, mnt := fields[0], fields[1]
		if strings.HasPrefix(dev, "/dev/") {
			out[dev] = mnt
			if resolved, rerr := filepath.EvalSymlinks(dev); rerr == nil && strings.HasPrefix(resolved, "/dev/") {
				out[resolved] = mnt
			}
		}
	}
	return out
}

func readIntFile(p string) int64 {
	b, err := os.ReadFile(p)
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return v
}

func readStrFile(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
