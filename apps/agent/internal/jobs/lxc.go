// Runner de contenedores LXC de Proxmox (BACKUP_LXC / RESTORE_LXC). Ejecuta
// en el propio nodo PVE con privilegios de root.
//
// Backup: pct config → vzdump --stdout (snapshot; fallback stop si el
// storage no soporta snapshots) comprimido con zstd en vuelo y subido por
// segmentos al destino (misma tubería que imagen/VM: SHA-256) → manifiesto
// con la configuración cruda (pct config). Nada se escribe en el disco del
// nodo PVE: el reintento regenera el archivo desde cero (un stream tar no
// es reproducible byte a byte, así que una subida a medias no es
// reanudable).
//
// Restore: descarga los segmentos del destino verificando SHA-256, los
// descomprime en un archivo temporal y repone el contenedor con `pct
// restore` (in_place: stop → destroy → restore → start; new: pct restore
// como CT nuevo con la config del manifiesto).
package jobs

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/integrity"
	"github.com/juansoler/bdr/packages/version"

	"github.com/klauspost/compress/zstd"
)

// BackupLXC archiva el contenedor al destino de almacenamiento.
// attachCleanupPrefix adjunta el prefijo del destino a un error de backup
// para que el panel ofrezca limpiar los objetos incompletos.
func attachCleanupPrefix(err error, dest uploadDest) {
	if ce, ok := err.(*CodeError); ok && ce != nil && ce.CleanupPrefix == "" && dest != nil {
		ce.CleanupPrefix = dest.Prefix()
	}
}

func (r *VMRunner) BackupLXC(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.BackupLXCJobPayload, progress func(percent int, msg string, bytesDone int64)) (res json.RawMessage, err error) {

	cfgOut, err := runProbe(60, "pct", "config", strconv.Itoa(payload.VMID))
	if err != nil {
		return nil, &CodeError{Code: "E_LXC_CONFIG", Message: err.Error()}
	}
	cfg := parseQMConfig(cfgOut)
	name := payload.Name
	if name == "" {
		name = cfg["hostname"]
	}
	// Los objetos se agrupan como
	// backup/<nodo-proxmox>/<ct>/<fecha>/lxc/<segmentos y manifiesto>.
	guest := name
	if guest == "" {
		guest = fmt.Sprintf("ct%d", payload.VMID)
	}
	machine := guestMachine(payload.Node, guest)
	date := time.Now().UTC().Format(dateFormat)
	dest, err := newUploadDestWithResume(ctx, creds, "lxc", machine, date, payload.ResumePrefix, payload.RetentionDays)
	if err != nil {
		return nil, err
	}
	defer func() { attachCleanupPrefix(err, dest) }()
	if objs, existingBytes := dest.ExistingStats(); objs > 0 {
		progress(0, fmt.Sprintf("resuming in %s (%d objects, %s already in target)", dest.Prefix(), objs, humanBytes(existingBytes)), 0)
	}
	start := time.Now()

	estimated := lxcEstimatedBytes(cfg)

	// Subida directa: vzdump --stdout → zstd en vuelo → segmentos al
	// destino. No se escribe nada en el disco del nodo: el staging local
	// (0.16.33–0.16.38) ocupaba en el PVE el tamaño comprimido del CT y un
	// intento fallido lo dejaba completo hasta el reintento o 48 h. Los
	// restos de esa época se depuran al empezar cada backup.
	r.removeLegacyStaging()

	manifest := &pkgimg.Manifest{
		SchemaVersion: 1,
		ManifestID:    fmt.Sprintf("lxc-%d-%d", payload.VMID, start.UnixMilli()),
		RunID:         payload.InstanceID,
		AgentID:       r.AgentID,
		Host:          pkgimg.Host{Hostname: name, OSFamily: "linux", OSVersion: cfg["ostype"], Arch: runtime.GOARCH},
		Kind:          "lxc",
		Consistency:   "filesystem_consistent",
		CapturedAt:    start.UTC().Format(time.RFC3339),
		Tooling:       pkgimg.Tooling{AgentVersion: version.Version},
		LXC: &pkgimg.LXC{
			VMID: payload.VMID, Name: name, Node: payload.Node,
			Unprivileged: cfg["unprivileged"] == "1",
			Config:       cfg,
		},
		Disks: []pkgimg.Disk{{Index: 0, TotalBytes: estimated}},
	}

	// vzdump a stdout: snapshot si el storage lo soporta; si falla sin
	// emitir datos, reintenta con stop (parada breve del contenedor).
	var mode string
	var segCount int
	var bytesDone int64
	var xerr error
	var lastErr error
	for _, m := range []string{"snapshot", "stop"} {
		manifest.Streams = nil // cada intento construye su propio manifiesto
		cmd, stdout, stderr, err := startVzdump(ctx, payload.VMID, m)
		if err != nil {
			lastErr = &CodeError{Code: "E_LXC_BACKUP", Message: err.Error()}
			continue // fallo al arrancar snapshot → prueba con stop
		}
		r.Log.Info("vzdump iniciado", "vmid", payload.VMID, "mode", m)
		segCount, bytesDone, xerr = streamArchive(ctx, dest, manifest, stdout, estimated, progress)
		if xerr != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return nil, xerr
		}
		waitErr := cmd.Wait()
		if waitErr == nil {
			mode = m
			break
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = waitErr.Error()
		}
		lastErr = &CodeError{Code: "E_LXC_BACKUP", Message: "vzdump: " + firstLines(msg, 2)}
		if ctx.Err() != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		// El fallback a stop solo tiene sentido si snapshot no llegó a
		// emitir datos (el storage no soporta snapshots): sin segmentos
		// subidos no hubo datos; a mitad de archivo el error es real y no
		// se re-intenta parando el CT.
		if segCount > 0 || m == "stop" {
			break
		}
	}
	if mode == "" {
		if lastErr == nil {
			lastErr = &CodeError{Code: "E_LXC_BACKUP", Message: "vzdump: could not generate the file"}
		}
		return nil, lastErr
	}

	out, err := finishCapture(ctx, dest, manifest, "lxc", progress, bytesDone)
	if err != nil {
		return nil, err
	}
	progress(100, fmt.Sprintf("complete file on the target (%s)", out.manifestKey), bytesDone)
	return json.Marshal(map[string]any{
		"manifest_id":     manifest.ManifestID,
		"manifest_key":    out.manifestKey,
		"manifest_sha256": manifest.Tooling.ManifestSHA256,
		"archive_sha256":  manifest.LXC.ArchiveSHA256,
		"vmid":            payload.VMID,
		"name":            name,
		"mode":            mode,
		"segments":        segCount,
		"bytes_total":     bytesDone,
		"duration_ms":     time.Since(start).Milliseconds(),
	})
}

// removeLegacyStaging elimina el directorio de staging de los agentes
// 0.16.33–0.16.38 (DataDir/lxc-staging): la subida vuelve a ser directa
// al destino y esos restos (archivos completos de intentos fallidos) solo
// ocuparían disco en el nodo PVE. Se invoca al empezar cada backup; sin
// efecto si no hay DataDir.
func (r *VMRunner) removeLegacyStaging() {
	if r.DataDir == "" {
		return
	}
	_ = os.RemoveAll(filepath.Join(r.DataDir, "lxc-staging"))
}

// startVzdump lanza `vzdump <vmid> --stdout --mode <mode>` y devuelve el
// comando (para Wait) y su stdout en streaming.
func startVzdump(ctx context.Context, vmid int, mode string) (*exec.Cmd, io.ReadCloser, *bytes.Buffer, error) {
	cmd := exec.CommandContext(ctx, "vzdump", strconv.Itoa(vmid), "--stdout", "--mode", mode)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, err
	}
	return cmd, stdout, stderr, nil
}

// streamArchive lee el archivo de vzdump, lo comprime con zstd y lo sube por
// segmentos (reanudación incremental), registrando los streams del
// manifiesto. Devuelve (segmentos, bytes subidos, error).
func streamArchive(ctx context.Context, dest uploadDest, manifest *pkgimg.Manifest,
	src io.Reader, estimated int64, progress func(percent int, msg string, bytesDone int64)) (int, int64, error) {

	vmID := 0
	if manifest.LXC != nil {
		vmID = manifest.LXC.VMID
	}
	buf := make([]byte, imageSegmentSize)
	var offset int64
	var bytesDone int64
	seg := 0
	archiveHasher := sha256.New()

	// Compresión en vuelo: vzdump --stdout emite tar sin comprimir; el
	// agente comprime con zstd mientras segmenta (menos datos en el destino).
	pr, pw := io.Pipe()
	go func() {
		zw, zerr := zstd.NewWriter(pw, zstd.WithEncoderConcurrency(1))
		if zerr != nil {
			_ = pw.CloseWithError(zerr)
			return
		}
		if _, err := io.Copy(zw, src); err != nil {
			_ = zw.Close()
			_ = pw.CloseWithError(err)
			return
		}
		// Close vuelca el epílogo del frame zstd; después cierra el pipe (EOF).
		if err := zw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()

	for {
		if err := ctx.Err(); err != nil {
			_ = pr.Close()
			return seg, bytesDone, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		n, rerr := io.ReadFull(pr, buf)
		if n == 0 && rerr == io.EOF {
			break
		}
		if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
			_ = pr.Close()
			return seg, bytesDone, &CodeError{Code: "E_LXC_BACKUP", Message: "leer vzdump: " + rerr.Error()}
		}
		chunk := buf[:n]
		archiveHasher.Write(chunk)
		sum := sha256Hex(chunk)
		name := fmt.Sprintf("ct%d-seg%04d", vmID, seg)
		key, reused, err := dest.putSegment(ctx, dest.Prefix()+name+"-"+sum, chunk, time.Now().UTC())
		if err != nil {
			_ = pr.Close()
			return seg, bytesDone, &CodeError{Code: "E_IMAGE_UPLOAD", Message: "subir segmento: " + err.Error()}
		}
		manifest.Streams = append(manifest.Streams, pkgimg.Stream{
			Disk: 0, Segment: seg, Name: name,
			Offset: offset, Bytes: int64(n), SHA256: sum,
			State: pkgimg.SegmentCompleted, Blob: key,
		})
		seg++
		offset += int64(n)
		bytesDone += int64(n)
		pct := 0
		if estimated > 0 {
			// Los bytes comprimidos son menores que el origen: el porcentaje
			// se calcula contra el origen estimado y se acota al 95 %.
			pct = int((bytesDone * 190) / estimated) // ratio ~2x de compresión
			if pct > 95 {
				pct = 95
			}
		}
		if reused {
			progress(pct, fmt.Sprintf("segmento %d (%s reutilizados)", seg, humanBytes(int64(n))), bytesDone)
		} else {
			progress(pct, fmt.Sprintf("segmento %d (%s)", seg, humanBytes(int64(n))), bytesDone)
		}
		if rerr == io.EOF || rerr == io.ErrUnexpectedEOF {
			break
		}
	}
	_ = pr.Close()
	if manifest.LXC != nil {
		manifest.LXC.ArchiveSHA256 = hex.EncodeToString(archiveHasher.Sum(nil))
	}
	return seg, bytesDone, nil
}

// lxcEstimatedBytes suma los tamaños declarados de rootfs y mount points
// (mpX) del pct config; sirve solo para el porcentaje de progreso.
func lxcEstimatedBytes(cfg map[string]string) int64 {
	total := int64(0)
	for k, v := range cfg {
		isVol := k == "rootfs" || (strings.HasPrefix(k, "mp") && len(k) > 2 && isNumeric(k[2:]))
		if !isVol {
			continue
		}
		for _, f := range strings.Split(v, ",") {
			if s, ok := strings.CutPrefix(f, "size="); ok {
				total += parseSizeG(s) * (1 << 30)
			}
		}
	}
	return total
}

func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// RestoreLXC repone el contenedor desde el manifiesto del destino.
func (r *VMRunner) RestoreLXC(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.RestoreLXCJobPayload, progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	// Restauración: lee por clave completa (payload.ManifestKey).
	dest, err := newUploadDest(ctx, creds, "lxc", "", "", 0)
	if err != nil {
		return nil, err
	}
	start := time.Now()

	mb, err := dest.getManifest(ctx, payload.ManifestKey)
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: err.Error()}
	}
	var manifest pkgimg.Manifest
	if err := json.Unmarshal(mb, &manifest); err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "invalid manifest: " + err.Error()}
	}
	if manifest.LXC == nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "the manifest is not for a Proxmox LXC container"}
	}
	if err := manifest.VerifyStructure(); err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "manifest integrity check failed: " + err.Error()}
	}

	mode := payload.Mode
	if mode != "new" && mode != "in_place" {
		mode = "in_place"
	}
	targetVMID := payload.TargetVMID
	if mode == "new" {
		targetVMID, err = resolveTargetVMID(targetVMID, payload.VMIDPolicy)
		if err != nil {
			code := "E_LXC_RESTORE"
			if strings.Contains(err.Error(), "already exists") {
				code = "E_VMID_CONFLICT"
			}
			return nil, &CodeError{Code: code, Message: err.Error()}
		}
	}
	if mode == "in_place" && targetVMID <= 0 {
		targetVMID = manifest.LXC.VMID
	}

	// Storage destino del rootfs: StorageMap[orig] -> payload.TargetStorage -> storage original.
	origRootStorage := lxcRootfsStorage(manifest.LXC.Config)
	storage := remapStorageForDisk(origRootStorage+":0", payload.StorageMap, payload.TargetStorage)
	if storage == "" {
		storage = origRootStorage
	}

	// Fichero del dump para `pct restore` (necesita una ruta local). Con
	// DataDir el nombre es determinista por manifiesto y un reintento
	// reanuda la descarga: los segmentos ya verificados se re-comprueban
	// leyendo su rango del fichero local (sin re-descargar). Sin DataDir,
	// temporal aleatorio y limpieza al salir (comportamiento clásico).
	tmpDir := "/var/tmp"
	if r.DataDir != "" {
		tmpDir = filepath.Join(r.DataDir, "tmp")
	}
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, &CodeError{Code: "E_LXC_RESTORE", Message: "could not create the temporary directory: " + err.Error()}
	}
	tmpPath := filepath.Join(tmpDir, fmt.Sprintf("bdr-lxc-restore-%s.tar.zst",
		restoreFingerprint(payload.ManifestKey)))
	// Depura dumps de restauraciones abandonadas de más de 48 h (el
	// reintento solo reutiliza los recientes).
	if old, err := filepath.Glob(filepath.Join(tmpDir, "bdr-lxc-restore-*.tar.zst")); err == nil {
		for _, p := range old {
			if p == tmpPath {
				continue
			}
			if fi, ierr := os.Stat(p); ierr == nil && fi.ModTime().Before(time.Now().Add(-48*time.Hour)) {
				_ = os.Remove(p)
			}
		}
	}

	resume := loadRestoreState(r.DataDir, payload.ManifestKey, "")
	restoreFailed := true
	normalized := "" // dump re-escrito con una sola capa (backups legacy)
	defer func() {
		if restoreFailed {
			// Un reintento continúa desde aquí: conserva dump y estado.
			return
		}
		_ = os.Remove(tmpPath)
		if normalized != "" && normalized != tmpPath {
			_ = os.Remove(normalized)
		}
		resume.Clear()
	}()
	if len(resume.Done) > 0 {
		r.Log.Info("resuming LXC restore", "segmentos_completados", len(resume.Done))
	}

	tmpFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, &CodeError{Code: "E_LXC_RESTORE", Message: "could not create the temporary file: " + err.Error()}
	}
	defer func() { _ = tmpFile.Close() }()

	// Descarga y verificación: escribe cada segmento en su offset del dump
	// concatenado y verifica el SHA-256 del formato comprimido.
	totalStreams := len(manifest.Streams)
	done := 0
	var bytesDone int64
	for _, s := range manifest.Streams {
		if err := ctx.Err(); err != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		if s.Zero || s.Blob == "" {
			continue
		}
		if resume.Has(s.Name) {
			// Re-verifica el rango local del intento anterior.
			h := sha256.New()
			sec := io.NewSectionReader(tmpFile, s.Offset, s.Bytes)
			if nv, cerr := io.Copy(h, sec); cerr == nil && nv == s.Bytes &&
				strings.EqualFold(hex.EncodeToString(h.Sum(nil)), s.SHA256) {
				bytesDone += s.Bytes
				done++
				continue
			}
			// Corrupto o a medias: se descarga de nuevo.
		}
		progress(5+(done*55)/maxInt(totalStreams, 1),
			fmt.Sprintf("descargando %s (%d/%d)", s.Name, done+1, totalStreams), bytesDone)
		h := sha256.New()
		n, cerr := copyStream(ctx, dest, s, tmpFile, s.Bytes, h, func(aviso string) {
			progress(5, aviso, bytesDone)
			r.Log.Warn(aviso)
		})
		if cerr != nil {
			return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: fmt.Sprintf("segmento %s: %v", s.Name, cerr)}
		}
		if n != s.Bytes {
			return nil, &CodeError{Code: "E_IMAGE_UPLOAD",
				Message: fmt.Sprintf("segment %s: %d bytes, expected %d (incomplete file on the target)", s.Name, n, s.Bytes)}
		}
		if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, s.SHA256) {
			return nil, &CodeError{Code: "E_IMAGE_UPLOAD",
				Message: fmt.Sprintf("segment %s: SHA-256 mismatch (corrupt target or partial capture)", s.Name)}
		}
		resume.Mark(s.Name)
		bytesDone += n
		done++
	}
	if err := tmpFile.Sync(); err != nil {
		return nil, &CodeError{Code: "E_LXC_RESTORE", Message: "could not close the temporary file: " + err.Error()}
	}
	if manifest.LXC.ArchiveSHA256 != "" {
		if fi, serr := tmpFile.Stat(); serr == nil {
			integrity.DropFileCache(tmpFile, 0, fi.Size())
		}
		if _, serr := tmpFile.Seek(0, io.SeekStart); serr == nil {
			h := sha256.New()
			if _, cerr := io.CopyBuffer(h, tmpFile, make([]byte, 256<<10)); cerr != nil {
				return nil, &CodeError{Code: "E_RESTORE_VERIFY", Message: "LXC dump re-read: " + cerr.Error()}
			}
			if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, manifest.LXC.ArchiveSHA256) {
				return nil, &CodeError{Code: "E_RESTORE_VERIFY",
					Message: fmt.Sprintf("LXC dump corrupt on disk (%s != %s)", got, manifest.LXC.ArchiveSHA256)}
			}
		}
	}
	_ = tmpFile.Close()

	// pct restore solo descomprime una capa: si el dump llegó
	// doble-comprimido (backups de agentes 0.16.33–0.16.38), se re-escribe
	// con una sola capa de zstd antes de restaurar.
	dumpPath, nerr := normalizeLXCDump(tmpPath)
	if nerr != nil {
		return nil, &CodeError{Code: "E_LXC_RESTORE", Message: "normalize the dump: " + nerr.Error()}
	}
	normalized = dumpPath

	out, err := r.finishLXCRestore(ctx, payload, &manifest, mode, targetVMID, storage, hostnameForRestore(payload, &manifest, mode), dumpPath, start, bytesDone, totalStreams, progress)
	if err != nil {
		return nil, err
	}
	// Restauración completa: el dump y el estado ya no hacen falta.
	restoreFailed = false
	return out, nil
}

// hostnameForRestore calcula el hostname destino del CT restaurado.
func hostnameForRestore(payload contracts.RestoreLXCJobPayload, manifest *pkgimg.Manifest, mode string) string {
	if mode != "new" {
		return ""
	}
	if payload.TargetName != "" {
		return payload.TargetName
	}
	return manifest.LXC.Name
}

// finishLXCRestore ejecuta la fase de pct del restore (stop/destroy en
// in_place, restore y start) y serializa el resultado del job.
func (r *VMRunner) finishLXCRestore(ctx context.Context, payload contracts.RestoreLXCJobPayload,
	manifest *pkgimg.Manifest, mode string, targetVMID int, storage, hostname, tmpPath string,
	start time.Time, bytesDone int64, totalStreams int,
	progress func(percent int, msg string, bytesDone int64)) (json.RawMessage, error) {

	if mode == "in_place" {
		// Restaura sobre el propio CT: parada, destrucción y restore con la
		// config del archivo. Destructivo: si pct restore falla, el CT
		// queda destruido (el archivo sigue en el destino para reintentar).
		progress(62, "pct stop "+strconv.Itoa(targetVMID), bytesDone)
		if _, serr := runProbe(600, "pct", "stop", strconv.Itoa(targetVMID)); serr != nil {
			r.Log.Warn("pct stop failed (already stopped or missing?)", "vmid", targetVMID, "error", serr.Error())
		}
		if _, derr := runProbe(300, "pct", "destroy", strconv.Itoa(targetVMID), "--purge"); derr != nil {
			if strings.Contains(strings.ToLower(derr.Error()), "does not exist") ||
				strings.Contains(strings.ToLower(derr.Error()), "no existe") {
				r.Log.Info("the source CT does not exist; restoring as new", "vmid", targetVMID)
			} else {
				return nil, &CodeError{Code: "E_LXC_RESTORE",
					Message: fmt.Sprintf("pct destroy %d: %v (in-place restore requires deleting the CT; use \"new\" mode to keep it)", targetVMID, derr)}
			}
		}
	}

	progress(65, "pct restore "+strconv.Itoa(targetVMID)+" (storage "+storage+")", bytesDone)
	args := []string{"restore", strconv.Itoa(targetVMID), tmpPath, "--storage", storage}
	if hostname != "" {
		args = append(args, "--hostname", hostname)
	}
	if _, rerr := runProbe(1800, "pct", args...); rerr != nil {
		return nil, &CodeError{Code: "E_LXC_RESTORE", Message: "pct restore: " + rerr.Error()}
	}
	if mode == "new" && (len(payload.BridgeMap) > 0 || payload.NetLinkDown != nil) {
		applyLXCNetRemap(targetVMID, manifest.LXC.Config, payload.BridgeMap, payload.NetLinkDown)
	}

	verify := payload.Verify == nil || *payload.Verify
	if verify {
		progress(90, "verifying LXC rootfs bit-for-bit before booting", bytesDone)
		if verr := r.verifyLXCRootfs(ctx, targetVMID, tmpPath, mode == "new" && hostname != ""); verr != nil {
			return nil, &CodeError{Code: "E_RESTORE_VERIFY", Message: "LXC bit-for-bit verification failed: " + verr.Error()}
		}
		r.Log.Info("LXC rootfs bit-for-bit verification OK", "vmid", targetVMID)
	}

	shouldStart := mode == "in_place" || manifest.LXC.Config["onboot"] == "1" || (payload.TargetVMID > 0 && mode == "new")
	if payload.StartAfterRestore != nil {
		shouldStart = *payload.StartAfterRestore
	}
	if shouldStart {
		progress(95, "pct start "+strconv.Itoa(targetVMID), bytesDone)
		if _, serr := runProbe(300, "pct", "start", strconv.Itoa(targetVMID)); serr != nil {
			r.Log.Warn("pct start failed; the CT remains stopped", "vmid", targetVMID, "error", serr.Error())
		}
	}

	bytesTotal := int64(0)
	for _, s := range manifest.Streams {
		bytesTotal += s.Bytes
	}
	progress(100, "contenedor restaurado", bytesDone)
	return json.Marshal(map[string]any{
		"vmid":            targetVMID,
		"mode":            mode,
		"segments":        totalStreams,
		"bytes":           bytesTotal,
		"manifest_id":     manifest.ManifestID,
		"manifest_sha256": manifest.Tooling.ManifestSHA256,
		"verified":        verify,
		"duration_ms":     time.Since(start).Milliseconds(),
	})
}

// verifyLXCRootfs monta temporalmente el CT recién restaurado con `pct mount`
// (antes de arrancarlo) y compara cada archivo regular y symlink del tar.zst
// contra lo escrito en el rootfs del contenedor.
func (r *VMRunner) verifyLXCRootfs(ctx context.Context, vmid int, dumpPath string, hostnameChanged bool) error {
	out, err := runProbe(60, "pct", "mount", strconv.Itoa(vmid))
	if err != nil {
		return fmt.Errorf("pct mount %d: %w", vmid, err)
	}
	defer func() {
		_, _ = runProbe(60, "pct", "unmount", strconv.Itoa(vmid))
	}()
	// Salida típica: "mounted CT 100 in '/var/lib/lxc/100/rootfs'"
	mountDir := ""
	if i := strings.IndexByte(out, '\''); i >= 0 {
		rest := out[i+1:]
		if j := strings.IndexByte(rest, '\''); j > 0 {
			mountDir = rest[:j]
		}
	}
	if mountDir == "" {
		mountDir = fmt.Sprintf("/var/lib/lxc/%d/rootfs", vmid)
	}

	f, err := os.Open(dumpPath)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	buf := make([]byte, 256<<10)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read dump tar: %w", err)
		}
		clean := strings.TrimPrefix(filepath.ToSlash(hdr.Name), "./")
		clean = strings.TrimPrefix(clean, "/")
		if clean == "" || clean == "." {
			continue
		}
		if strings.HasPrefix(clean, "etc/vzdump/") {
			continue
		}
		if hostnameChanged && (clean == "etc/hostname" || clean == "etc/hosts") {
			continue
		}
		target := filepath.Join(mountDir, filepath.FromSlash(clean))
		switch hdr.Typeflag {
		case tar.TypeReg, tar.TypeRegA:
			hTar := sha256.New()
			if _, cerr := io.CopyBuffer(hTar, tr, buf); cerr != nil {
				return fmt.Errorf("hash tar %s: %w", clean, cerr)
			}
			tf, oerr := os.Open(target)
			if oerr != nil {
				return fmt.Errorf("file missing in rootfs %s: %w", clean, oerr)
			}
			fi, serr := tf.Stat()
			if serr != nil || fi.Size() != hdr.Size {
				_ = tf.Close()
				return fmt.Errorf("size mismatch in rootfs %s", clean)
			}
			integrity.DropFileCache(tf, 0, fi.Size())
			hDisk := sha256.New()
			_, derr := io.CopyBuffer(hDisk, tf, buf)
			_ = tf.Close()
			if derr != nil {
				return fmt.Errorf("leer rootfs %s: %w", clean, derr)
			}
			if !bytes.Equal(hTar.Sum(nil), hDisk.Sum(nil)) {
				return fmt.Errorf("SHA-256 no coincide en rootfs %s", clean)
			}
		case tar.TypeSymlink:
			got, lerr := os.Readlink(target)
			if lerr != nil || got != hdr.Linkname {
				return fmt.Errorf("symlink distinto en rootfs %s", clean)
			}
		}
	}
	return nil
}

// zstdMagic es la firma de un frame zstd (0xFD2FB528 little-endian).
var zstdMagic = []byte{0x28, 0xB5, 0x2F, 0xFD}

// normalizeLXCDump garantiza que el dump descargado contenga una sola capa
// de zstd sobre el tar. Los backups de los agentes 0.16.33–0.16.38 llegaron
// doble-comprimidos (el archivo de staging ya era zstd y la subida lo volvió
// a comprimir) y `pct restore` solo descomprime una: si tras descomprimir la
// primera capa aparece otro frame zstd, re-escribe el dump con una sola capa
// (coste temporal en disco solo para esa ventana de versiones) y devuelve su
// ruta; si ya es correcto, devuelve la ruta tal cual.
func normalizeLXCDump(tmpPath string) (string, error) {
	f, err := os.Open(tmpPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, len(zstdMagic))
	if _, err := io.ReadFull(f, head); err != nil {
		return "", fmt.Errorf("empty or truncated dump: %w", err)
	}
	if !bytes.Equal(head, zstdMagic) {
		return "", fmt.Errorf("the dump is not a zstd file")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	zr, err := zstd.NewReader(f)
	if err != nil {
		return "", err
	}
	defer zr.Close()
	inner := make([]byte, len(zstdMagic))
	if _, err := io.ReadFull(zr, inner); err != nil {
		return "", fmt.Errorf("read the dump: %w", err)
	}
	if !bytes.Equal(inner, zstdMagic) {
		return tmpPath, nil // una sola capa: correcto
	}
	// Doble comprimido (legado): descomprime la capa extra a un fichero nuevo.
	normPath := strings.TrimSuffix(tmpPath, ".tar.zst") + ".norm.tar.zst"
	src, err := os.Open(tmpPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()
	zr2, err := zstd.NewReader(src)
	if err != nil {
		return "", err
	}
	defer zr2.Close()
	out, err := os.Create(normPath)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, zr2); err != nil {
		_ = out.Close()
		_ = os.Remove(normPath)
		return "", fmt.Errorf("rewrite the dump as a single layer: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(normPath)
		return "", err
	}
	return normPath, nil
}

// lxcRootfsStorage extrae el storage del rootfs original
// ("local-lvm:subvol-100-disk-0,size=8G" → "local-lvm").
func lxcRootfsStorage(cfg map[string]string) string {
	v := strings.Split(cfg["rootfs"], ",")[0]
	if i := strings.Index(v, ":"); i > 0 {
		return v[:i]
	}
	return ""
}

// applyLXCNetRemap reescribe los bridges y/o link_down de las interfaces netN
// de un contenedor LXC recién restaurado vía `pct set`.
func applyLXCNetRemap(vmid int, cfg map[string]string, bridgeMap map[string]string, linkDown *bool) {
	if len(bridgeMap) == 0 && linkDown == nil {
		return
	}
	for k, v := range cfg {
		if !strings.HasPrefix(k, "net") {
			continue
		}
		remapped := remapNetSpec(v, bridgeMap, linkDown)
		if remapped != "" && remapped != v {
			_, _ = runProbe(30, "pct", "set", strconv.Itoa(vmid), "-"+k, remapped)
		}
	}
}

// firstLines recorta un error a las primeras n líneas (para mensajes de API).
func firstLines(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		lines = lines[:n]
	}
	out := strings.TrimSpace(strings.Join(lines, " "))
	if len(out) > 400 {
		out = out[:400]
	}
	return out
}
