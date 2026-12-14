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
	if payload.ConsistencyMode != "" && payload.ConsistencyMode != "cold" {
		return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED",
			Message: "el backup en caliente llega en la fase 5 (fase 4: solo VM apagada)"}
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
	if vm.PowerState != "poweredOff" {
		return nil, &CodeError{Code: "E_VMWARE_UNSUPPORTED",
			Message: fmt.Sprintf("la VM %s está %s: el backup en caliente llega en la fase 5", vm.Name, vm.PowerState)}
	}
	if len(vm.Snapshots) > 0 {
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
	// Consistencia REAL de fase 4: VM apagada.
	manifest.Consistency = "cold_stopped"

	// Apertura de flujos vía lease NFC (semáforo por host incluido).
	export, err := c.ExportVM(ctx, payload.VMMoRef)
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
		result, err = r.captureVMDisks(ctx, dest, manifest, manifest.VMware, open, progress)
	}()
	if err != nil {
		return nil, err
	}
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

	progress(100, fmt.Sprintf("backup completo: %s leídos, %s subidos", humanBytes(result.BytesTotal), humanBytes(result.BytesUploaded)), result.BytesTotal)
	r.Log.Info("BACKUP_VMWARE ok",
		"vm", vm.Name, "moref", payload.VMMoRef,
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
