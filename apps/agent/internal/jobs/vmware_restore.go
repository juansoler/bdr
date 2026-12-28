// Restauración VMware (fase 6, restore new; fase 7, restore in_place): subida
// de discos por el datastore HTTP del destino (streaming desde los blobs, sin
// ficheros temporales) y CreateVM_Task con la topología REAL del manifiesto, o
// swap atómico de los discos de una VM existente. Vía compatible con ESXi
// standalone y vCenter (el OvfManager de standalone está degradado y el
// ImportVApp de VMs encendidas no existe).
//
// Reanudación a GRANULARIDAD DE DISCO: cada disco se sube íntegro de forma
// idempotente; el reintento re-sube solo los discos pendientes.
package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"runtime"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/vmware/govmomi/vim25/types"
)

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func wrapZeroPadReader(src io.Reader, extraBytes int64) io.Reader {
	if extraBytes <= 0 {
		return src
	}
	return io.MultiReader(src, io.LimitReader(zeroReader{}, extraBytes))
}

// shortManifestID acorta un manifest_id para usarlo en nombres de fichero.
func shortManifestID(id string) string {
	if len(id) > 13 {
		return id[:13]
	}
	if id == "" {
		return "restore"
	}
	return id
}

// restoreInPlace restaura los discos sobre una VM EXISTENTE (fase 7):
//  1. Validar la VM destino (sin snapshots) y apagarla (destructivo ya
//     confirmado por el plano de control con confirm_destructive=true).
//  2. Subir los discos nuevos al mismo datastore/directorio de la VM
//     (bdr-restore-*), en streaming desde los blobs del destino.
//  3. Una única ReconfigVM_Task: detach de los discos actuales (ficheros
//     conservados como rollback) + attach de los restaurados con la misma
//     controladora y unidad.
//  4. Al éxito: borrar los VMDK viejos. Al fallo: la reconfiguración es
//     atómica (la VM conserva sus discos) y se limpian los ficheros nuevos.
//
// Los discos NO soportados del manifiesto (RDM, raw…) no se tocan: la VM
// conserva esos dispositivos tal y como están.
func (r *VMwareRunner) restoreInPlace(ctx context.Context, dest uploadDest,
	vmCreds *contracts.VMwareCredentials, vmTarget *contracts.VMwareCredentials,
	payload contracts.RestoreVMwareJobPayload,
	manifest *pkgimg.Manifest, progress func(percent int, msg string, bytesDone int64), start time.Time) (json.RawMessage, error) {

	var result contracts.RestoreVMwareJobResult

	if payload.TargetVMID == "" {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: "restore in_place exige target_vmid (MoRef de la VM destino)"}
	}
	if manifest.VMware == nil || len(manifest.VMware.Disks) == 0 {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "el manifiesto no tiene discos VMware"}
	}

	// Cliente destino (misma instancia si no se pidió cross).
	targetCreds := vmCreds
	if payload.TargetInstanceID != "" && payload.TargetInstanceID != vmCreds.InstanceID && vmTarget != nil {
		targetCreds = vmTarget
	}
	t, err := vmware.NewClient(vmwareConfigFrom(targetCreds))
	if err != nil {
		return nil, toCodeError(err)
	}
	defer func() {
		if cerr := t.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("no se pudo cerrar la sesión del destino", "error", cerr.Error())
		}
	}()

	// VM destino: identidad y estado.
	target, err := t.GetVM(ctx, payload.TargetVMID)
	if err != nil {
		return nil, toCodeError(err)
	}
	progress(3, fmt.Sprintf("VM destino: %s (%s, %s)", target.Name, target.MoRefID, target.PowerState), 0)

	// Los VMDK actuales pueden formar una cadena referenciada por snapshots:
	// sustituirlos con snapshots presentes corrompería la VM.
	hasSnap, err := t.VMHasSnapshots(ctx, payload.TargetVMID)
	if err != nil {
		return nil, toCodeError(err)
	}
	if hasSnap {
		return nil, &CodeError{Code: "E_VMWARE_RESTORE",
			Message: fmt.Sprintf("la VM destino %q tiene snapshots: consolídalos o elimínalos antes de un restore in_place", target.Name)}
	}

	// Apagar la VM destino (destructivo confirmado por el plano de control).
	if target.PowerState != "poweredOff" {
		progress(5, fmt.Sprintf("apagando %s para el restore in_place", target.Name), 0)
		if perr := t.PowerOff(ctx, payload.TargetVMID); perr != nil {
			return nil, toCodeError(perr)
		}
	}

	// Disposición actual: directorio de la VM y discos con sus backings.
	layout, err := t.VMLayout(ctx, payload.TargetVMID)
	if err != nil {
		return nil, toCodeError(err)
	}
	if len(layout.Disks) != len(manifest.VMware.Disks) {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: fmt.Sprintf("la VM destino tiene %d discos y el manifiesto declara %d: el in_place exige la misma topología de discos",
				len(layout.Disks), len(manifest.VMware.Disks))}
	}

	// Subida de los discos nuevos (descriptor+flat) junto a los actuales. El
	// in_place conserva la ubicación de cada disco (datastore/directorio):
	// target_datastore no aplica (se ignora con aviso).
	if payload.TargetDatastore != "" {
		r.Log.Warn("target_datastore se ignora en el restore in_place: cada disco se sustituye en su datastore original",
			"target_datastore", payload.TargetDatastore, "vm", target.Name)
	}
	supported := 0
	for _, d := range manifest.VMware.Disks {
		if d.Supported {
			supported++
		}
	}
	if supported == 0 {
		return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED", Message: "el manifiesto no tiene discos respaldables"}
	}

	type newFile struct{ ds, dir, base string }
	var (
		bytesDone    int64
		diskIdx      int
		oldToReplace []vmware.DiskBacking
		newDisks     []*types.VirtualDisk
		newFiles     []newFile
	)
	for i, d := range manifest.VMware.Disks {
		old := layout.Disks[i]
		if !d.Supported {
			r.Log.Warn("disco no respaldado OMITIDO en el restore in_place (se conserva el actual)",
				"index", i, "label", d.Label, "reason", d.ExcludeReason)
			continue
		}
		if old.DatastoreName == "" || old.BaseName == "" {
			return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED",
				Message: fmt.Sprintf("el disco %q de la VM destino no es un VMDK estándar (RDM/raw): no se puede sustituir in_place", old.Label)}
		}
		pct := 10 + (diskIdx*55)/maxInt(supported, 1)
		progress(pct, fmt.Sprintf("subiendo disco %d (%s) al datastore %s", diskIdx,
			humanBytes(d.CapacityBytes), old.DatastoreName), bytesDone)

		// Reintento idempotente: limpia los ficheros de un intento anterior.
		base := fmt.Sprintf("bdr-restore-%s-disk%d", shortManifestID(manifest.ManifestID), diskIdx)
		if derr := t.DeleteRestoredVMDKs(ctx, old.DatastoreName, old.Dir, base); derr != nil {
			r.Log.Warn("no se pudieron limpiar restos de un intento anterior", "disk", diskIdx, "error", derr.Error())
		}

		src, err := newDiskBlobReader(ctx, dest, manifest, diskIdx, func(read int64) {
			progress(pct, fmt.Sprintf("disco %d: %s leídos y verificados del destino", diskIdx, humanBytes(read)), bytesDone+read)
		})
		if err != nil {
			return nil, err
		}
		if uerr := t.UploadFlatDiskForRestore(ctx, old.DatastoreName, old.Dir,
			base, d.CapacityBytes, src); uerr != nil {
			return nil, toCodeError(uerr)
		}
		nd, derr := vmware.NewRestoredDiskDevice(old, base, d.CapacityBytes)
		if derr != nil {
			_ = t.DeleteRestoredVMDKs(ctx, old.DatastoreName, old.Dir, base)
			return nil, toCodeError(derr)
		}
		oldToReplace = append(oldToReplace, old)
		newDisks = append(newDisks, nd)
		newFiles = append(newFiles, newFile{ds: old.DatastoreName, dir: old.Dir, base: base})
		bytesDone += d.CapacityBytes
		diskIdx++
	}

	// Swap atómico de discos: detach de los actuales + attach de los
	// restaurados. Los ficheros viejos se conservan.
	progress(70, "swap de discos (ReconfigVM_Task): detach actuales + attach restaurados", bytesDone)
	var restoredPaths []string
	for _, f := range newFiles {
		p := f.base + ".vmdk"
		if f.dir != "" {
			p = path.Join(f.dir, p)
		}
		restoredPaths = append(restoredPaths, fmt.Sprintf("[%s] %s", f.ds, p))
	}
	if serr := t.SwapVMDisks(ctx, payload.TargetVMID, oldToReplace, newDisks); serr != nil {
		r.Log.Warn("swap de discos fallido; la reconfiguración es atómica, se conservan los discos originales",
			"vm", target.Name, "error", serr.Error())
		// Red de seguridad: si la VM quedó sin los discos originales, re-attach.
		if rberr := t.RollbackVMDisks(ctx, payload.TargetVMID, oldToReplace, restoredPaths); rberr != nil {
			return nil, &CodeError{Code: "E_VMWARE_RESTORE",
				Message: fmt.Sprintf("swap fallido (%v) y el rollback también (%v): revisa los discos de %q manualmente", serr, rberr, target.Name)}
		}
		for _, f := range newFiles {
			_ = t.DeleteRestoredVMDKs(ctx, f.ds, f.dir, f.base)
		}
		return nil, toCodeError(serr)
	}

	// Verificación opcional post-restore.
	if payload.VerifyAfterRestore {
		progress(90, "verificación post-restore (relectura del disco desde ESXi)", bytesDone)
		expected := ""
		if len(restoredPaths) > 0 {
			expected = restoredPaths[0]
		}
		if verr := r.verifyRestoredDisk(ctx, t, payload.TargetVMID, manifest, 0, expected); verr != nil {
			// Los discos restaurados no coinciden con el manifiesto: se
			// re-attachan los originales (ficheros intactos) y se borran los
			// nuevos para no dejar la VM con datos dudosos.
			r.Log.Warn("verificación post-restore fallida; se revierte a los discos originales",
				"vm", target.Name, "error", verr.Error())
			if rberr := t.RollbackVMDisks(ctx, payload.TargetVMID, oldToReplace, restoredPaths); rberr != nil {
				return nil, &CodeError{Code: "E_VMWARE_VERIFY",
					Message: fmt.Sprintf("verificación fallida (%v) y el rollback también (%v): revisa la VM %q manualmente",
						verr, rberr, target.Name)}
			}
			for _, f := range newFiles {
				_ = t.DeleteRestoredVMDKs(ctx, f.ds, f.dir, f.base)
			}
			return nil, &CodeError{Code: "E_VMWARE_VERIFY", Message: verr.Error()}
		}
		result.Verified = true
	}

	// Éxito: los VMDK viejos ya no están attached — se borran del datastore.
	progress(95, "borrando los discos antiguos (post-swap exitoso)", bytesDone)
	if derr := t.DeleteOldDiskFiles(ctx, oldToReplace); derr != nil {
		r.Log.Warn("no se pudieron borrar todos los VMDK antiguos (libera espacio a mano)",
			"vm", target.Name, "error", derr.Error())
	}

	// Arranque opcional.
	if payload.StartAfterRestore == nil || *payload.StartAfterRestore {
		progress(97, "encendiendo la VM restaurada", bytesDone)
		if perr := t.PowerOn(ctx, payload.TargetVMID); perr != nil {
			r.Log.Warn("no se pudo encender la VM restaurada", "error", perr.Error())
		}
	}

	result.VMMoRef = payload.TargetVMID
	result.Name = target.Name
	result.Mode = "in_place"
	result.BytesTotal = bytesDone
	result.DurationMS = time.Since(start).Milliseconds()
	result.ManifestID = manifest.ManifestID
	result.ManifestSHA256 = manifest.Tooling.ManifestSHA256
	progress(100, fmt.Sprintf("restauración in_place completa: %s restaurados", humanBytes(bytesDone)), bytesDone)
	r.Log.Info("RESTORE_VMWARE in_place ok", "vm", target.Name, "manifest", payload.ManifestKey)
	return json.Marshal(result)
}

// RestoreVM restaura un punto VMware (fase 6: modo new).
func (r *VMwareRunner) RestoreVM(ctx context.Context, creds *contracts.RepositoryCredentials,
	vmCreds *contracts.VMwareCredentials, vmTarget *contracts.VMwareCredentials,
	payload contracts.RestoreVMwareJobPayload, progress func(percent int, msg string, bytesDone int64)) (res json.RawMessage, err error) {

	if vmCreds == nil {
		return nil, &CodeError{Code: "E_VMWARE_CREDENTIALS",
			Message: "the server did not deliver VMware credentials (source) for this job"}
	}
	if payload.ManifestKey == "" {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "manifest_key es obligatorio"}
	}
	if payload.Mode == "" {
		payload.Mode = "new"
	}
	switch payload.Mode {
	case "new", "in_place":
	default:
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: fmt.Sprintf("mode inválido: %q (new | in_place)", payload.Mode)}
	}
	start := time.Now()
	progress(2, "conectando con "+vmware.SanitizeURL(vmCreds.URL), 0)

	c, err := vmware.NewClient(vmwareConfigFrom(vmCreds))
	if err != nil {
		return nil, toCodeError(err)
	}
	defer func() {
		if cerr := c.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("no se pudo cerrar la sesión vSphere", "error", cerr.Error())
		}
	}()

	// Manifiesto del destino de almacenamiento.
	dest, err := newUploadDest(ctx, creds, "vm", "", "", 0)
	if err != nil {
		return nil, err
	}
	mb, err := dest.getManifest(ctx, payload.ManifestKey)
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "leer manifiesto: " + err.Error()}
	}
	manifest, err := pkgimg.UnManifestForRestore(mb)
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "manifiesto inválido: " + err.Error()}
	}
	// Integridad PRIMERO: el sello cubre el JSON completo del manifiesto, así
	// que cualquier mutación posterior (síntesis cross) debe hacerse DESPUÉS
	// de verificar. En orden inverso el SHA-256 nunca cuadraría.
	if err := manifest.VerifyStructure(); err != nil {
		return nil, &CodeError{Code: "E_VMWARE_VERIFY", Message: "estructura del manifiesto: " + err.Error()}
	}
	if err := manifest.ValidateForRestore(); err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "manifiesto: " + err.Error()}
	}
	if manifest.SchemaVersion == pkgimg.SchemaVersionV2 && manifest.Provider == pkgimg.ProviderVMware {
		// Restore normal VMware→VMware: la topología del manifiesto manda.
		// (El bloque cross de abajo NO aplica.)
	} else {
		// Restore cross-hipervisor: v1 kind=vm (Proxmox) o kind=image
		// (física/VSS) → la topología se sintetiza y SIEMPRE se crea una VM
		// nueva (in_place entre hipervisores no tiene sentido).
		if payload.Mode == "in_place" {
			return nil, &CodeError{Code: "E_VALIDATION",
				Message: "el restore cross-hipervisor siempre crea una VM nueva (mode=new): el modo in_place solo aplica entre puntos del mismo proveedor"}
		}
		if manifest.Kind != "vm" && manifest.Kind != "image" {
			return nil, &CodeError{Code: "E_VALIDATION",
				Message: fmt.Sprintf("el punto %q no es restaurable en VMware (solo VMs de Proxmox o imágenes físicas)", manifest.Kind)}
		}
		payload.Mode = "new"
		vmMeta, serr := synthesizeCrossToVMware(manifest, payload)
		if serr != nil {
			return nil, serr
		}
		manifest.VMware = vmMeta
	}
	if err := r.checkIncrementalChain(ctx, dest, manifest); err != nil {
		return nil, err
	}

	switch payload.Mode {
	case "in_place":
		if !payload.ConfirmDestructive {
			return nil, &CodeError{Code: "E_VALIDATION",
				Message: "restore in_place destruye los discos de la VM destino: pide confirm_destructive=true"}
		}
		return r.restoreInPlace(ctx, dest, vmCreds, vmTarget, payload, manifest, progress, start)
	default:
		return r.restoreNew(ctx, creds, dest, vmCreds, vmTarget, payload, manifest, progress, start)
	}
}

// restoreNew restaura a una VM NUEVA: sube descriptor+flat por el datastore
// HTTP del destino (streaming desde los blobs, sin ficheros temporales) y
// crea la VM con la topología REAL del manifiesto en un solo CreateVM_Task.
// Reanudación por disco: cada disco se sube íntegro de forma idempotente.
func (r *VMwareRunner) restoreNew(ctx context.Context, creds *contracts.RepositoryCredentials,
	dest uploadDest, vmCreds *contracts.VMwareCredentials, vmTarget *contracts.VMwareCredentials,
	payload contracts.RestoreVMwareJobPayload,
	manifest *pkgimg.Manifest, progress func(percent int, msg string, bytesDone int64), start time.Time) (json.RawMessage, error) {

	var result contracts.RestoreVMwareJobResult

	targetCreds := vmCreds // restore local: misma instancia por defecto
	if payload.TargetInstanceID != "" && payload.TargetInstanceID != vmCreds.InstanceID && vmTarget != nil {
		targetCreds = vmTarget
	}

	// Cliente DESTINO (donde se crea la VM).
	t, err := vmware.NewClient(vmwareConfigFrom(targetCreds))
	if err != nil {
		return nil, toCodeError(err)
	}
	defer func() {
		if cerr := t.Close(context.WithoutCancel(ctx)); cerr != nil {
			r.Log.Warn("no se pudo cerrar la sesión del destino", "error", cerr.Error())
		}
	}()

	// Nombre final: el pedido o el del manifiesto.
	finalName := payload.TargetName
	if finalName == "" {
		finalName = manifest.VMware.Name
	}

	// Datastore destino: el pedido o el del manifiesto (mismo nombre).
	dsMoref := payload.TargetDatastore
	if dsMoref == "" && len(manifest.VMware.Disks) > 0 {
		dsMoref = manifest.VMware.Disks[0].DatastoreName
	}

	// Directorio del datastore: el nombre final de la VM.
	dir := vmware.DatastoreDirName(finalName)

	// Limpieza de un restore anterior con el mismo nombre: la VM registrada
	// (si existe) se destruye y el directorio del datastore se borra. El
	// restore new es IDEMPOTENTE respecto al nombre destino. Esto NO toca
	// la VM origen ni nada más.
	if verr := t.CleanupRestoredVM(ctx, dsMoref, dir, finalName); verr != nil {
		r.Log.Warn("no se pudo limpiar un restore anterior con el mismo nombre (continúa: los ficheros se sobrescribirán)",
			"vm", finalName, "error", verr.Error())
	}

	// Subida de cada disco respaldado (descriptor + flat en streaming con
	// verificación SHA-256 por blob al vuelo).
	supported := 0
	for _, d := range manifest.VMware.Disks {
		if d.Supported {
			supported++
		}
	}
	if supported == 0 {
		return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED", Message: "el manifiesto no tiene discos respaldables"}
	}
	// Pre-vuelo del vTPM: comprobar el key provider predeterminado ANTES de
	// subir nada (el fallo de cifrado llegaría tras horas de transferencia).
	hasTPM := payload.TPM != nil && *payload.TPM && manifest.VMware != nil && manifest.VMware.TPM
	if hasTPM {
		if _, err := t.DefaultKeyProviderID(ctx); err != nil {
			return nil, toCodeError(err)
		}
		progress(3, "key provider predeterminado operativo: la VM se cifrará para el vTPM", 0)
	}

	var bytesDone int64
	diskIdx := 0
	anyResized := false
	for i, d := range manifest.VMware.Disks {
		if !d.Supported {
			r.Log.Warn("disco no respaldado OMITIDO en el restore", "index", i, "reason", d.ExcludeReason)
			continue
		}
		origBytes := d.CapacityBytes
		targetBytes, resizeMode, resized := resolveDiskResize(diskIdx, origBytes, payload.DiskResizes, payload.DiskResizeMode)
		if resized {
			anyResized = true
			manifest.VMware.Disks[i].CapacityBytes = targetBytes
		}
		pct := 10 + (diskIdx*60)/supported

		switch {
		case resized && (targetBytes < origBytes || (targetBytes > origBytes && resizeMode != contracts.DiskResizeModeKeep && runtime.GOOS == "linux")):
			if runtime.GOOS != "linux" {
				return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED",
					Message: "reducir discos al restaurar en VMware requiere un agente Linux con espacio temporal suficiente"}
			}
			progress(pct, fmt.Sprintf("redimensionando disco %d (%s → %s, modo %s) en staging", diskIdx,
				humanBytes(origBytes), humanBytes(targetBytes), resizeMode), bytesDone)
			tmpDir := r.DataDir
			if tmpDir == "" {
				tmpDir = os.TempDir()
			}
			tmpFile, terr := os.CreateTemp(tmpDir, "bdr-vmware-resize-*.raw")
			if terr != nil {
				return nil, &CodeError{Code: "E_DISK", Message: fmt.Sprintf("crear staging temporal para disco %d: %v", diskIdx, terr)}
			}
			tmpPath := tmpFile.Name()
			if terr := tmpFile.Truncate(targetBytes); terr != nil {
				_ = tmpFile.Close()
				_ = os.Remove(tmpPath)
				return nil, &CodeError{Code: "E_DISK", Message: fmt.Sprintf("reservar staging de %s: %v", humanBytes(targetBytes), terr)}
			}
			_ = tmpFile.Close()

			var diskStreams []pkgimg.Stream
			var streamTotal int64
			for _, s := range manifest.Streams {
				if s.Disk != diskIdx {
					continue
				}
				diskStreams = append(diskStreams, s)
				if s.Offset+s.Bytes > streamTotal {
					streamTotal = s.Offset + s.Bytes
				}
			}
			var diskMeta pkgimg.Disk
			for _, dm := range manifest.Disks {
				if dm.Index == diskIdx {
					diskMeta = dm
					break
				}
			}
			rerr := restoreDiskWithCoWResize(ctx, dest, BareMetalDiskTarget{
				DiskIndex:  diskIdx,
				TargetPath: tmpPath,
				DeviceSize: targetBytes,
				ResizeMode: resizeMode,
			}, diskMeta, diskStreams, streamTotal, BareMetalRestoreOptions{
				Verify:  payload.VerifyAfterRestore,
				FixBoot: false,
			}, func(p BareMetalProgress) {
				progress(pct, fmt.Sprintf("disco %d (%s): %s / %s", diskIdx, p.Phase, humanBytes(p.BytesDone), humanBytes(p.BytesTotal)), bytesDone)
			}, func(warn string) {
				r.Log.Warn(warn, "disk", diskIdx)
			})
			if rerr != nil {
				_ = os.Remove(tmpPath)
				return nil, &CodeError{Code: "E_VMWARE_RESTORE", Message: fmt.Sprintf("redimensionado de disco %d: %v", diskIdx, rerr)}
			}
			rf, oerr := os.Open(tmpPath)
			if oerr != nil {
				_ = os.Remove(tmpPath)
				return nil, &CodeError{Code: "E_DISK", Message: fmt.Sprintf("abrir staging %s: %v", tmpPath, oerr)}
			}
			progress(pct, fmt.Sprintf("subiendo disco %d redimensionado (%s) al datastore", diskIdx, humanBytes(targetBytes)), bytesDone)
			uerr := t.UploadFlatDiskForRestore(ctx, dsMoref, dir, vmware.DatastoreDiskName(diskIdx), targetBytes, rf)
			_ = rf.Close()
			_ = os.Remove(tmpPath)
			if uerr != nil {
				return nil, toCodeError(uerr)
			}
			bytesDone += targetBytes
		default:
			if resized && targetBytes > origBytes && resizeMode != contracts.DiskResizeModeKeep && runtime.GOOS != "linux" {
				r.Log.Warn("la expansión automática de particiones en VMware requiere un agente Linux; se amplía el disco dejando espacio sin asignar al final",
					"disk", diskIdx, "orig", origBytes, "target", targetBytes)
			}
			progress(pct, fmt.Sprintf("subiendo disco %d (%s) al datastore", diskIdx, humanBytes(targetBytes)), bytesDone)
			src, err := newDiskBlobReader(ctx, dest, manifest, diskIdx, func(read int64) {
				progress(pct, fmt.Sprintf("disco %d: %s leídos y verificados del destino", diskIdx, humanBytes(read)), bytesDone+read)
			})
			if err != nil {
				return nil, err
			}
			var reader io.Reader = src
			if resized && targetBytes > origBytes {
				reader = wrapZeroPadReader(src, targetBytes-origBytes)
			}
			// La subida es idempotente: un reintento re-sube el disco completo.
			if uerr := t.UploadFlatDiskForRestore(ctx, dsMoref, dir,
				vmware.DatastoreDiskName(diskIdx), targetBytes, reader); uerr != nil {
				return nil, toCodeError(uerr)
			}
			bytesDone += targetBytes
		}
		diskIdx++
	}

	// CreateVM_Task con la topología REAL: controladoras, discos con backing
	// pre-cargado, hardware, firmware y NICs.
	progress(80, fmt.Sprintf("creando la VM restaurada %q con la configuración del manifiesto", finalName), bytesDone)
	restored, err := t.CreateVMFromManifest(ctx, manifest, finalName, dsMoref, dir, payload.ConnectNICsOnBoot)
	if err != nil {
		// La VM creada con fallo en la config deja el datastore sucio: limpiar.
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer ccancel()
		if derr := t.DeleteRestoreDir(cctx, dsMoref, dir); derr != nil {
			r.Log.Warn("no se pudo limpiar el directorio del datastore tras el fallo", "dir", dir, "error", derr.Error())
		}
		return nil, toCodeError(err)
	}

	// vTPM (cross desde VMs con TPM): la VM debe estar CIFRADA antes de
	// añadir el dispositivo (vCenter 7.0 U2+/8/9 auto-cifra VM Home al añadir
	// VirtualTPM, con fallback a CryptoSpecEncrypt o política SPBM). El
	// estado criptográfico del origen NO migra: BitLocker puede pedir su
	// clave de recuperación. Cualquier fallo aquí destruye la VM y su
	// directorio (cleanup garantizado).
	if manifest.VMware.TPM && (payload.TPM == nil || !*payload.TPM) {
		r.Log.Warn("la VM origen tenía vTPM y NO se añade al restore (pide vTPM en el asistente si el guest lo necesita): BitLocker puede pedir su clave de recuperación",
			"vm", finalName)
	}
	if payload.TPM != nil && *payload.TPM && manifest.VMware.TPM {
		progress(85, "añadiendo vTPM 2.0 y cifrando VM Home", bytesDone)
		if terr := t.AttachTPM(ctx, restored); terr != nil {
			cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
			defer ccancel()
			if derr := t.DestroyVM(cctx, restored.Reference().Value); derr != nil {
				r.Log.Warn("no se pudo destruir la VM restaurada tras el fallo del vTPM", "error", derr.Error())
			}
			if derr := t.DeleteRestoreDir(cctx, dsMoref, dir); derr != nil {
				r.Log.Warn("no se pudo limpiar el directorio del datastore tras el fallo", "dir", dir, "error", derr.Error())
			}
			return nil, toCodeError(terr)
		}
	}

	// Verificación opcional post-restore (relectura del disco desde ESXi).
	if payload.VerifyAfterRestore && !anyResized {
		progress(92, "verificación post-restore (relectura del disco desde ESXi)", bytesDone)
		if verr := r.verifyRestoredDisk(ctx, t, restored.Reference().Value, manifest, 0, ""); verr != nil {
			// La VM queda creada pero el restore se declara fallido.
			cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
			defer ccancel()
			if derr := t.DestroyVM(cctx, restored.Reference().Value); derr != nil {
				r.Log.Warn("no se pudo destruir la VM restaurada tras el fallo de verificación", "error", derr.Error())
			}
			return nil, &CodeError{Code: "E_VMWARE_VERIFY", Message: verr.Error()}
		}
		result.Verified = true
	}

	// Arranque opcional (NICs desconectadas salvo petición explícita).
	if payload.StartAfterRestore == nil || *payload.StartAfterRestore {
		progress(97, "encendiendo la VM restaurada", bytesDone)
		if perr := t.PowerOn(ctx, restored.Reference().Value); perr != nil {
			r.Log.Warn("no se pudo encender la VM restaurada", "error", perr.Error())
		}
	}

	result.VMMoRef = restored.Reference().Value
	result.Name = finalName
	result.Mode = "new"
	result.BytesTotal = bytesDone
	result.DurationMS = time.Since(start).Milliseconds()
	result.ManifestID = manifest.ManifestID
	result.ManifestSHA256 = manifest.Tooling.ManifestSHA256
	progress(100, fmt.Sprintf("restauración completa: %s restaurados", humanBytes(bytesDone)), bytesDone)
	r.Log.Info("RESTORE_VMWARE ok", "vm", finalName, "manifest", payload.ManifestKey)
	return json.Marshal(result)
}
