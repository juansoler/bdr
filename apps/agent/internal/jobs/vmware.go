// Runner del proveedor VMware (ESXi standalone y vCenter). A diferencia de
// Proxmox, NO requiere ejecutarse en el hipervisor: corre en cualquier
// agente con conectividad HTTPS hacia ESXi/vCenter (server Linux/Windows o
// VM de backup). Las credenciales NO llegan en el payload del job: las
// entrega el plano de control por mTLS en tiempo de ejecución.
//
// Fase 1: VMWARE_TEST (conexión, TLS y detección de tipo).
// Fases siguientes: VMWARE_INVENTORY, BACKUP_VMWARE, RESTORE_VMWARE.
package jobs

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
)

// VMwareRunner ejecuta los jobs del proveedor VMware.
type VMwareRunner struct {
	DataDir string
	Log     *logging.Logger
	// AgentID es la identidad del agente; se sella en el manifiesto
	// (agent_id) en las fases de captura.
	AgentID string
}

// NewVMwareRunner crea el runner VMware.
func NewVMwareRunner(dataDir string, log *logging.Logger) *VMwareRunner {
	return &VMwareRunner{DataDir: dataDir, Log: log}
}

// diskStreamOpener abre el flujo de lectura de un disco (por índice de
// imagen y deviceKey). Producción: lease NFC; tests: fixtures sintéticos.
type diskStreamOpener func(diskIndex int, deviceKey int32) (io.Reader, int64, error)

// seqReaderAt adapta un io.Reader solo-avance a io.ReaderAt para
// captureSource, que lee segmentos en orden ascendente. Intentar leer hacia
// atrás es error (NFC no permite seeks); la memoria queda acotada a un
// buffer de un segmento.
type seqReaderAt struct {
	src io.Reader
	buf []byte // bytes leídos aún no consumidos
	cur int64  // offset del primer byte de buf (posicion lógica)
	eof bool
}

const seqReadChunk = 1 << 20 // 1 MiB por lectura del flujo

func newSeqReaderAt(r io.Reader) *seqReaderAt {
	return &seqReaderAt{src: r, cur: 0}
}

func (s *seqReaderAt) ReadAt(p []byte, off int64) (int, error) {
	bufStart := s.cur - int64(len(s.buf))
	if off < bufStart {
		return 0, &CodeError{Code: "E_VMWARE_DISK",
			Message: "lectura no secuencial sobre el flujo NFC (offset hacia atrás)"}
	}
	// Descarta los bytes ya saltados del buffer.
	drop := off - bufStart
	if drop > int64(len(s.buf)) {
		drop = int64(len(s.buf))
	}
	s.buf = s.buf[drop:]
	// Rellena hasta cubrir p (con límite para no acumular sin fin).
	for len(s.buf) < len(p) && !s.eof && len(s.buf) <= 32<<20 {
		chunk := make([]byte, seqReadChunk)
		n, err := s.src.Read(chunk)
		if n > 0 {
			s.buf = append(s.buf, chunk[:n]...)
		}
		if err != nil {
			if err == io.EOF {
				s.eof = true
			} else {
				return 0, err
			}
		}
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	s.cur = off + int64(n)
	if n < len(p) && s.eof {
		return n, io.EOF
	}
	return n, nil
}

// deviceKeyForDiskIndex devuelve el deviceKey y la etiqueta del i-ésimo
// disco RESPALDABLE de vmware.disks (correspondencia 1:1 con image.Disks).
func deviceKeyForDiskIndex(meta *pkgimg.VMwareVMInfo, i int) (int32, string) {
	if meta == nil {
		return 0, ""
	}
	supported := 0
	for j := range meta.Disks {
		if !meta.Disks[j].Supported {
			continue
		}
		if supported == i {
			return meta.Disks[j].DeviceKey, meta.Disks[j].Label
		}
		supported++
	}
	return 0, ""
}

// captureVMDisks ejecuta el bucle de captura común (producción y tests):
// para cada disco respaldable del manifiesto, abre el flujo, lo alimenta al
// motor común (segmentación + SHA-256 + ceros + subida) y registra el
// resultado. vmdkSize opcional por disco (flujo streamOptimized declara su
// capacidad; el manifiesto manda).
func (r *VMwareRunner) captureVMDisks(ctx context.Context, dest uploadDest,
	manifest *pkgimg.Manifest, vmMeta *pkgimg.VMwareVMInfo,
	open diskStreamOpener,
	progress func(percent int, msg string, bytesDone int64)) (contracts.VMwareBackupJobResult, error) {

	var result contracts.VMwareBackupJobResult
	result.Disks = []contracts.ImageDiskResult{}
	start := time.Now()

	var totalAll int64
	for _, d := range manifest.Disks {
		totalAll += d.TotalBytes
	}
	bytesDone := int64(0)
	prog := func(done, total int64, msg string) {
		pct := 0
		if totalAll > 0 {
			pct = int((done * 90) / totalAll)
			if pct > 90 {
				pct = 90
			}
		}
		progress(pct, msg, done)
	}

	// captureSource AÑADE cada disco capturado al manifiesto: parte de cero
	// con los discos del esqueleto (se reconstruyen por índice desde los
	// metadatos de vmware.disks).
	skeleton := manifest.Disks
	manifest.Disks = nil
	for i := range skeleton {
		if err := ctx.Err(); err != nil {
			return result, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		disk := skeleton[i]
		deviceKey, label := deviceKeyForDiskIndex(manifest.VMware, i)
		disk.Index = i
		progress(0, fmt.Sprintf("abriendo disco %d (%s, %s)", i, label, humanBytes(disk.TotalBytes)), bytesDone)
		src, _, err := open(i, deviceKey)
		if err != nil {
			return result, toCodeError(err)
		}
		r.Log.Info("capturando disco VMware", "index", i, "device_key", deviceKey, "bytes", disk.TotalBytes)
		stats, cerr := captureSource(ctx, dest, newSeqReaderAt(src), disk, manifest, prog, &bytesDone)
		if c, ok := src.(io.Closer); ok {
			_ = c.Close()
		}
		if cerr != nil {
			return result, cerr
		}
		result.Disks = append(result.Disks, contracts.ImageDiskResult{
			Index: i, Device: fmt.Sprintf("device-key-%d", deviceKey),
			TotalBytes: stats.BytesRead, Segments: stats.Streams, SHA256: stats.DiskSHA256,
		})
		result.BytesTotal += stats.BytesRead
		result.BytesUploaded += stats.BytesUploaded
	}
	result.DurationMS = time.Since(start).Milliseconds()
	return result, nil
}

// BackupVM captura los discos de una VM VMware (fase 4: VM APAGADA,
// cold_stopped) al destino de almacenamiento con el motor común de imagen.
func (r *VMwareRunner) BackupVM(ctx context.Context, creds *contracts.RepositoryCredentials,
	vmCreds *contracts.VMwareCredentials,
	payload contracts.BackupVMwareJobPayload, progress func(percent int, msg string, bytesDone int64)) (res json.RawMessage, err error) {

	if vmCreds == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials for this job"}
	}
	if payload.VMMoRef == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "vm_moref es obligatorio"}
	}
	start := time.Now()
	progress(5, "conectando con "+vmware.SanitizeURL(vmCreds.URL), 0)

	c, err := vmware.NewClient(vmwareConfigFrom(vmCreds))
	if err != nil {
		return nil, toCodeError(err)
	}
	defer func() {
		if cerr := c.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("no se pudo cerrar la sesión vSphere", "error", cerr.Error())
		}
	}()

	vm, err := c.GetVM(ctx, payload.VMMoRef)
	if err != nil {
		return nil, toCodeError(err)
	}
	// Tipo de instancia: el detectado al conectar (esxi | vcenter).
	srcType := c.Type()
	if payload.VMInstanceUUID != "" && vm.InstanceUUID != payload.VMInstanceUUID {
		return nil, &CodeError{Code: "E_VMWARE_VM_NOT_FOUND",
			Message: fmt.Sprintf("la VM %s ya no es la misma (instance_uuid %q ≠ %q): identity drift",
				payload.VMMoRef, vm.InstanceUUID, payload.VMInstanceUUID)}
	}

	// --- Modo de consistencia (fase 5): cold | snapshot | quiesce | shutdown.
	mode := payload.ConsistencyMode
	if mode == "" {
		mode = "cold"
	}
	switch mode {
	case "cold", "shutdown", "snapshot", "quiesce":
	default:
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: fmt.Sprintf("consistency_mode inválido: %q (cold | snapshot | quiesce | shutdown)", mode)}
	}

	// Huérfanos de intentos anteriores: snapshots BDR de esta VM que quedaron
	// de jobs caídos (con margen de gracia). Los snapshots AJENOS nunca se
	// tocan; si hay snapshots ajenos, el export usa el snapshot BDR propio
	// para congelar el estado exacto.
	orphansDeleted, orphansPending := c.CleanOrphanBDRCustomSnapshots(ctx, payload.VMMoRef, "")
	for _, o := range orphansDeleted {
		r.Log.Warn("snapshot BDR huérfano eliminado", "vm", vm.Name, "snapshot", o)
	}
	for _, o := range orphansPending {
		r.Log.Warn("snapshot BDR huérfano NO se pudo eliminar (limpiar en el panel)", "vm", vm.Name, "snapshot", o)
	}

	// Gestión de energía / snapshot según el modo.
	var consistency string
	var powerOffAt time.Time
	var snap *vmware.SnapshotHandle
	switch mode {
	case "cold":
		if vm.PowerState != "poweredOff" {
			return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED",
				Message: fmt.Sprintf("consistency_mode cold exige la VM apagada y %s está %s (usa snapshot | quiesce | shutdown)", vm.Name, vm.PowerState)}
		}
		consistency = "cold_stopped"
	case "shutdown":
		if vm.PowerState != "poweredOn" {
			return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED",
				Message: fmt.Sprintf("consistency_mode shutdown exige la VM encendida y %s está %s", vm.Name, vm.PowerState)}
		}
		timeout := payload.ShutdownTimeoutSec
		if timeout <= 0 {
			timeout = 180
		}
		progress(8, fmt.Sprintf("apagado limpio de %s (timeout %ds)", vm.Name, timeout), 0)
		if err := c.ShutdownGuest(ctx, payload.VMMoRef, time.Duration(timeout)*time.Second); err != nil {
			// VMware Tools ausente/apagado fallido: abort o poweroff explícito.
			if payload.OnShutdownFail == "poweroff" {
				progress(8, "apagado limpio imposible; política poweroff (crash_consistent)", 0)
				r.Log.Warn("apagado limpio falló; poweroff por política (la consistencia real es crash_consistent)",
					"vm", vm.Name, "error", err.Error())
				if perr := c.PowerOff(ctx, payload.VMMoRef); perr != nil {
					return nil, toCodeError(perr)
				}
				consistency = "crash_consistent"
			} else {
				return nil, &CodeError{Code: "E_VMWARE_QUIESCE",
					Message: fmt.Sprintf("el apagado limpio de %s falló (VMware Tools ausente?): %v — usa on_shutdown_fail=poweroff o el modo snapshot", vm.Name, err.Error())}
			}
		} else {
			consistency = "cold_shutdown"
		}
		powerOffAt = time.Now()
	case "snapshot", "quiesce":
		if vm.PowerState == "poweredOff" {
			// VM apagada con modo snapshot: es un cold de facto.
			mode = "cold"
			consistency = "cold_stopped"
		}
	}
	var startAfterShutdown bool
	if mode == "shutdown" {
		startAfterShutdown = payload.StartAfterRestore == nil || *payload.StartAfterRestore
	}

	// --- Fase 8: incremental por CBT (cadena declarada, nunca implícita). ---
	wantIncremental := payload.BackupType == pkgimg.BackupTypeIncremental
	switch payload.BackupType {
	case "", pkgimg.BackupTypeFull, pkgimg.BackupTypeIncremental:
	default:
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: fmt.Sprintf("backup_type inválido: %q (full | incremental)", payload.BackupType)}
	}
	cbtOK := false
	var cbtFallback string
	if payload.EnableCBT || wantIncremental {
		// El tracking se habilita ANTES del snapshot: el ChangeId que se
		// guarde debe representar el estado capturado (habilitarlo después
		// podría dejar cambios sin registrar entre ambos instantes).
		if err := c.EnsureCBT(ctx, payload.VMMoRef); err != nil {
			if code := vmware.CodeOf(err); code == vmware.CodeCBT || code == vmware.CodeUnsupported {
				cbtFallback = err.Error()
				r.Log.Warn("CBT no disponible; se captura sin tracking", "vm", vm.Name, "error", err.Error())
				if wantIncremental {
					wantIncremental = false
					r.Log.Warn("incremental solicitado sin CBT: se degrada a backup completo", "vm", vm.Name)
				}
			} else {
				return nil, toCodeError(err)
			}
		} else {
			cbtOK = true
		}
	} else if enabled, cerr := c.ChangeTrackingEnabled(ctx, payload.VMMoRef); cerr == nil && enabled != nil && *enabled {
		// CBT ya activo: se aprovecha para guardar los ChangeIds del punto
		// aunque el job no lo haya habilitado.
		cbtOK = true
	}

	// Eliminación del snapshot temporal GARANTIZADA (éxito o error): sin ella
	// el delta disk crecería indefinidamente.
	cleanupSnap := func(h *vmware.SnapshotHandle) {
		if h == nil {
			return
		}
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer dcancel()
		if derr := c.DeleteSnapshot(dctx, h); derr != nil {
			r.Log.Warn("no se pudo eliminar el snapshot temporal BDR (limpiar en el panel)",
				"vm", vm.Name, "snapshot", h.Name, "error", derr.Error())
		}
	}

	// Snapshot BDR para VM encendida (crash_consistent o quiesced).
	if mode == "snapshot" || mode == "quiesce" {
		quiesce := mode == "quiesce"
		snapName := fmt.Sprintf("%s%d", vmware.BDRCustomSnapshotPrefix, start.UnixMilli())
		progress(10, fmt.Sprintf("creando snapshot %s (quiesce=%v)", snapName, quiesce), 0)
		snap, err = c.CreateSnapshot(ctx, payload.VMMoRef, snapName,
			"Snapshot temporal de BDR para backup (borrar tras el job)", quiesce)
		if err != nil {
			if quiesce && payload.OnQuiesceFail == "fallback_crash_consistent" {
				// Política explícita: degradar a crash_consistent SIN silencio.
				progress(10, "quiescing falló; política fallback_crash_consistent", 0)
				r.Log.Warn("quiescing falló; fallback a crash_consistent por política",
					"vm", vm.Name, "error", err.Error())
				consistency = "crash_consistent"
				snap, err = c.CreateSnapshot(ctx, payload.VMMoRef, snapName,
					"Snapshot temporal de BDR para backup (borrar tras el job)", false)
				if err != nil {
					return nil, toCodeError(err)
				}
			} else {
				if quiesce {
					return nil, &CodeError{Code: "E_VMWARE_QUIESCE",
						Message: fmt.Sprintf("el quiescing falló para %s (VMware Tools instalado/activo?): %v — usa on_quiesce_fail=fallback_crash_consistent o el modo snapshot", vm.Name, err.Error())}
				}
				return nil, toCodeError(err)
			}
		} else if quiesce {
			consistency = "filesystem_consistent"
		} else {
			consistency = "crash_consistent"
		}
		// La eliminación del snapshot está GARANTIZADA (éxito o error): sin
		// ella, el delta disk crecería indefinidamente.
		defer cleanupSnap(snap)
	}

	// Un incremental necesita SIEMPRE un snapshot de referencia (el ChangeId
	// se lee de su config congelada). En VM encendida lo aporta el modo de
	// consistencia; en VM apagada se crea uno temporal sin delta creciente.
	if wantIncremental && snap == nil {
		snapName := fmt.Sprintf("%s%d", vmware.BDRCustomSnapshotPrefix, start.UnixMilli())
		progress(11, "creando snapshot de referencia para el incremental CBT", 0)
		h, serr := c.CreateSnapshot(ctx, payload.VMMoRef, snapName,
			"Snapshot temporal de BDR para incremental CBT", false)
		if serr != nil {
			wantIncremental = false
			cbtFallback = "no se pudo crear el snapshot de referencia: " + toCodeError(serr).Error()
			r.Log.Warn("incremental degradado a full (snapshot de referencia)", "vm", vm.Name, "error", serr.Error())
		} else {
			snap = h
			defer cleanupSnap(snap)
		}
	}

	if len(vm.Snapshots) > 0 && mode != "snapshot" && mode != "quiesce" {
		r.Log.Warn("la VM tiene snapshots existentes; BDR no los toca (export sirve el estado actual aplanado)",
			"vm", vm.Name, "snapshots", len(vm.Snapshots))
	}

	// Destino de subida con el motor común (S3/filesystem/SMB + reanudación).
	name := vm.Name
	if name == "" {
		name = payload.VMMoRef
	}
	date := time.Now().UTC().Format(dateFormat)
	dest, err := newUploadDestWithResume(ctx, creds, "vm", name, date, payload.ResumePrefix, payload.RetentionDays)
	if err != nil {
		return nil, err
	}
	defer func() { attachCleanupPrefix(err, dest) }()
	if objs, existingBytes := dest.ExistingStats(); objs > 0 {
		progress(0, fmt.Sprintf("resuming in %s (%d objects, %s already in target)", dest.Prefix(), objs, humanBytes(existingBytes)), 0)
	}

	manifest, err := vmware.ManifestFromVM(*vm, vmware.VMwareManifestSource{
		Type:       srcType,
		Endpoint:   vmCreds.URL,
		InstanceID: payload.InstanceID,
		ESXiHost:   vm.HostName,
	}, start)
	if err != nil {
		return nil, toCodeError(err)
	}
	manifest.AgentID = r.AgentID
	// Consistencia REAL (nunca presumida): la fija el flujo de arriba.
	manifest.Consistency = consistency

	// Cadena incremental: el padre se relee del destino (la verdad de los
	// streams y ChangeIds vive en su manifiesto) y se valida antes de tocar
	// el origen. Cualquier imposibilidad CBT degrada a full, nunca a medias.
	var parent *pkgimg.Manifest
	var plans []vmwareChangePlan
	if wantIncremental {
		progress(14, "validando la cadena incremental", 0)
		parent, err = loadParentManifest(ctx, dest, payload.ParentManifestKey)
		if err != nil {
			return nil, err
		}
		if payload.ParentManifestID != "" && parent.ManifestID != payload.ParentManifestID {
			return nil, &CodeError{Code: "E_VMWARE_CBT",
				Message: fmt.Sprintf("el manifiesto padre %s no coincide con el esperado %s",
					parent.ManifestID, payload.ParentManifestID)}
		}
		plans, err = r.buildChangePlan(ctx, c, payload.VMMoRef, snap, manifest.VMware, manifest.Disks, parent)
		if err != nil {
			if code := vmware.CodeOf(err); code == vmware.CodeCBT {
				r.Log.Warn("incremental no posible; se degrada a backup completo", "vm", vm.Name, "error", err.Error())
				cbtFallback = err.Error()
				wantIncremental = false
				parent = nil
				plans = nil
			} else {
				return nil, toCodeError(err)
			}
		}
		if wantIncremental {
			manifest.BackupType = pkgimg.BackupTypeIncremental
			manifest.Chain = parentManifestChain(parent, payload, payload.ParentManifestKey)
		}
	}

	// Apertura de flujos vía lease NFC (semáforo por host incluido): la VM
	// completa (cold/shutdown tras apagar) o el SNAPSHOT BDR (encendida).
	var export *vmware.NFCExport
	if snap != nil {
		progress(15, "abriendo lease NFC del snapshot BDR", 0)
		export, err = c.ExportVMSnapshot(ctx, payload.VMMoRef, &snap.MoRef)
		if err != nil {
			// ESXi standalone no soporta ExportSnapshot: el fallback es
			// ExportVm CON el snapshot creado — el disco activo pasa a ser el
			// delta del snapshot BDR y el export sirve el estado congelado.
			// La consistencia declarada (crash_consistent) no cambia.
			if vmware.CodeOf(err) == vmware.CodeUnsupported ||
				strings.Contains(err.Error(), "not supported") {
				progress(15, "ExportSnapshot no soportado (ESXi standalone); export con snapshot activo", 0)
				r.Log.Warn("ExportSnapshot no soportado por este host; fallback a ExportVm con el snapshot BDR activo", "vm", vm.Name)
				export, err = c.ExportVM(ctx, payload.VMMoRef)
			}
		}
	} else {
		progress(15, "abriendo lease NFC de la VM", 0)
		export, err = c.ExportVM(ctx, payload.VMMoRef)
	}
	if err != nil {
		return nil, toCodeError(err)
	}
	open := func(diskIndex int, deviceKey int32) (io.Reader, int64, error) {
		var meta *contracts.VMwareDiskMeta
		for i := range vm.Disks {
			if vm.Disks[i].DeviceKey == deviceKey {
				meta = &vm.Disks[i]
				break
			}
		}
		if meta == nil {
			return nil, 0, vmware.Errorf(vmware.CodeNFC, "el disco %d no está en el inventario", deviceKey)
		}
		dev := export.DeviceForDisk(*meta, vm.Disks)
		if dev == nil {
			return nil, 0, vmware.Errorf(vmware.CodeNFC,
				"el lease NFC no incluye el dispositivo %d (disco %d): %d urls", deviceKey, diskIndex, len(export.Devices))
		}
		progress(0, fmt.Sprintf("leyendo disco %d por NFC (%s)", diskIndex, vmware.SanitizeURL(dev.Url)), 0)
		return export.Open(ctx, dev)
	}
	var result contracts.VMwareBackupJobResult
	func() {
		defer func() {
			if err != nil {
				export.Fail(ctx, "backup fallido")
			} else {
				export.CloseOK(ctx)
			}
		}()
		if wantIncremental {
			result, err = r.captureVMDisksIncremental(ctx, dest, manifest, parent, plans, open, progress)
		} else {
			result, err = r.captureVMDisks(ctx, dest, manifest, manifest.VMware, open, progress)
		}
	}()
	if err != nil {
		return nil, err
	}

	// ChangeIds de ESTE punto (base del siguiente incremental). Se leen con
	// el snapshot aún activo: representan exactamente la captura. Sin ellos
	// un incremental no puede sellarse (Validate lo rechaza).
	if cbtOK {
		changeIDs, idErr := c.DiskChangeIDsForBackup(ctx, payload.VMMoRef, snap, vm.PowerState == "poweredOff")
		if idErr != nil {
			if wantIncremental {
				return nil, toCodeError(idErr)
			}
			r.Log.Warn("no se pudieron leer los ChangeIds de CBT; el siguiente backup no podrá ser incremental",
				"vm", vm.Name, "error", idErr.Error())
		} else {
			manifest.VMware.ChangeIDs = changeIDsForManifest(manifest.VMware, changeIDs)
			if wantIncremental && len(manifest.VMware.ChangeIDs) == 0 {
				return nil, &CodeError{Code: "E_VMWARE_CBT",
					Message: "el host no expuso ChangeIds tras la captura: no se puede sellar un incremental (repite como backup completo)"}
			}
		}
	}
	cbtOK = cbtOK && len(manifest.VMware.ChangeIDs) > 0

	// Revoca los discos no respaldados del resultado de imagen (ya van en
	// vmware.disks con su motivo) y sella el manifiesto.
	progress(95, "sellando manifiesto", result.BytesTotal)
	out, err := finishCapture(ctx, dest, manifest, "vm", progress, result.BytesTotal)
	if err != nil {
		return nil, err
	}
	result.ManifestID = manifest.ManifestID
	result.ManifestKey = out.manifestKey
	result.ManifestSHA256 = manifest.Tooling.ManifestSHA256
	result.VMMoRef = payload.VMMoRef
	result.Name = vm.Name
	result.BackupType = manifest.BackupType
	result.Consistency = manifest.Consistency
	result.CBT = cbtOK
	result.CBTFallback = cbtFallback
	if manifest.Chain != nil {
		result.Sequence = manifest.Chain.Sequence
		result.BaseManifestID = manifest.Chain.BaseManifestID
		result.BaseManifestKey = manifest.Chain.BaseManifestKey
		result.ParentManifestID = manifest.Chain.ParentManifestID
		result.ParentManifestKey = manifest.Chain.ParentManifestKey
	}
	if snap != nil {
		result.SnapshotName = snap.Name
		result.OrphanedSnapshots = snap.Orphaned
	}
	if mode == "shutdown" && !powerOffAt.IsZero() {
		result.ShutdownAt = powerOffAt.UTC().Format(time.RFC3339)
	}

	progress(100, fmt.Sprintf("backup completo: %s leídos, %s subidos", humanBytes(result.BytesTotal), humanBytes(result.BytesUploaded)), result.BytesTotal)

	// Modo shutdown: arrancar la VM (éxito o error del backup: es una VM de
	// producción que quedó apagada para el backup).
	if mode == "shutdown" && startAfterShutdown {
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer scancel()
		if serr := c.PowerOn(sctx, payload.VMMoRef); serr != nil {
			r.Log.Warn("no se pudo arrancar la VM tras el backup (apágala manualmente)", "vm", vm.Name, "error", serr.Error())
		} else {
			r.Log.Info("VM arrancada tras el backup", "vm", vm.Name)
		}
	}
	r.Log.Info("BACKUP_VMWARE ok",
		"vm", vm.Name, "moref", payload.VMMoRef,
		"mode", mode, "consistency", manifest.Consistency,
		"manifest", result.ManifestKey,
		"leidos", humanBytes(result.BytesTotal), "subidos", humanBytes(result.BytesUploaded))
	return json.Marshal(result)
}

// vmwareConfigFrom convierte las credenciales efímeras entregadas por el
// plano de control en la configuración del cliente vSphere.
func vmwareConfigFrom(creds *contracts.VMwareCredentials) vmware.Config {
	return vmware.Config{
		URL:        creds.URL,
		Username:   creds.Username,
		Password:   creds.Password,
		VerifyTLS:  creds.VerifyTLS,
		CAPEM:      creds.CAPEM,
		Thumbprint: creds.Thumbprint,
		Type:       creds.Type,
	}
}

// toCodeError traduce un error del paquete vmware al CodeError del catálogo.
func toCodeError(err error) error {
	if err == nil {
		return nil
	}
	var ve *vmware.Error
	if errors.As(err, &ve) && ve.Code != "" {
		return &CodeError{Code: ve.Code, Message: ve.Error()}
	}
	return err
}

// Inventory ejecuta el job VMWARE_INVENTORY: recolecta datacenters,
// clústeres, hosts, VMs, datastores y redes vía PropertyCollector y devuelve
// el inventario completo comprimido (gzip+base64) para no chocar con el
// límite del campo Result del job.
func (r *VMwareRunner) Inventory(ctx context.Context, creds *contracts.VMwareCredentials,
	payload contracts.VMwareInventoryJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if creds == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials for this job"}
	}
	start := time.Now()
	progress(10, "conectando con "+vmware.SanitizeURL(creds.URL), 0)

	c, err := vmware.NewClient(vmwareConfigFrom(creds))
	if err != nil {
		return nil, toCodeError(err)
	}
	defer func() {
		if cerr := c.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("no se pudo cerrar la sesión vSphere", "error", cerr.Error())
		}
	}()

	progress(40, "recolectando inventario (PropertyCollector)", 0)
	inv, err := c.Collect(ctx)
	if err != nil {
		return nil, toCodeError(err)
	}
	progress(90, "serializando inventario", 0)

	raw, err := json.Marshal(inv)
	if err != nil {
		return nil, &CodeError{Code: "E_VMWARE_INVENTORY", Message: "serializar inventario: " + err.Error()}
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, werr := zw.Write(raw); werr != nil {
		return nil, &CodeError{Code: "E_VMWARE_INVENTORY", Message: "comprimir inventario: " + werr.Error()}
	}
	if cerr := zw.Close(); cerr != nil {
		return nil, &CodeError{Code: "E_VMWARE_INVENTORY", Message: "comprimir inventario: " + cerr.Error()}
	}
	gzB64 := base64.StdEncoding.EncodeToString(buf.Bytes())
	// El servidor acota Result a 512 KiB: un inventario mayor aborta con un
	// mensaje claro en vez de truncarse y corromper el JSON.
	if len(gzB64) > 380*1024 {
		return nil, &CodeError{Code: "E_VMWARE_INVENTORY",
			Message: fmt.Sprintf("el inventario de %s es demasiado grande para el canal de resultados del job (%s); particiona el inventario o aumenta el límite",
				vmware.SanitizeURL(creds.URL), humanBytes(int64(len(raw))))}
	}

	var result contracts.VMwareInventoryJobResult
	result.InstanceID = payload.InstanceID
	result.Type = inv.Type
	result.CollectedAt = inv.CollectedAt
	result.Counts.Datacenters = len(inv.Datacenters)
	result.Counts.Clusters = len(inv.Clusters)
	result.Counts.Hosts = len(inv.Hosts)
	result.Counts.VMs = len(inv.VMs)
	result.Counts.Datastores = len(inv.Datastores)
	result.Counts.Networks = len(inv.Networks)
	result.InventoryGzipB64 = gzB64

	progress(100, fmt.Sprintf("inventario: %d datacenters, %d clústeres, %d hosts, %d VMs, %d datastores",
		result.Counts.Datacenters, result.Counts.Clusters, result.Counts.Hosts,
		result.Counts.VMs, result.Counts.Datastores), 0)
	r.Log.Info("VMWARE_INVENTORY ok",
		"instance", payload.InstanceID,
		"endpoint", vmware.SanitizeURL(creds.URL),
		"vms", result.Counts.VMs, "hosts", result.Counts.Hosts,
		"duration_sec", time.Since(start).Seconds())
	return json.Marshal(result)
}

// Test ejecuta el job VMWARE_TEST: valida conexión, TLS y detecta el tipo
// de instancia (esxi | vcenter) con su versión. Sin operaciones sobre VMs.
func (r *VMwareRunner) Test(ctx context.Context, creds *contracts.VMwareCredentials,
	payload contracts.VMwareTestJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if creds == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials for this job"}
	}
	start := time.Now()
	progress(10, "conectando con "+vmware.SanitizeURL(creds.URL), 0)

	c, err := vmware.NewClient(vmwareConfigFrom(creds))
	if err != nil {
		return nil, toCodeError(err)
	}
	defer func() {
		// La sesión se cierra siempre: cero sesiones colgadas en hostd.
		if cerr := c.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("no se pudo cerrar la sesión vSphere", "error", cerr.Error())
		}
	}()

	progress(50, "validando sesión y versión de la API", 0)
	info, err := c.TestConnection(ctx)
	if err != nil {
		return nil, toCodeError(err)
	}
	progress(100, "conexión verificada ("+info.Type+" "+info.Version+")", 0)

	result := contracts.VMwareTestJobResult{
		Type:         info.Type,
		Name:         info.Name,
		Version:      info.Version,
		APIVersion:   info.APIVersion,
		InstanceUUID: info.InstanceUUID,
		DurationSec:  time.Since(start).Seconds(),
	}
	r.Log.Info("VMWARE_TEST ok",
		"instance", payload.InstanceID,
		"endpoint", vmware.SanitizeURL(creds.URL),
		"type", info.Type, "version", info.Version)
	return json.Marshal(result)
}
