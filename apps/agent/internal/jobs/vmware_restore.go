// Restauración VMware (fase 6, restore new): subida de discos por el
// datastore HTTP del destino (streaming desde los blobs, sin ficheros
// temporales) y CreateVM_Task con la topología REAL del manifiesto. Vía
// compatible con ESXi standalone y vCenter (el OvfManager de standalone está
// degradado y el ImportVApp de VMs encendidas no existe).
//
// Reanudación a GRANULARIDAD DE DISCO: cada disco se sube íntegro de forma
// idempotente; el reintento re-sube solo los discos pendientes.
package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// restoreInPlace restaura los discos sobre una VM EXISTENTE (fase 7): VM de
// staging temporal (ImportVApp → detach → swap de backing → destroy).
// Pendiente de implementación en la fase 7.
func (r *VMwareRunner) restoreInPlace(ctx context.Context, dest uploadDest,
	vmCreds *contracts.VMwareCredentials, payload contracts.RestoreVMwareJobPayload,
	manifest *pkgimg.Manifest, progress func(percent int, msg string, bytesDone int64), start time.Time) (json.RawMessage, error) {

	return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED",
		Message: "el restore in_place llega en la fase 7 (fase 6 restaura VMs nuevas)"}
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
	if manifest.SchemaVersion != pkgimg.SchemaVersionV2 || manifest.Provider != pkgimg.ProviderVMware {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: fmt.Sprintf("el punto no es VMware v2 (schema %d, provider %q)", manifest.SchemaVersion, manifest.Provider)}
	}
	if err := manifest.VerifyStructure(); err != nil {
		return nil, &CodeError{Code: "E_VMWARE_VERIFY", Message: "estructura del manifiesto: " + err.Error()}
	}
	if err := manifest.ValidateForRestore(); err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "manifiesto: " + err.Error()}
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
		return r.restoreInPlace(ctx, dest, vmCreds, payload, manifest, progress, start)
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
	var bytesDone int64
	diskIdx := 0
	for i, d := range manifest.VMware.Disks {
		if !d.Supported {
			r.Log.Warn("disco no respaldado OMITIDO en el restore", "index", i, "reason", d.ExcludeReason)
			continue
		}
		pct := 10 + (diskIdx*60)/supported
		progress(pct, fmt.Sprintf("subiendo disco %d (%s) al datastore", diskIdx, humanBytes(d.CapacityBytes)), bytesDone)
		src, err := newDiskBlobReader(ctx, dest, manifest, diskIdx, func(read int64) {
			progress(pct, fmt.Sprintf("disco %d: %s leídos y verificados del destino", diskIdx, humanBytes(read)), bytesDone+read)
		})
		if err != nil {
			return nil, err
		}
		// La subida es idempotente: un reintento re-sube el disco completo.
		if uerr := t.UploadFlatDiskForRestore(ctx, dsMoref, dir,
			vmware.DatastoreDiskName(diskIdx), d.CapacityBytes, src); uerr != nil {
			return nil, toCodeError(uerr)
		}
		bytesDone += d.CapacityBytes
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

	// Verificación opcional post-restore (relectura del disco desde ESXi).
	if payload.VerifyAfterRestore {
		progress(92, "verificación post-restore (relectura del disco desde ESXi)", bytesDone)
		if verr := r.verifyRestoredDisk(ctx, t, restored.Reference().Value, manifest, 0); verr != nil {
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
