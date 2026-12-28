// Runner de VMs de Proxmox (BACKUP_VM / RESTORE_VM). Ejecuta en el propio
// nodo PVE con privilegios de root.
//
// Backup: qm config → discos (volid) → pvesm path → qemu-nbd read-only →
// captura por segmentos al bucket del destino (misma tubería que imagen) →
// manifiesto con la configuración cruda de la VM (qm config).
//
// Restore in_place: qm stop → reescribe cada volumen vía qemu-nbd rw desde
// los objetos del destino (verificando SHA-256) → qm start.
// Restore new: qm create con la configuración del manifiesto (cores, RAM,
// BIOS, máquina, red, discos del mismo tamaño en el storage elegido) →
// escribe los discos → deja la VM lista para arrancar.
package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/image"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
	"github.com/juansoler/bdr/packages/version"
)

// VMRunner ejecuta backup/restore de VMs de Proxmox (en el nodo PVE).
type VMRunner struct {
	DataDir string
	Log     *logging.Logger
	// AgentID es la identidad del agente; se sella en el manifiesto
	// (agent_id). Sin él Validate rechaza la captura: la ISO de rescate
	// exige manifest_id, run_id y agent_id.
	AgentID string
}

// NewVMRunner crea el runner de VMs.
func NewVMRunner(dataDir string, log *logging.Logger) *VMRunner {
	return &VMRunner{DataDir: dataDir, Log: log}
}

// vmDisk es un disco de la VM: clave (scsi0…), volid y su ruta local.
type vmDisk struct {
	Key     string // scsi0, virtio0, efidisk0, tpmstate0…
	Volid   string // local-lvm:vm-105-disk-0
	Path    string // /dev/pve/vm-105-disk-0 (pvesm path)
	SizeG   int64  // tamaño en GiB (del parámetro size=)
	Fmt     string // formato real del volumen (qcow2 | raw), vía qemu-img
	Virtual int64  // tamaño virtual del disco en bytes (qemu-img)
	Total   int64  // bytes reales del volumen (stat tras conectar NBD)
}

// claves de disco en qm config (orden de prioridad para el arranque).
func isDiskKey(k string) bool {
	for _, p := range []string{"virtio", "scsi", "sata", "ide", "efidisk", "tpmstate"} {
		if strings.HasPrefix(k, p) && len(k) > len(p) {
			suffix := k[len(p):]
			if _, err := strconv.Atoi(suffix); err == nil {
				return true
			}
		}
	}
	return false
}

// parseQMConfig convierte la salida de qm config en un mapa clave→valor.
func parseQMConfig(out string) map[string]string {
	cfg := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, ": ")
		if !ok {
			continue
		}
		cfg[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return cfg
}

// parseSizeG extrae los GiB de un parámetro size= (64G, 1T, 528K…).
func parseSizeG(sizeParam string) int64 {
	sizeParam = strings.TrimSuffix(sizeParam, "B")
	if sizeParam == "" {
		return 0
	}
	unit := sizeParam[len(sizeParam)-1]
	num, err := strconv.ParseFloat(sizeParam[:len(sizeParam)-1], 64)
	if err != nil {
		return 0
	}
	switch unit {
	case 'T':
		return int64(num * 1024)
	case 'G':
		return int64(num)
	case 'M':
		return 1
	}
	return 0
}

// disksFromConfig resuelve los discos de la VM con su ruta local.
func disksFromConfig(ctx context.Context, cfg map[string]string) ([]vmDisk, error) {
	var keys []string
	for k := range cfg {
		if isDiskKey(k) {
			keys = append(keys, k)
		}
	}
	// Orden estable: tipo y luego índice.
	sortStrings(keys)
	var disks []vmDisk
	for _, k := range keys {
		v := cfg[k]
		fields := strings.Split(v, ",")
		volid := strings.TrimSpace(fields[0])
		if volid == "" || strings.Contains(v, "media=cdrom") {
			continue
		}
		d := vmDisk{Key: k, Volid: volid}
		for _, f := range fields[1:] {
			if s, ok := strings.CutPrefix(f, "size="); ok {
				d.SizeG = parseSizeG(s)
			}
		}
		out, err := runProbe(60, "pvesm", "path", volid)
		if err != nil {
			return nil, fmt.Errorf("pvesm path %s: %v", volid, err)
		}
		d.Path = strings.TrimSpace(out)
		// Formato y tamaño virtual reales del volumen: sin --format,
		// qemu-nbd trataría un qcow2 como raw y exportaría los bytes del
		// fichero, no el disco virtual.
		if info, ierr := runProbe(60, "qemu-img", "info", "--output=json", d.Path); ierr == nil {
			var qi struct {
				Format      string `json:"format"`
				VirtualSize int64  `json:"virtual-size"`
			}
			if json.Unmarshal([]byte(info), &qi) == nil {
				d.Fmt = qi.Format
				d.Virtual = qi.VirtualSize
			}
		}
		disks = append(disks, d)
	}
	return disks, nil
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func naturalSortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && naturalStringLess(s[j], s[j-1]); j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func naturalStringLess(a, b string) bool {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ca, cb := a[ia], b[ib]
		da := ca >= '0' && ca <= '9'
		db := cb >= '0' && cb <= '9'
		if da && db {
			ea := ia
			for ea < len(a) && a[ea] >= '0' && a[ea] <= '9' {
				ea++
			}
			eb := ib
			for eb < len(b) && b[eb] >= '0' && b[eb] <= '9' {
				eb++
			}
			na := strings.TrimLeft(a[ia:ea], "0")
			nb := strings.TrimLeft(b[ib:eb], "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			if ea-ia != eb-ib {
				return (ea - ia) < (eb - ib)
			}
			ia, ib = ea, eb
			continue
		}
		if ca != cb {
			return ca < cb
		}
		ia++
		ib++
	}
	return len(a[ia:]) < len(b[ib:])
}

// nbdConnect conecta un volumen a /dev/nbdN con qemu-nbd y devuelve la ruta
// del dispositivo.
//
// Fast-path directo sin qemu-nbd ni /dev/nbdN: para volúmenes de bloque raw
// (LVM-thin, ZFS zvol) o ficheros regulares .raw, se abre volumePath
// directamente (elimina la dependencia del módulo nbd y evita conflictos de
// lock de QEMU sobre volúmenes raw). Para qcow2 u otros formatos que requieren
// traducción, se conecta vía /dev/nbdN comprobando /sys/block/nbdN/pid y
// devolviendo el error real de qemu-nbd si falla.
func nbdConnect(ctx context.Context, volumePath, format string, readOnly bool) (string, func(), error) {
	var activatedLV string
	deactivate := func() {
		if activatedLV != "" {
			_, _ = runProbe(30, "lvchange", "-an", activatedLV)
		}
	}

	fi, statErr := os.Stat(volumePath)
	if statErr != nil {
		if vg, lv, isLVM := parseLVMDevPath(volumePath); isLVM {
			lvSpec := vg + "/" + lv
			if out, lerr := runProbe(30, "lvchange", "-ay", "-Ky", lvSpec); lerr != nil {
				return "", nil, fmt.Errorf("lvchange -ay -Ky %s failed: %v (%s)", lvSpec, lerr, strings.TrimSpace(out))
			}
			activatedLV = lvSpec
			for i := 0; i < 20; i++ {
				if fi2, err2 := os.Stat(volumePath); err2 == nil {
					fi = fi2
					statErr = nil
					break
				}
				select {
				case <-ctx.Done():
					deactivate()
					return "", nil, ctx.Err()
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
	}

	if statErr == nil {
		isRaw := format == "raw" || (format == "" && (fi.Mode()&os.ModeDevice != 0 || strings.HasSuffix(strings.ToLower(volumePath), ".raw")))
		if isRaw && (fi.Mode()&os.ModeDevice != 0 || fi.Mode().IsRegular()) {
			return volumePath, deactivate, nil
		}
	}

	if _, err := os.Stat("/dev/nbd0"); err != nil {
		// El módulo nbd no está cargado: se carga (el agente corre como
		// root en el nodo PVE).
		if out, merr := runProbe(30, "modprobe", "nbd", "max_part=8"); merr != nil {
			deactivate()
			return "", nil, fmt.Errorf("modprobe nbd max_part=8 failed: %v (%s)", merr, strings.TrimSpace(out))
		}
	}
	var lastErr error
	for n := 0; n < 8; n++ {
		dev := fmt.Sprintf("/dev/nbd%d", n)
		if _, err := os.Stat(dev); err != nil {
			continue
		}
		// Si /sys/block/nbdN/pid existe y no está vacío, ese dispositivo está
		// realmente conectado a un proceso qemu-nbd activo: saltar.
		if pidBytes, perr := os.ReadFile(fmt.Sprintf("/sys/block/nbd%d/pid", n)); perr == nil && len(strings.TrimSpace(string(pidBytes))) > 0 {
			continue
		}
		args := []string{"qemu-nbd", "--cache=none", "--connect=" + dev}
		if format != "" {
			args = append(args, "--format="+format)
		}
		if readOnly {
			args = append(args, "--read-only")
		}
		args = append(args, volumePath)
		out, err := runProbe(30, args[0], args[1:]...)
		if err != nil && readOnly && format == "qcow2" && (strings.Contains(out, "Failed to get") || strings.Contains(err.Error(), "Failed to get") || strings.Contains(out, "lock") || strings.Contains(err.Error(), "lock")) {
			// Fallback solo lectura cuando QEMU mantiene lock de escritura sobre el qcow2.
			optSpec := fmt.Sprintf("driver=qcow2,file.driver=file,file.filename=%s,file.locking=off", volumePath)
			out2, err2 := runProbe(30, "qemu-nbd", "--cache=none", "--read-only", "--connect="+dev, "--image-opts", optSpec)
			if err2 == nil {
				err = nil
			} else {
				err = fmt.Errorf("%v (%s)", err2, strings.TrimSpace(out2))
			}
		}
		if err != nil {
			lastErr = fmt.Errorf("qemu-nbd on %s (%s): %v %s", dev, volumePath, err, strings.TrimSpace(out))
			continue
		}
		cleanup := func() {
			_, _ = runProbe(30, "qemu-nbd", "--disconnect", dev)
			deactivate()
		}
		return dev, cleanup, nil
	}
	deactivate()
	if lastErr != nil {
		return "", nil, lastErr
	}
	return "", nil, fmt.Errorf("no free /dev/nbdN — run on the node: modprobe nbd max_part=8 (and check active qemu-nbd processes)")
}

// blockDeviceSize devuelve la capacidad en bytes de un dispositivo de
// bloque: blockdev --getsize64, con fallback a /sys/block/<n>/size × 512
// o tamaño del fichero si es un .raw regular.
func blockDeviceSize(dev string) int64 {
	if out, err := runProbe(30, "blockdev", "--getsize64", dev); err == nil {
		if n, perr := strconv.ParseInt(strings.TrimSpace(out), 10, 64); perr == nil {
			return n
		}
	}
	base := filepath.Base(dev)
	if data, err := os.ReadFile("/sys/class/block/" + base + "/size"); err == nil {
		if sectors, perr := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64); perr == nil {
			return sectors * 512
		}
	}
	if fi, err := os.Stat(dev); err == nil && fi.Mode().IsRegular() {
		return fi.Size()
	}
	return 0
}

// waitNBDSize espera a que el dispositivo NBD exponga al menos min bytes
// (qemu-nbd --connect retorna antes de que el kernel actualice el tamaño).
func waitNBDSize(ctx context.Context, dev string, min int64) int64 {
	for i := 0; i < 30; i++ {
		s := blockDeviceSize(dev)
		if s >= min && min > 0 {
			return s
		}
		if s > 0 && min <= 0 {
			return s
		}
		select {
		case <-ctx.Done():
			return s
		case <-time.After(500 * time.Millisecond):
		}
	}
	return blockDeviceSize(dev)
}

// preparedPVEDisks contiene la configuración y los discos listos para lectura
// tras aplicar el modo de consistencia pedido (shutdown o snapshot).
type preparedPVEDisks struct {
	Config      map[string]string
	Name        string
	Disks       []vmDisk
	Consistency string
	cleanup     func()
}

// preparePVEDisks lee la configuración de la VM, resuelve sus discos y aplica
// el modo de consistencia ("shutdown" o "snapshot"). Si restartAfterShutdown es
// true (backup frío), rearranca la VM al ejecutar cleanup; en migraciones se
// pasa false para dejarla apagada y evitar conflictos de red en el destino.
func (r *VMRunner) preparePVEDisks(ctx context.Context, vmid int, nameOverride, consistencyMode string, restartAfterShutdown bool,
	progress func(percent int, msg string, bytesDone int64)) (*preparedPVEDisks, error) {

	cfgOut, err := runProbe(60, "qm", "config", strconv.Itoa(vmid))
	if err != nil {
		return nil, &CodeError{Code: "E_VM_CONFIG", Message: err.Error()}
	}
	cfg := parseQMConfig(cfgOut)
	name := nameOverride
	if name == "" {
		name = cfg["name"]
	}

	disks, err := disksFromConfig(ctx, cfg)
	if err != nil {
		return nil, &CodeError{Code: "E_VM_DISKS", Message: err.Error()}
	}
	if len(disks) == 0 {
		return nil, &CodeError{Code: "E_VM_DISKS", Message: "the VM has no capturable disks"}
	}

	var cleanups []func()
	runCleanups := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}

	consistency := "cold_stopped"
	captureDisks := disks
	if statusOut, serr := runProbe(30, "qm", "status", strconv.Itoa(vmid)); serr == nil && parseQMStatus(statusOut) == "running" {
		if consistencyMode == "shutdown" {
			progress(0, fmt.Sprintf("shutting down VM %d for cold operation", vmid), 0)
			r.Log.Info("shutting down VM", "vmid", vmid)
			if _, sdErr := runProbe(210, "qm", "shutdown", strconv.Itoa(vmid), "--timeout", "180"); sdErr != nil {
				return nil, &CodeError{Code: "E_VM_SHUTDOWN", Message: fmt.Sprintf("could not shut down VM %d cleanly: %v", vmid, sdErr)}
			}
			if restartAfterShutdown {
				cleanups = append(cleanups, func() {
					if ctx.Err() != nil {
						return
					}
					r.Log.Info("restarting VM after cold backup", "vmid", vmid)
					if _, stErr := runProbe(120, "qm", "start", strconv.Itoa(vmid)); stErr != nil {
						r.Log.Warn("could not restart VM after cold backup", "vmid", vmid, "err", stErr)
					}
				})
			}
			consistency = "cold_shutdown"
		} else {
			cleanupOrphanBDRSnapshots(vmid, r.Log)
			okHeadroom, reason := snapshotStorageHasHeadroom(disks)
			if !okHeadroom {
				warnMsg := fmt.Sprintf("skipping snapshot (%s); continuing live read (live_unquiesced)", reason)
				progress(0, warnMsg, 0)
				r.Log.Warn(warnMsg, "vmid", vmid)
				consistency = "live_unquiesced"
			} else {
				snapName := fmt.Sprintf("bdr-snap-%d", time.Now().UTC().Unix())
				_, freezeErr := runProbe(30, "qm", "guest", "cmd", strconv.Itoa(vmid), "fsfreeze-freeze")
				froze := freezeErr == nil
				_, snapErr := runProbe(120, "qm", "snapshot", strconv.Itoa(vmid), snapName, "--vmstate", "0")
				if froze {
					_, _ = runProbe(30, "qm", "guest", "cmd", strconv.Itoa(vmid), "fsfreeze-thaw")
				}
				if snapErr != nil {
					warnMsg := fmt.Sprintf("storage does not support snapshots (%v); continuing live read (live_unquiesced)", snapErr)
					progress(0, warnMsg, 0)
					r.Log.Warn(warnMsg, "vmid", vmid)
					consistency = "live_unquiesced"
				} else {
					cleanups = append(cleanups, func() {
						if _, derr := runProbe(120, "qm", "delsnapshot", strconv.Itoa(vmid), snapName, "--force"); derr != nil {
							r.Log.Warn("could not remove temporary snapshot", "vmid", vmid, "snapshot", snapName, "err", derr)
						}
					})
					snapDisks, diskCleanup, rerr := resolveSnapshotDisks(vmid, snapName, disks, r.Log)
					if rerr != nil {
						warnMsg := fmt.Sprintf("snapshot created but could not expose snapshot volumes (%v); continuing live read (live_unquiesced)", rerr)
						progress(0, warnMsg, 0)
						r.Log.Warn(warnMsg, "vmid", vmid)
						consistency = "live_unquiesced"
					} else {
						cleanups = append(cleanups, diskCleanup)
						captureDisks = snapDisks
						if froze {
							consistency = "quiesced"
						} else {
							consistency = "crash_consistent"
						}
						r.Log.Info("capturing from Proxmox snapshot", "vmid", vmid, "snapshot", snapName, "consistency", consistency)
					}
				}
			}
		}
	}

	return &preparedPVEDisks{
		Config:      cfg,
		Name:        name,
		Disks:       captureDisks,
		Consistency: consistency,
		cleanup:     runCleanups,
	}, nil
}

// BackupVM captura los discos de la VM al bucket del destino.
func (r *VMRunner) BackupVM(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.BackupVMJobPayload, progress func(percent int, msg string, bytesDone int64)) (res json.RawMessage, err error) {

	prep, err := r.preparePVEDisks(ctx, payload.VMID, payload.Name, payload.ConsistencyMode, true, progress)
	if err != nil {
		return nil, err
	}
	defer prep.cleanup()
	cfg := prep.Config
	name := prep.Name
	captureDisks := prep.Disks
	consistency := prep.Consistency
	disks := captureDisks

	// Los objetos se agrupan como
	// backup/<nodo-proxmox>/<vm>/<fecha>/vm/<segmentos y manifiesto>.
	guest := name
	if guest == "" {
		guest = fmt.Sprintf("vm%d", payload.VMID)
	}
	machine := guestMachine(payload.Node, guest)
	date := time.Now().UTC().Format(dateFormat)
	dest, err := newUploadDestWithResume(ctx, creds, "vm", machine, date, payload.ResumePrefix, payload.RetentionDays)
	if err != nil {
		return nil, err
	}
	defer func() { attachCleanupPrefix(err, dest) }()
	if objs, existingBytes := dest.ExistingStats(); objs > 0 {
		progress(0, fmt.Sprintf("resuming in %s (%d objects, %s already in target)", dest.Prefix(), objs, humanBytes(existingBytes)), 0)
	}
	start := time.Now()

	manifest := &pkgimg.Manifest{
		SchemaVersion:            1,
		ManifestID:               fmt.Sprintf("vm-%d-%d", payload.VMID, start.UnixMilli()),
		RunID:                    payload.InstanceID,
		AgentID:                  r.AgentID,
		Host:                     pkgimg.Host{Hostname: name, OSFamily: guestOSFamily(cfg["ostype"]), OSVersion: cfg["ostype"], Arch: runtime.GOARCH},
		Kind:                     "vm",
		ImageMode:                pkgimg.ModeRawDisk,
		Consistency:              consistency,
		CapturedAt:               start.UTC().Format(time.RFC3339),
		UnallocatedBytesCaptured: true,
		Tooling:                  pkgimg.Tooling{AgentVersion: version.Version},
		VM:                       &pkgimg.VM{VMID: payload.VMID, Name: name, Node: payload.Node, Config: cfg},
	}

	result := contracts.ImageJobResult{Disks: []contracts.ImageDiskResult{}}
	bytesDone := int64(0)
	var totalAll int64
	for _, d := range captureDisks {
		if fi, err := os.Stat(d.Path); err == nil {
			d.Total = fi.Size()
			totalAll += fi.Size()
		}
	}
	prog := func(done, total int64, msg string) {
		pct := 0
		if totalAll > 0 {
			pct = int((done * 90) / totalAll)
		}
		progress(pct, msg, done)
	}

	for i, d := range captureDisks {
		if err := ctx.Err(); err != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		progress((i*90)/len(disks), fmt.Sprintf("conectando %s (%s)", d.Volid, d.Key), bytesDone)
		dev, cleanup, err := nbdConnect(ctx, d.Path, d.Fmt, true)
		if err != nil {
			return nil, &CodeError{Code: "E_VM_NBD", Message: fmt.Sprintf("%s: %v", d.Volid, err)}
		}
		disk := pkgimg.Disk{Index: i, DevicePath: dev, Table: d.Volid}
		// Tamaño virtual del disco (qemu-img): es el tamaño del disco que ve
		// el huésped; blockdev sobre el NBD con qcow2 como raw devolvería el
		// tamaño del fichero, no el del disco.
		disk.TotalBytes = d.Virtual
		if disk.TotalBytes <= 0 {
			disk.TotalBytes = d.SizeG << 20
		}
		// Espera activa: el kernel puede tardar en exponer el tamaño del
		// NBD tras el connect; una lectura prematura daría streams vacíos.
		if got := waitNBDSize(ctx, dev, disk.TotalBytes); got > 0 {
			disk.TotalBytes = got
		}
		if disk.TotalBytes <= 0 {
			cleanup()
			return nil, &CodeError{Code: "E_VM_NBD",
				Message: fmt.Sprintf("could not determine the size of %s (%s)", d.Volid, dev)}
		}
		src, err := os.Open(dev)
		if err != nil {
			cleanup()
			return nil, &CodeError{Code: "E_IMAGE_OPEN", Message: fmt.Sprintf("%s: %v", dev, err)}
		}
		r.Log.Info("capturando volumen", "volid", d.Volid, "nbd", dev, "bytes", disk.TotalBytes)
		stats, cerr := captureSource(ctx, dest, src, disk, manifest, prog, &bytesDone)
		_ = src.Close()
		cleanup()
		if cerr != nil {
			return nil, cerr
		}
		result.Disks = append(result.Disks, contracts.ImageDiskResult{
			Index: i, Device: d.Volid, TotalBytes: disk.TotalBytes, Segments: stats.Streams, SHA256: stats.DiskSHA256,
		})
		result.BytesTotal += disk.TotalBytes
		result.BytesUploaded += stats.BytesUploaded
	}

	out, err := finishCapture(ctx, dest, manifest, "vm", progress, bytesDone)
	if err != nil {
		return nil, err
	}
	result.ManifestID = manifest.ManifestID
	result.ManifestKey = out.manifestKey
	result.DurationMS = time.Since(start).Milliseconds()
	r.Log.Info("full VM capture",
		"leidos", humanBytes(result.BytesTotal), "subidos", humanBytes(result.BytesUploaded))

	// Punto de restauración: el resultado viaja en el job; el servidor lo
	// registra como restore point kind=vm.
	return json.Marshal(map[string]any{
		"manifest_id":       result.ManifestID,
		"manifest_key":      result.ManifestKey,
		"manifest_sha256":   manifest.Tooling.ManifestSHA256,
		"vmid":              payload.VMID,
		"name":              name,
		"disks":             result.Disks,
		"bytes_total":       result.BytesTotal,
		"bytes_uploaded":    result.BytesUploaded,
		"duration_ms":       result.DurationMS,
		"kopia_snapshot_id": result.KopiaSnapshotID,
	})
}

// RestoreVM repone los discos de una VM desde el manifiesto del destino.
func (r *VMRunner) RestoreVM(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.RestoreVMJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	// Restauración: lee por clave completa (payload.ManifestKey), que ya
	// incluye máquina/fecha en los puntos creados con la estructura nueva.
	dest, err := newUploadDest(ctx, creds, "vm", "", "", 0)
	if err != nil {
		return nil, err
	}

	mb, err := dest.getManifest(ctx, payload.ManifestKey)
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: err.Error()}
	}
	parsedManifest, err := pkgimg.UnManifestForRestore(mb)
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "invalid manifest: " + err.Error()}
	}
	manifest := *parsedManifest
	if err := manifest.VerifyStructure(); err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "manifest integrity check failed: " + err.Error()}
	}

	targetVMID := payload.TargetVMID
	if payload.Mode != "new" && payload.Mode != "in_place" {
		payload.Mode = "in_place"
	}

	var p2vDiskKeys map[int]string
	isP2V := manifest.VM == nil
	isCrossVMware := false
	if isP2V {
		if manifest.Kind != "image" {
			// Un manifiesto v2 de VMware también puede restaurarse en
			// Proxmox (cross-hipervisor): la topología se sintetiza del
			// bloque vmware y el contenido del disco es raw como en el P2V.
			if manifest.SchemaVersion == pkgimg.SchemaVersionV2 && manifest.Provider == pkgimg.ProviderVMware && manifest.Kind == "vm" {
				if payload.Mode != "new" {
					return nil, &CodeError{Code: "E_VALIDATION",
						Message: "restoring a VMware backup in Proxmox requires mode=new (cross-hypervisor restore always creates a new VM)"}
				}
				isCrossVMware = true
			} else {
				return nil, &CodeError{Code: "E_VALIDATION", Message: "the manifest is neither a VM nor a machine image"}
			}
		}
		if payload.Mode != "new" {
			return nil, &CodeError{Code: "E_VALIDATION", Message: "restoring a full image in Proxmox requires mode=new"}
		}
		storage := strings.TrimSpace(payload.TargetStorage)
		if storage == "" && !isCrossVMware {
			storage, err = defaultPVEImageStorage()
			if err != nil {
				return nil, &CodeError{Code: "E_VM_CREATE", Message: err.Error()}
			}
			payload.TargetStorage = storage
		}
		var vmMeta *pkgimg.VM
		var keyMap map[int]string
		var serr error
		if isCrossVMware {
			// El storage es OBLIGATORIO en cross: el asistente lo pregunta
			// (sin valor seguro por defecto que pueda llenar un storage
			// equivocado).
			vmMeta, keyMap, serr = synthesizeVMwareToPVE(manifest, payload, storage)
		} else {
			vmMeta, keyMap, serr = synthesizeP2VConfig(manifest, payload, storage)
		}
		if serr != nil {
			return nil, &CodeError{Code: "E_VALIDATION", Message: serr.Error()}
		}
		manifest.VM = vmMeta
		p2vDiskKeys = keyMap
	}
	targetCfg := manifest.VM.Config

	// Estado de reanudación: los streams escritos y verificados en un
	// intento anterior se saltan; el estado se elimina al terminar bien.
	// Solo en in_place, donde el volumen destino persiste entre intentos: en
	// new, un fallo destruye la VM creada y el reintento escribe sobre un
	// volumen vacío, así que saltar segmentos los dejaría a ceros.
	var resume *restoreState
	if payload.Mode == "in_place" {
		resume = loadRestoreState(r.DataDir, payload.ManifestKey, "vm:"+strconv.Itoa(targetVMID))
		if len(resume.Done) > 0 {
			r.Log.Info("resuming VM restore", "vmid", targetVMID, "streams_completados", len(resume.Done))
		}
	}

	// Si la restauración como instancia nueva falla a mitad, la VM creada
	// es basura: se destruye automáticamente (con --purge).
	createdVM := false
	lockedVM := false
	lockVM := func() {
		if _, lerr := runProbe(30, "qm", "set", strconv.Itoa(targetVMID), "--lock", "restore"); lerr == nil {
			lockedVM = true
		}
	}
	unlockVM := func() {
		if !lockedVM {
			return
		}
		_, _ = runProbe(30, "qm", "unlock", strconv.Itoa(targetVMID))
		lockedVM = false
	}
	destroyIfNew := func(reason string) {
		if !createdVM {
			return
		}
		unlockVM()
		if _, derr := runProbe(60, "qm", "destroy", strconv.Itoa(targetVMID), "--purge"); derr == nil {
			r.Log.Info("created VM destroyed after restore failure", "vmid", targetVMID, "motivo", reason)
		} else {
			r.Log.Warn("could not destroy the VM after the failure (it may have been started manually); delete it manually", "vmid", targetVMID)
		}
	}

	if payload.Mode == "new" {
		// Nueva VM con la configuración del manifiesto.
		targetVMID, err = resolveTargetVMID(targetVMID, payload.VMIDPolicy)
		if err != nil {
			code := "E_VM_CREATE"
			if strings.Contains(err.Error(), "already exists") {
				code = "E_VMID_CONFLICT"
			}
			return nil, &CodeError{Code: code, Message: err.Error()}
		}
		// Pre-vuelo: espacio libre en el storage destino (usa el tamaño
		// efectivo de cada disco tras aplicar disk_resizes).
		required := int64(0)
		for _, d := range manifest.Disks {
			eff, _, _ := resolveDiskResize(d.Index, d.TotalBytes, payload.DiskResizes, payload.DiskResizeMode)
			required += eff
		}
		if required > 0 && payload.TargetStorage != "" {
			if free, ferr := storageFreeBytes(payload.TargetStorage); ferr == nil && free >= 0 && free < required {
				return nil, &CodeError{Code: "E_VM_CREATE",
					Message: fmt.Sprintf("insufficient space in storage %s: free %s, required %s (VM %d + disks)",
						payload.TargetStorage, humanBytes(free), humanBytes(required), targetVMID)}
			}
		}
		// PVE→PVE nativo: si se pidió cambiar el tamaño de algún disco,
		// actualizar size=<N>G en targetCfg antes de crear la VM nueva.
		if !isP2V && len(payload.DiskResizes) > 0 {
			for _, d := range manifest.Disks {
				eff, _, resized := resolveDiskResize(d.Index, d.TotalBytes, payload.DiskResizes, payload.DiskResizeMode)
				if !resized {
					continue
				}
				origKey := manifestKeyForDisk(manifest, d.Index)
				if origKey == "" {
					continue
				}
				if origVal, ok := targetCfg[origKey]; ok && origVal != "" {
					targetCfg[origKey] = overridePVEDiskSizeG(origVal, bytesToCeilGiB(eff))
				}
			}
		}
		name := payload.TargetName
		if name == "" {
			name = manifest.VM.Name
		}
		args, diskArgs := buildNewVMCreatePlanWithOptions(targetVMID, name, targetCfg, payload.TargetStorage, payload.StorageMap, payload.BridgeMap, payload.NetLinkDown)
		r.Log.Info("qm create", "args", strings.Join(args, " "))
		progress(1, "qm create "+strings.Join(args, " "), 0)
		if _, err := runProbe(120, "qm", args...); err != nil {
			return nil, &CodeError{Code: "E_VM_CREATE", Message: err.Error()}
		}
		createdVM = true
		// Adjuntar cada disco con qm set (comando en el log del job).
		for i, da := range diskArgs {
			msg := fmt.Sprintf("qm set %d %s", targetVMID, da)
			progress(2+i, msg, 0)
			r.Log.Info("qm set", "args", msg)
			if _, err := runProbe(120, "qm", "set", strconv.Itoa(targetVMID), da); err != nil {
				destroyIfNew(fmt.Sprintf("failed attaching %s: %v", da, err))
				return nil, &CodeError{Code: "E_VM_CREATE",
					Message: fmt.Sprintf("%s: %v", da, err)}
			}
		}
		// Reaplicar el orden de arranque una vez que todos los discos existen
		// para que Proxmox asigne bootindex al volumen recién creado.
		if bootCfg := strings.TrimSpace(targetCfg["boot"]); bootCfg != "" {
			_, _ = runProbe(30, "qm", "set", strconv.Itoa(targetVMID), "--boot="+bootCfg)
		}
		// La config de la VM nueva (pvesm genera volids distintos).
		cfgOut, cerr := runProbe(60, "qm", "config", strconv.Itoa(targetVMID))
		if cerr != nil {
			destroyIfNew("could not read the created VM config")
			return nil, &CodeError{Code: "E_VM_CONFIG", Message: cerr.Error()}
		}
		targetCfg = parseQMConfig(cfgOut)
		lockVM()
	} else {
		// in_place: detener la VM para escribir los volúmenes con seguridad.
		_, _ = runProbe(300, "qm", "stop", strconv.Itoa(targetVMID))
		time.Sleep(2 * time.Second)
		lockVM()
	}

	// Fase común de restauración: reescribir cada disco y arrancar. En
	// modo new, cualquier fallo destruye la VM creada (cleanup).
	writeAndFinish := func() (json.RawMessage, error) {
		// Mapear discos del manifiesto a volúmenes del VM destino (por clave).
		cfgOut, err := runProbe(60, "qm", "config", strconv.Itoa(targetVMID))
		if err != nil {
			return nil, &CodeError{Code: "E_VM_CONFIG", Message: err.Error()}
		}
		targetVolumes := parseQMConfig(cfgOut)

		done := 0
		var bytesWritten int64
		totalStreams := len(manifest.Streams)
		for _, d := range manifest.Disks {
			key := fmt.Sprintf("disk%d", d.Index)
			var origKey string
			if p2vDiskKeys != nil {
				origKey = p2vDiskKeys[d.Index]
			} else {
				// La clave original del disco vive en la config de la VM origen.
				origKey = manifestKeyForDisk(manifest, d.Index)
			}
			if origKey == "" {
				origKey = key
			}
			volid := targetVolumes[origKey]
			if volid == "" {
				r.Log.Warn("no target volume for the disk; skipping", "disk", origKey)
				continue
			}
			fields := strings.Split(volid, ",")
			volid = strings.TrimSpace(fields[0])
			vpath, err := runProbe(60, "pvesm", "path", volid)
			if err != nil {
				return nil, &CodeError{Code: "E_VM_DISKS", Message: fmt.Sprintf("%s: %v", volid, err)}
			}
			vpath = strings.TrimSpace(vpath)

			progress(10+(done*80)/maxInt(totalStreams, 1),
				fmt.Sprintf("reescribiendo %s (%s)", volid, origKey), bytesWritten)
			format := ""
			if info, ierr := runProbe(60, "qemu-img", "info", "--output=json", vpath); ierr == nil {
				var qi struct {
					Format string `json:"format"`
				}
				if json.Unmarshal([]byte(info), &qi) == nil {
					format = qi.Format
				}
			}
			dev, cleanup, nerr := nbdConnect(ctx, vpath, format, false)
			if nerr != nil {
				return nil, &CodeError{Code: "E_VM_NBD", Message: fmt.Sprintf("%s: %v", volid, nerr)}
			}
			// Espera al tamaño esperado del disco según el manifiesto.
			expected := int64(0)
			for _, s := range manifest.Streams {
				if s.Disk == d.Index && s.Offset+s.Bytes > expected {
					expected = s.Offset + s.Bytes
				}
			}
			devSize := waitNBDSize(ctx, dev, expected)
			if devSize <= 0 {
				devSize = expected
			}
			isAuxDisk := strings.HasPrefix(origKey, "efidisk") || strings.HasPrefix(origKey, "tpmstate")
			origDiskSize := expected
			if d.TotalBytes > origDiskSize {
				origDiskSize = d.TotalBytes
			}
			targetBytes, resizeMode, resized := resolveDiskResize(d.Index, origDiskSize, payload.DiskResizes, payload.DiskResizeMode)
			if isAuxDisk {
				resized = false
			}
			if !isAuxDisk && resized && targetBytes < origDiskSize {
				if targetBytes > 0 && devSize > 0 && devSize < targetBytes {
					cleanup()
					return nil, &CodeError{
						Code: "E_VM_DISKS",
						Message: fmt.Sprintf("target volume %s (%s) is smaller (%s) than requested size (%s)",
							volid, origKey, humanBytes(devSize), humanBytes(targetBytes)),
					}
				}
			} else if !isAuxDisk && origDiskSize > 0 && devSize > 0 && devSize < origDiskSize {
				cleanup()
				return nil, &CodeError{
					Code: "E_VM_DISKS",
					Message: fmt.Sprintf("target volume %s (%s) is smaller (%s) than source disk %d (%s)",
						volid, origKey, humanBytes(devSize), d.Index, humanBytes(origDiskSize)),
				}
			}

			verify := payload.Verify == nil || *payload.Verify
			needCoWResize := !isAuxDisk && resized && (targetBytes < origDiskSize || resizeMode != contracts.DiskResizeModeKeep)
			if needCoWResize {
				var diskStreams []pkgimg.Stream
				var streamTotal int64
				for _, s := range manifest.Streams {
					if s.Disk != d.Index {
						continue
					}
					diskStreams = append(diskStreams, s)
					if s.Offset+s.Bytes > streamTotal {
						streamTotal = s.Offset + s.Bytes
					}
				}
				progress(10+(done*80)/maxInt(totalStreams, 1),
					fmt.Sprintf("redimensionando %s (%s → %s, modo %s)", volid, humanBytes(origDiskSize), humanBytes(devSize), resizeMode), bytesWritten)
				rerr := restoreDiskWithCoWResize(ctx, dest, BareMetalDiskTarget{
					DiskIndex:  d.Index,
					TargetPath: dev,
					DeviceSize: devSize,
					ResizeMode: resizeMode,
				}, d, diskStreams, streamTotal, BareMetalRestoreOptions{
					Verify:  verify,
					FixBoot: isP2V,
				}, func(p BareMetalProgress) {
					progress(10+(done*80)/maxInt(totalStreams, 1),
						fmt.Sprintf("%s %s (%s / %s)", p.Phase, origKey, humanBytes(p.BytesDone), humanBytes(p.BytesTotal)), bytesWritten)
				}, func(warn string) {
					progress(10, warn, bytesWritten)
					r.Log.Warn(warn)
				})
				if rerr != nil {
					cleanup()
					return nil, &CodeError{Code: "E_VM_DISKS", Message: fmt.Sprintf("disk resize failed for %s: %v", volid, rerr)}
				}
				done += len(diskStreams)
			} else {
				dst, oerr := os.OpenFile(dev, os.O_WRONLY, 0)
				if oerr != nil {
					cleanup()
					return nil, &CodeError{Code: "E_VM_NBD", Message: fmt.Sprintf("%s: %v", dev, oerr)}
				}
				werr := writeStreams(ctx, dest, manifest, d.Index, dst, devSize, resume,
					func(n int) {
						done++
						progress(10+(done*80)/maxInt(totalStreams, 1),
							fmt.Sprintf("segmento %d/%d", done, totalStreams), bytesWritten)
					}, func(warn string) {
						progress(10, warn, bytesWritten)
						r.Log.Warn(warn)
					})
				_ = dst.Sync()
				_ = dst.Close()
				if werr != nil {
					cleanup()
					return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: werr.Error()}
				}
				if verify && !resized {
					progress(90, fmt.Sprintf("verifying bit-for-bit %s (%s) before booting", volid, origKey), bytesWritten)
					_, _ = runProbe(60, "blockdev", "--flushbufs", dev)
					lastVerifyReport := time.Now()
					verr := image.VerifyTargetDisk(ctx, dev, manifest, d.Index, devSize, func(doneBytes, totalBytes int64) {
						if totalBytes <= 0 {
							return
						}
						if time.Since(lastVerifyReport) < 5*time.Second && doneBytes < totalBytes {
							return
						}
						lastVerifyReport = time.Now()
						pct := verifyProgressPercent(doneBytes, totalBytes)
						progress(pct, fmt.Sprintf("verifying bit-for-bit %s (%s): %s / %s",
							volid, origKey, humanBytes(doneBytes), humanBytes(totalBytes)), bytesWritten)
					})
					if verr != nil {
						cleanup()
						return nil, &CodeError{Code: "E_RESTORE_VERIFY",
							Message: fmt.Sprintf("physical verification failed at %s: %v", volid, verr)}
					}
					r.Log.Info("bit-for-bit physical verification OK", "volid", volid, "disk", origKey)
				}
				if resized && devSize > origDiskSize && strings.EqualFold(d.Table, "gpt") {
					if _, err := runProbe(20, "sgdisk", "-e", dev); err != nil {
						r.Log.Warn("sgdisk -e tras ampliar disco", "dev", dev, "error", err.Error())
					}
				}
			}
			image.PruneExcludedPaths(ctx, dev, manifest, d.Index, func(warn string) {
				r.Log.Warn(warn)
			})
			if isP2V {
				finalizeP2VDiskBoot(ctx, dev, devSize, d, manifest, r.Log)
			}
			_, _ = runProbe(30, "sync")
			_, _ = runProbe(60, "blockdev", "--flushbufs", dev)
			bytesWritten += d.TotalBytes
			cleanup()
		}

		if payload.Mode == "new" && (payload.TargetName != "" || manifest.VM.Config["onboot"] == "1") {
			_, _ = runProbe(30, "qm", "set", strconv.Itoa(targetVMID), "--onboot=1")
		}
		unlockVM()
		// Arranca la VM restaurada (en new porque es una máquina nueva; en
		// in_place porque la detuvimos para escribir), salvo que el operador
		// pidiera explícitamente dejarla apagada.
		if payload.StartAfterRestore == nil || *payload.StartAfterRestore {
			_, _ = runProbe(300, "qm", "start", strconv.Itoa(targetVMID))
		}

		verify := payload.Verify == nil || *payload.Verify
		return json.Marshal(map[string]any{
			"vmid":            targetVMID,
			"mode":            payload.Mode,
			"segments":        totalStreams,
			"bytes":           bytesWritten,
			"manifest_id":     manifest.ManifestID,
			"manifest_sha256": manifest.Tooling.ManifestSHA256,
			"verified":        verify,
		})
	}

	out, ferr := writeAndFinish()
	if ferr != nil {
		destroyIfNew(ferr.Error())
		return nil, ferr
	}
	// Restauración completa: el estado de reanudación ya no hace falta.
	if resume != nil {
		resume.Clear()
	}
	return out, nil
}

// writeStreams escribe en el destino los segmentos del disco indicado,
// verificando el SHA-256 de cada uno. Con resume != nil, los streams ya
// completados en un intento anterior se saltan (reanudación) y cada stream
// escrito y verificado se registra en el estado. Las escrituras se recortan
// al tamaño real del dispositivo (un efidisk/tpmstate nuevo puede diferir
// en unos KB del original; los ceros que no caben se omiten con aviso).
func writeStreams(ctx context.Context, dest uploadDest, manifest pkgimg.Manifest, diskIdx int,
	dst io.WriterAt, devSize int64, resume *restoreState,
	onSeg func(n int), warn func(string)) error {

	for _, s := range manifest.Streams {
		if s.Disk != diskIdx {
			continue
		}
		if resume != nil && resume.Has(s.Name) {
			onSeg(1) // ya escrito y verificado en un intento anterior
			continue
		}
		// Recorte al dispositivo: lo que quede fuera de su tamaño no se
		// escribe (solo tiene sentido si el volumen nuevo es algo menor).
		if s.Offset >= devSize {
			warn(fmt.Sprintf("segment %s outside the target device (%d >= %d); skipped", s.Name, s.Offset, devSize))
			continue
		}
		writeLen := s.Bytes
		if s.Offset+writeLen > devSize {
			writeLen = devSize - s.Offset
			warn(fmt.Sprintf("segment %s trimmed from %d to %d bytes (target volume size)", s.Name, s.Bytes, writeLen))
		}
		if s.Zero {
			zero := make([]byte, writeLen)
			if _, err := dst.WriteAt(zero, s.Offset); err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "no space left") {
					return fmt.Errorf("segment %s: write zeros: out of space — check the dataset ZFS quota (zfs get refquota <dataset>) or the volume storage space", s.Name)
				}
				return fmt.Errorf("segmento %s: escribir ceros: %w", s.Name, err)
			}
			if resume != nil {
				resume.Mark(s.Name)
			}
			onSeg(1)
			continue
		}
		if s.Blob == "" {
			return fmt.Errorf("segment %s has no blob in the manifest", s.Name)
		}
		h := sha256.New()
		n, cerr := copyStream(ctx, dest, s, dst, writeLen, h, warn)
		if cerr != nil {
			if strings.Contains(strings.ToLower(cerr.Error()), "no space left") {
				return fmt.Errorf("segment %s: write: out of space — check the dataset ZFS quota (zfs get refquota <dataset>) or the volume storage space", s.Name)
			}
			return fmt.Errorf("segmento %s: %w", s.Name, cerr)
		}
		if n != writeLen {
			return fmt.Errorf("segmento %s: %d bytes, esperaba %d", s.Name, n, writeLen)
		}
		// La verificación SHA-256 solo aplica al segmento completo; si se
		// recortó, el contenido ya estaba verificado en la captura.
		if writeLen == s.Bytes {
			if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, s.SHA256) {
				return fmt.Errorf("segmento %s: SHA-256 no coincide (imagen incompleta)", s.Name)
			}
		}
		if resume != nil {
			resume.Mark(s.Name)
		}
		onSeg(1)
	}
	// Sincroniza el dispositivo.
	if f, ok := dst.(interface{ Sync() error }); ok {
		_ = f.Sync()
	}
	return nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// buildNewVMCreatePlan separa los argumentos de `qm create` y los `--<disk>=...`
// de `qm set` para crear una VM nueva (tanto desde una VM de Proxmox como desde
// una configuración sintetizada P2V).
func buildNewVMCreatePlan(targetVMID int, name string, targetCfg map[string]string, targetStorage string) ([]string, []string) {
	return buildNewVMCreatePlanWithOptions(targetVMID, name, targetCfg, targetStorage, nil, nil, nil)
}

// buildNewVMCreatePlanWithOptions permite aplicar remapeos de storage por disco,
// remapeos de bridge por NIC y forzar link_down=1.
func buildNewVMCreatePlanWithOptions(
	targetVMID int,
	name string,
	targetCfg map[string]string,
	targetStorage string,
	storageMap map[string]string,
	bridgeMap map[string]string,
	netLinkDown *bool,
) ([]string, []string) {
	var diskArgs []string
	var optArgs []string
	for k, v := range targetCfg {
		switch {
		case k == "name" || k == "vmid" || k == "digest":
			// ignorar (name ya va en create)
		case isDiskKey(k):
			if strings.Contains(v, "media=cdrom") || strings.HasPrefix(v, "none") {
				continue // CD-ROM: se adjunta después si hace falta
			}
			storage := remapStorageForDisk(v, storageMap, targetStorage)
			params := diskParams(v)
			var spec string
			switch {
			case strings.HasPrefix(k, "efidisk"):
				spec = storage + ":1"
				if et, ok := params["efitype"]; ok {
					spec += ",efitype=" + et
				}
				if pk, ok := params["pre-enrolled-keys"]; ok {
					spec += ",pre-enrolled-keys=" + pk
				}
			case strings.HasPrefix(k, "tpmstate"):
				spec = storage + ":1"
				if ver, ok := params["version"]; ok {
					spec += ",version=" + ver
				}
			default:
				sizeG := extractDiskSizeG(v, params)
				if sizeG == "" {
					sizeG = "1"
				}
				spec = storage + ":" + sizeG
				// Conserva los parámetros del disco original (ssd,
				// discard, iothread, cache…) excepto el tamaño.
				var extra []string
				for pk, pv := range params {
					if pk == "size" {
						continue
					}
					extra = append(extra, pk+"="+pv)
				}
				sortStrings(extra)
				if len(extra) > 0 {
					spec += "," + strings.Join(extra, ",")
				}
			}
			diskArgs = append(diskArgs, "--"+k+"="+spec)
		case strings.HasPrefix(k, "net"):
			optArgs = append(optArgs, "--"+k+"="+remapNetSpec(v, bridgeMap, netLinkDown))
		case k == "scsihw" || k == "bios" ||
			k == "machine" || k == "ostype" || k == "cores" || k == "memory" ||
			k == "sockets" || k == "cpu" || k == "cpuunits" || k == "vga" ||
			k == "serial" || k == "serial0" || k == "onboot" || k == "agent" || k == "boot":
			optArgs = append(optArgs, "--"+k+"="+v)
		}
	}
	sortStrings(optArgs)
	naturalSortStrings(diskArgs)
	args := append([]string{"create", strconv.Itoa(targetVMID), "--name=" + name}, optArgs...)
	return args, diskArgs
}

// overridePVEDiskSizeG reemplaza (o añade) el parámetro size=<N>G en una línea
// de disco de `qm config` (p. ej. "local-lvm:vm-105-disk-0,size=500G,ssd=1").
func overridePVEDiskSizeG(origVal string, gib int64) string {
	if gib < 1 {
		gib = 1
	}
	parts := strings.Split(origVal, ",")
	sizeStr := fmt.Sprintf("size=%dG", gib)
	replaced := false
	for i := 1; i < len(parts); i++ {
		if strings.HasPrefix(strings.TrimSpace(parts[i]), "size=") {
			parts[i] = sizeStr
			replaced = true
			break
		}
	}
	if !replaced {
		parts = append(parts, sizeStr)
	}
	return strings.Join(parts, ",")
}

// extractDiskSizeG obtiene los GiB de un descriptor de disco qm tanto en
// formato de volumen existente ("local-lvm:vm-105-disk-0,size=64G") como en
// formato de reserva P2V ("local-zfs:51" o "local-lvm:60,discard=on").
func extractDiskSizeG(v string, params map[string]string) string {
	if s := sizeToG(params["size"]); s != "" {
		return s
	}
	first := strings.TrimSpace(strings.Split(v, ",")[0])
	if _, after, ok := strings.Cut(first, ":"); ok {
		after = strings.TrimSpace(after)
		// En "storage:51" el sufijo tras ":" es el tamaño en GiB; en
		// "storage:vm-105-disk-0" empieza por "vm-"/"base-" y no es numérico.
		if _, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSuffix(after, "B"), "G"), 64); err == nil {
			if s := sizeToG(after); s != "" {
				return s
			}
		}
	}
	return ""
}

// diskParams separa el volid y los parámetros de un valor de disco qm
// ("DATA1:vm-105-disk-1,size=64G,ssd=1" → volid + {"size":"64G","ssd":"1"}).
func diskParams(v string) map[string]string {
	params := map[string]string{}
	fields := strings.Split(v, ",")
	for _, f := range fields[1:] {
		f = strings.TrimSpace(f)
		if k, val, ok := strings.Cut(f, "="); ok {
			params[strings.TrimSpace(k)] = strings.TrimSpace(val)
		}
	}
	return params
}

// sizeToG convierte un parámetro size (64G, 1T, 512M, 528K) a GiB entero
// (redondeando hacia arriba los sub-GiB); vacío si no es interpretable.
func sizeToG(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(strings.TrimSuffix(s, "B"), "b")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	unit := s[len(s)-1]
	var g float64
	switch unit {
	case 'T', 't', 'G', 'g', 'M', 'm', 'K', 'k':
		num, err := strconv.ParseFloat(strings.TrimSpace(s[:len(s)-1]), 64)
		if err != nil {
			return ""
		}
		switch unit {
		case 'T', 't':
			g = num * 1024
		case 'G', 'g':
			g = num
		case 'M', 'm':
			g = num / 1024
		case 'K', 'k':
			g = num / (1024 * 1024)
		}
	default:
		// Sin unidad: se asume GiB (incluye tamaños de 1 dígito como "7").
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return ""
		}
		g = f
	}
	if g < 1 {
		g = 1
	}
	return strconv.Itoa(int(g + 0.999999))
}

// nextFreeVMID elige el siguiente VMID libre. Orden de preferencia:
// pvesh get /cluster/nextid (canónico) → qm nextid → máximo de qm list + 1.
func nextFreeVMID() (int, error) {
	if out, err := runProbe(30, "pvesh", "get", "/cluster/nextid"); err == nil {
		if id, perr := strconv.Atoi(strings.TrimSpace(strings.Trim(strings.TrimSpace(out), `"`))); perr == nil && id > 0 {
			return id, nil
		}
	}
	if out, err := runProbe(30, "qm", "nextid"); err == nil {
		if id, perr := strconv.Atoi(strings.TrimSpace(out)); perr == nil && id > 0 {
			return id, nil
		}
	}
	if out, err := runProbe(30, "qm", "list"); err == nil {
		max := 100
		for i, line := range strings.Split(out, "\n") {
			if i == 0 {
				continue // cabecera
			}
			fields := strings.Fields(line)
			if len(fields) > 0 {
				if id, perr := strconv.Atoi(fields[0]); perr == nil && id >= max {
					max = id + 1
				}
			}
		}
		return max, nil
	}
	return 0, fmt.Errorf("could not compute a free VMID (pvesh/qm)")
}

// resolveTargetVMID resuelve el VMID destino según la política pedida:
//   - "auto": siempre asigna el siguiente VMID libre.
//   - "preserve_or_fail": exige requested > 0 y falla si ya existe en destino.
//   - "" o "preserve_or_auto": usa requested si está libre; si existe, asigna el siguiente libre.
func resolveTargetVMID(requested int, policy string) (int, error) {
	return resolveTargetVMIDWithChecker(requested, policy, isPVEVMIDTaken, nextFreeVMID)
}

func resolveTargetVMIDWithChecker(requested int, policy string, isTaken func(int) bool, nextFree func() (int, error)) (int, error) {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "auto":
		return nextFree()
	case "preserve_or_fail":
		if requested <= 0 {
			return 0, fmt.Errorf("preserve_or_fail requires target_vmid > 0")
		}
		if isTaken(requested) {
			return 0, fmt.Errorf("VMID %d already exists on destination Proxmox", requested)
		}
		return requested, nil
	default: // "preserve_or_auto"
		if requested > 0 && !isTaken(requested) {
			return requested, nil
		}
		return nextFree()
	}
}

func isPVEVMIDTaken(vmid int) bool {
	if _, err := runProbe(15, "qm", "config", strconv.Itoa(vmid)); err == nil {
		return true
	}
	if _, err := runProbe(15, "pct", "config", strconv.Itoa(vmid)); err == nil {
		return true
	}
	return false
}

// remapStorageForDisk resuelve el storage destino para un disco de VM/LXC
// aplicando storageMap[origStorage] y fallback a defaultStorage.
func remapStorageForDisk(origVal string, storageMap map[string]string, defaultStorage string) string {
	origStorage := strings.TrimSpace(strings.Split(strings.Split(origVal, ",")[0], ":")[0])
	if storageMap != nil && origStorage != "" {
		if mapped := strings.TrimSpace(storageMap[origStorage]); mapped != "" {
			return mapped
		}
	}
	if strings.TrimSpace(defaultStorage) != "" {
		return strings.TrimSpace(defaultStorage)
	}
	return origStorage
}

// remapNetSpec reescribe bridge=<orig> según bridgeMap y opcionalmente fuerza link_down=1.
func remapNetSpec(spec string, bridgeMap map[string]string, forceLinkDown *bool) string {
	parts := strings.Split(spec, ",")
	out := make([]string, 0, len(parts)+1)
	hasLinkDown := false
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if k, v, ok := strings.Cut(p, "="); ok {
			kTrim := strings.TrimSpace(k)
			vTrim := strings.TrimSpace(v)
			if kTrim == "bridge" && bridgeMap != nil {
				if mapped := strings.TrimSpace(bridgeMap[vTrim]); mapped != "" {
					vTrim = mapped
				}
				out = append(out, "bridge="+vTrim)
				continue
			}
			if kTrim == "link_down" && forceLinkDown != nil {
				hasLinkDown = true
				if *forceLinkDown {
					out = append(out, "link_down=1")
				} else {
					out = append(out, "link_down=0")
				}
				continue
			}
		}
		out = append(out, p)
	}
	if forceLinkDown != nil && *forceLinkDown && !hasLinkDown {
		out = append(out, "link_down=1")
	}
	return strings.Join(out, ",")
}

// manifestKeyForDisk encuentra la clave qm (scsi0…) del disco N en el
// manifiesto: los discos se capturan en el orden de keys ordenadas de la
// config origen, así que reconstruimos ese orden.
func manifestKeyForDisk(manifest pkgimg.Manifest, diskIdx int) string {
	var keys []string
	for k := range manifest.VM.Config {
		if isDiskKey(k) {
			keys = append(keys, k)
		}
	}
	sortStrings(keys)
	// Los CD-ROM no se capturan; contamos solo discos reales en el mismo orden.
	real := 0
	for _, k := range keys {
		v := manifest.VM.Config[k]
		if strings.Contains(v, "media=cdrom") {
			continue
		}
		if real == diskIdx {
			return k
		}
		real++
	}
	return ""
}

// storageFreeBytes devuelve los bytes libres en un storage PVE vía
// `pvesm status <storage>`. Error si no se pudo determinar.
func storageFreeBytes(storage string) (int64, error) {
	avail, _, err := storageAvailAndTotal(storage)
	return avail, err
}

// storageAvailAndTotal devuelve (availBytes, totalBytes) de un storage PVE vía
// `pvesm status <storage>`.
func storageAvailAndTotal(storage string) (int64, int64, error) {
	// Preferimos JSON; si el flag no está soportado, caemos al texto.
	if out, err := runProbe(30, "pvesm", "status", "--output-format", "json", storage); err == nil {
		var rows []struct {
			Storage string `json:"storage"`
			Avail   int64  `json:"avail"`
			Total   int64  `json:"total"`
		}
		if json.Unmarshal([]byte(out), &rows) == nil {
			for _, r := range rows {
				if r.Storage == storage {
					return r.Avail, r.Total, nil
				}
			}
		}
	}
	out, err := runProbe(30, "pvesm", "status", storage)
	if err != nil {
		return -1, 0, err
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(strings.TrimSpace(line))
		if len(f) >= 6 && strings.EqualFold(f[0], storage) {
			avail, aerr := parseSizeBytes(f[5])
			total, _ := parseSizeBytes(f[3])
			if aerr == nil {
				return avail, total, nil
			}
		}
	}
	return -1, 0, fmt.Errorf("storage no encontrado en pvesm status")
}

// parseQMStatus extrae el estado ("running", "stopped", etc.) de `qm status`.
func parseQMStatus(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "status:"); ok {
			return strings.ToLower(strings.TrimSpace(after))
		}
	}
	return ""
}

// verifyProgressPercent mapea el progreso de verificación (done/total) al rango 90..99.
func verifyProgressPercent(done, total int64) int {
	if total <= 0 || done <= 0 {
		return 90
	}
	if done >= total {
		return 99
	}
	pct := 90 + int((done*9)/total)
	if pct > 99 {
		return 99
	}
	return pct
}

// cleanupOrphanBDRSnapshots elimina snapshots temporales bdr-snap-* que hayan
// quedado de ejecuciones interrumpidas por reinicio o fallo del nodo.
func cleanupOrphanBDRSnapshots(vmid int, log *logging.Logger) {
	out, err := runProbe(30, "qm", "listsnapshot", strconv.Itoa(vmid))
	if err != nil {
		return
	}
	for _, name := range parseBDRSnapshotNames(out) {
		if _, derr := runProbe(60, "qm", "delsnapshot", strconv.Itoa(vmid), name, "--force"); derr != nil {
			log.Warn("could not clean up orphan bdr snapshot", "vmid", vmid, "snapshot", name, "err", derr)
		} else {
			log.Info("cleaned up orphan bdr snapshot", "vmid", vmid, "snapshot", name)
		}
	}
}

func parseBDRSnapshotNames(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		// `qm listsnapshot` antepone `->` o `|` según árbol; buscamos tokens `bdr-snap-*`.
		for _, f := range fields {
			if strings.HasPrefix(f, "bdr-snap-") {
				names = append(names, f)
				break
			}
		}
	}
	return names
}

const minSnapshotFreeBytes = int64(10) << 30 // 10 GiB

// snapshotStorageHasHeadroom verifica que ningún storage de los discos esté por
// debajo del margen seguro (< 10 GiB o < 10% libre) antes de crear un snapshot.
func snapshotStorageHasHeadroom(disks []vmDisk) (bool, string) {
	seen := map[string]bool{}
	for _, d := range disks {
		storage, _, ok := strings.Cut(d.Volid, ":")
		if !ok || storage == "" || seen[storage] {
			continue
		}
		seen[storage] = true
		avail, total, err := storageAvailAndTotal(storage)
		if err != nil || avail < 0 {
			continue // si no se puede consultar, dejamos que qm snapshot decida
		}
		if avail < minSnapshotFreeBytes {
			return false, fmt.Sprintf("storage %s has only %s free (< 10 GiB)", storage, humanBytes(avail))
		}
		if total > 0 && avail*10 < total {
			return false, fmt.Sprintf("storage %s has less than 10%% free (%s / %s)", storage, humanBytes(avail), humanBytes(total))
		}
	}
	return true, ""
}

// resolveSnapshotDisks resuelve las rutas de bloque de los discos del snapshot
// recién creado (LVM-thin `snap_<lv>_<snap>` o ZFS `@<snap>`), devolviendo una
// función de limpieza para desactivar LVs temporales si fueron activados.
func resolveSnapshotDisks(vmid int, snapName string, base []vmDisk, log *logging.Logger) ([]vmDisk, func(), error) {
	cfgOut, err := runProbe(30, "qm", "config", strconv.Itoa(vmid), "--snapshot", snapName)
	if err != nil {
		return nil, func() {}, fmt.Errorf("qm config --snapshot: %w", err)
	}
	snapCfg := parseQMConfig(cfgOut)
	var deactivated []string
	cleanup := func() {
		for _, lv := range deactivated {
			_, _ = runProbe(30, "lvchange", "-an", lv)
		}
	}
	out := make([]vmDisk, len(base))
	for i, d := range base {
		out[i] = d
		val, ok := snapCfg[d.Key]
		if !ok {
			cleanup()
			return nil, func() {}, fmt.Errorf("disk %s missing in snapshot config", d.Key)
		}
		volid := strings.TrimSpace(strings.Split(val, ",")[0])
		if volid == "" {
			cleanup()
			return nil, func() {}, fmt.Errorf("empty volid for %s in snapshot", d.Key)
		}
		// 1. ZFS zvol snapshot: /dev/zvol/<pool>/<dataset>@<snapName>
		if strings.HasPrefix(d.Path, "/dev/zvol/") {
			zpath := d.Path + "@" + snapName
			if _, serr := os.Stat(zpath); serr == nil {
				out[i].Path = zpath
				continue
			}
		}
		// 2. LVM-thin: /dev/<vg>/<lv> -> /dev/<vg>/snap_<lv>_<snapName>
		//    Proxmox crea el LV con activation-skip (-k); lo activamos temporalmente.
		if vg, lv, isLVM := parseLVMDevPath(d.Path); isLVM {
			snapLV := fmt.Sprintf("snap_%s_%s", lv, snapName)
			lvSpec := vg + "/" + snapLV
			snapPath := "/dev/" + lvSpec
			if _, serr := os.Stat(snapPath); serr != nil {
				if _, lerr := runProbe(30, "lvchange", "-ay", "-Ky", lvSpec); lerr == nil {
					deactivated = append(deactivated, lvSpec)
				}
			}
			if _, serr := os.Stat(snapPath); serr == nil {
				out[i].Path = snapPath
				continue
			}
		}
		// 3. Fallback: pvesm path sobre el volid del snapshot (si difiere del vivo).
		if ppath, perr := runProbe(30, "pvesm", "path", volid); perr == nil {
			ppath = strings.TrimSpace(ppath)
			if ppath != "" && ppath != d.Path {
				if _, serr := os.Stat(ppath); serr == nil {
					out[i].Path = ppath
					continue
				}
			}
		}
		cleanup()
		log.Debug("could not resolve block path for snapshot disk", "disk", d.Key, "path", d.Path, "volid", volid)
		return nil, func() {}, fmt.Errorf("snapshot volume for %s (%s) is not directly readable", d.Key, d.Fmt)
	}
	return out, cleanup, nil
}

func parseLVMDevPath(path string) (vg, lv string, ok bool) {
	if !strings.HasPrefix(path, "/dev/") || strings.HasPrefix(path, "/dev/zvol/") || strings.HasPrefix(path, "/dev/mapper/") {
		return "", "", false
	}
	rest := strings.TrimPrefix(path, "/dev/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// parseSizeBytes interpreta tamaños con sufijo (32G, 1.2T, 528K) en bytes.
func parseSizeBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	mult := int64(1)
	if len(s) > 0 {
		switch s[len(s)-1] {
		case 'K':
			mult = 1 << 10
			s = s[:len(s)-1]
		case 'M':
			mult = 1 << 20
			s = s[:len(s)-1]
		case 'G':
			mult = 1 << 30
			s = s[:len(s)-1]
		case 'T':
			mult = 1 << 40
			s = s[:len(s)-1]
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	return int64(f * float64(mult)), nil
}
