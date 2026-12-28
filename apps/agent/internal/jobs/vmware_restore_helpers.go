// Piezas del restore VMware que necesitan el lector de blobs del destino:
// generación de VMDK temporal (streamOptimized, writer de govmomi) con
// verificación SHA-256 por blob al vuelo, y verificación post-restore.
package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/vmware/govmomi/vmdk"
)

// generateDiskVMDK genera el VMDK streamOptimized temporal del disco
// diskIndex desde los blobs del destino (verificando el SHA-256 de cada
// blob al vuelo). Si el fichero ya existe (reanudación por disco), se
// reutiliza sin regenerar.
func (r *VMwareRunner) generateDiskVMDK(ctx context.Context, dest uploadDest,
	manifest *pkgimg.Manifest, diskIndex int, capacity int64, tmpPath string,
	progress func(percent int, msg string, bytesDone int64)) error {

	if fi, err := os.Stat(tmpPath); err == nil && fi.Size() > 0 {
		// VMDK de un intento anterior: la reanudación por disco lo reutiliza.
		r.Log.Info("reutilizando VMDK temporal de un intento anterior", "disk", diskIndex, "path", tmpPath)
		return nil
	}
	_ = os.Remove(tmpPath)
	tmpPart := tmpPath + ".part"
	defer func() { _ = os.Remove(tmpPart) }()

	// El writer de govmomi crea su propio fichero (fiable y validado).
	w, err := vmdk.NewStreamOptimizedWriter(tmpPart, capacity)
	if err != nil {
		return toCodeError(err)
	}
	src, err := newDiskBlobReader(ctx, dest, manifest, diskIndex,
		func(read int64) {
			progress(0, fmt.Sprintf("disco %d: %s del destino leídos y verificados", diskIndex, humanBytes(read)), read)
		})
	if err != nil {
		w.Abort()
		return err
	}
	if err := w.Write(src); err != nil {
		w.Abort()
		return toCodeError(err)
	}
	if err := w.Close(); err != nil {
		w.Abort()
		return toCodeError(err)
	}
	// Renombrado atómico: el VMDK completo ya no es .part.
	if err := os.Rename(tmpPart, tmpPath); err != nil {
		return &CodeError{Code: "E_RESTORE", Message: "renombrar temporal: " + err.Error()}
	}
	return nil
}

// diskBlobReader sirve la imagen RAW completa de un disco del manifiesto
// iterando TODOS sus streams ordenados por offset: los Zero producen ceros
// y los no nulos se descargan del destino verificando su SHA-256 al vuelo.
type diskBlobReader struct {
	ctx     context.Context
	dest    uploadDest
	disk    int
	streams []pkgimg.Stream
	pos     int
	cur     io.ReadCloser
	h       *sha256wrapper
	curSHA  string
	curBlob string
	curLen  int64
	off     int64 // bytes consumidos del stream actual
	readAll int64
	onRead  func(read int64)
	// Ritmo de los avisos de progreso: por chunk se inunda el log de
	// eventos del job (un evento por MiB en un restore largo). Solo se
	// reporta cada 2 segundos o cada 64 MiB desde el último aviso.
	lastNotify     time.Time
	lastNotifyKeep int64
}

// sha256wrapper oculta el tipo concreto del hasher (el tipo concreto de
// sha256.New no está exportado).
type sha256wrapper struct {
	inner interface {
		Write(p []byte) (int, error)
		Sum(b []byte) []byte
	}
}

func (w *sha256wrapper) Write(p []byte) (int, error) { return w.inner.Write(p) }
func (w *sha256wrapper) Sum() []byte                 { return w.inner.Sum(nil) }

// notify invoca onRead con un ritmo acotado (ver diskBlobReader). El último
// aviso del disco no se garantiza: el caller avanza el porcentaje por disco,
// no por bytes.
func (d *diskBlobReader) notify() {
	if d.onRead == nil {
		return
	}
	now := time.Now()
	if !d.lastNotify.IsZero() && now.Sub(d.lastNotify) < 2*time.Second &&
		d.readAll-d.lastNotifyKeep < 64<<20 {
		return
	}
	d.lastNotify = now
	d.lastNotifyKeep = d.readAll
	d.onRead(d.readAll)
}

func newDiskBlobReader(ctx context.Context, dest uploadDest, m *pkgimg.Manifest,
	diskIndex int, onRead func(int64)) (*diskBlobReader, error) {

	var total int64
	for i := range m.Disks {
		if m.Disks[i].Index == diskIndex {
			total = m.Disks[i].TotalBytes
		}
	}
	var streams []pkgimg.Stream
	var covered int64
	for _, s := range m.Streams {
		if s.Disk == diskIndex {
			streams = append(streams, s)
			covered += s.Bytes
		}
	}
	if total > 0 && covered != total {
		return nil, &CodeError{Code: "E_VMWARE_VERIFY",
			Message: fmt.Sprintf("disco %d: cobertura de streams %d ≠ %d", diskIndex, covered, total)}
	}
	sort.Slice(streams, func(i, j int) bool { return streams[i].Offset < streams[j].Offset })
	if len(streams) == 0 {
		return nil, &CodeError{Code: "E_VMWARE_VERIFY", Message: fmt.Sprintf("disco %d sin streams", diskIndex)}
	}
	return &diskBlobReader{ctx: ctx, dest: dest, disk: diskIndex, streams: streams, onRead: onRead}, nil
}

// Read entrega los bytes del disco raw en orden, sirviendo ceros por los
// streams Zero y verificando el SHA-256 de cada blob al cerrarlo.
func (d *diskBlobReader) Read(p []byte) (int, error) {
	for {
		if d.pos >= len(d.streams) {
			return 0, io.EOF
		}
		s := d.streams[d.pos]
		if s.Zero {
			// Hueco a cero: servido directamente del buffer p.
			n := len(p)
			if int64(n) > s.Bytes-d.off {
				n = int(s.Bytes - d.off)
			}
			if n == 0 {
				d.pos++
				d.off = 0
				continue
			}
			for i := 0; i < n; i++ {
				p[i] = 0
			}
			d.off += int64(n)
			d.readAll += int64(n)
			if d.onRead != nil {
				d.notify()
			}
			if d.off >= s.Bytes {
				d.pos++
				d.off = 0
			}
			return n, nil
		}
		if d.cur == nil {
			// Abrir el blob y preparar el hasher del stream.
			obj, err := d.dest.openObject(d.ctx, s.Blob)
			if err != nil {
				return 0, &CodeError{Code: "E_RESTORE", Message: fmt.Sprintf("blob %s: %v", s.Blob, err)}
			}
			d.cur = obj
			d.h = &sha256wrapper{inner: sha256.New()}
			d.curSHA = s.SHA256
			d.curBlob = s.Blob
			d.curLen = s.Bytes
			d.off = 0
		}
		n, err := d.cur.Read(p)
		if n > 0 {
			d.h.Write(p[:n])
			d.off += int64(n)
			d.readAll += int64(n)
			if d.onRead != nil {
				d.notify()
			}
			return n, nil
		}
		if err == io.EOF {
			// Blob consumido: verificar el SHA-256 ANTES de continuar.
			got := hex.EncodeToString(d.h.Sum())
			d.closeCurrent()
			if !strings.EqualFold(got, d.curSHA) {
				return 0, &CodeError{Code: "E_VMWARE_VERIFY",
					Message: fmt.Sprintf("blob %s: SHA-256 %s ≠ %s (blob corrupto o truncado)", d.curBlob, got, d.curSHA)}
			}
			if d.off < d.curLen {
				return 0, &CodeError{Code: "E_RESTORE",
					Message: fmt.Sprintf("blob %s: %d bytes leídos de %d", d.curBlob, d.off, d.curLen)}
			}
			d.pos++
			d.off = 0
			continue
		}
		if err != nil {
			return 0, &CodeError{Code: "E_RESTORE", Message: fmt.Sprintf("leer blob: %v", err)}
		}
		return 0, nil
	}
}

func (d *diskBlobReader) closeCurrent() {
	if d.cur != nil {
		_ = d.cur.Close()
		d.cur = nil
	}
}

// verifyRestoredDisk relee el disco restaurado desde ESXi y compara su
// SHA-256 lineal con el del manifiesto (opcional, duplica el RTO). Con
// expectedFile no vacío el disco se localiza por su fichero (restore
// in_place: las device keys y controladoras del destino pueden diferir del
// manifiesto); si no, se empareja por controladora/unidad del manifiesto
// (restore new, que recrea la topología original).
func (r *VMwareRunner) verifyRestoredDisk(ctx context.Context, c *vmware.Client, moref string,
	manifest *pkgimg.Manifest, diskIndex int, expectedFile string) error {

	if diskIndex < 0 || diskIndex >= len(manifest.Disks) {
		return fmt.Errorf("disco %d fuera del manifiesto", diskIndex)
	}
	vm, err := c.GetVM(ctx, moref)
	if err != nil {
		return err
	}
	if len(vm.Disks) == 0 {
		return fmt.Errorf("la VM restaurada no tiene discos")
	}
	meta := vmwareMetaForImageDisk(manifest.VMware, diskIndex)
	if meta == nil {
		return fmt.Errorf("el manifiesto no describe el disco de imagen %d", diskIndex)
	}
	var restored *contracts.VMwareDiskMeta
	if expectedFile != "" {
		for i := range vm.Disks {
			if strings.EqualFold(vm.Disks[i].FileName, expectedFile) {
				restored = &vm.Disks[i]
				break
			}
		}
		if restored == nil {
			return fmt.Errorf("el disco restaurado %q no aparece en la VM", expectedFile)
		}
	} else {
		for i := range vm.Disks {
			if vm.Disks[i].ControllerKey == meta.ControllerKey && vm.Disks[i].UnitNumber == meta.UnitNumber {
				restored = &vm.Disks[i]
				break
			}
		}
		if restored == nil {
			return fmt.Errorf("el disco restaurado (controladora %d, unidad %d) no aparece en la VM",
				meta.ControllerKey, meta.UnitNumber)
		}
	}
	if restored.CapacityBytes != meta.CapacityBytes {
		return fmt.Errorf("el disco restaurado tiene %d bytes; el manifiesto declara %d",
			restored.CapacityBytes, meta.CapacityBytes)
	}
	if manifest.Disks[diskIndex].SHA256 == "" {
		return nil // sin hash lineal en el manifiesto: nada que verificar
	}
	e, err := c.ExportVM(ctx, moref)
	if err != nil {
		return err
	}
	defer e.CloseOK(ctx)
	dev := e.DeviceForDisk(*restored, vm.Disks)
	if dev == nil {
		return fmt.Errorf("el lease NFC no incluye el disco restaurado")
	}
	rdr, _, err := e.Open(ctx, dev)
	if err != nil {
		return err
	}
	if c, ok := rdr.(io.Closer); ok {
		defer c.Close()
	}
	h := sha256.New()
	if _, err := io.Copy(h, rdr); err != nil {
		return fmt.Errorf("releer el disco restaurado: %v", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, manifest.Disks[diskIndex].SHA256) {
		return fmt.Errorf("el disco restaurado NO coincide con el manifiesto (sha %s ≠ %s)",
			got, manifest.Disks[diskIndex].SHA256)
	}
	return nil
}

// vmwareMetaForImageDisk traduce el índice de un disco de IMAGEN (solo los
// respaldables, en orden) al disco de la topología VMware del manifiesto
// (que incluye también los no soportados).
func vmwareMetaForImageDisk(meta *pkgimg.VMwareVMInfo, imageDiskIndex int) *pkgimg.VMwareDisk {
	if meta == nil || imageDiskIndex < 0 {
		return nil
	}
	idx := 0
	for i := range meta.Disks {
		if !meta.Disks[i].Supported {
			continue
		}
		if idx == imageDiskIndex {
			return &meta.Disks[i]
		}
		idx++
	}
	return nil
}

// checkIncrementalChain valida que el punto a restaurar tiene la cadena
// completa de referencias (fase 8; con fulls puros siempre pasa): recorre
// parent_manifest_key hasta la base, verificando que cada eslabón existe y
// es válido en el destino. Sin ciclo ni profundidad infinita.
func (r *VMwareRunner) checkIncrementalChain(ctx context.Context, dest uploadDest, m *pkgimg.Manifest) error {
	if m.BackupType != pkgimg.BackupTypeIncremental {
		return nil
	}
	seen := map[string]bool{m.ManifestID: true}
	current := m
	depth := 0
	for current.BackupType == pkgimg.BackupTypeIncremental && current.Chain != nil {
		depth++
		if depth > 64 {
			return &CodeError{Code: "E_VMWARE_CBT", Message: "cadena incremental con más de 64 niveles (cadena corrupta)"}
		}
		parentKey := current.Chain.ParentManifestKey
		if parentKey == "" {
			return &CodeError{Code: "E_VMWARE_CBT", Message: "incremental sin parent_manifest_key"}
		}
		if seen[parentKey] {
			return &CodeError{Code: "E_VMWARE_CBT", Message: "cadena incremental con ciclo"}
		}
		mb, err := dest.getManifest(ctx, parentKey)
		if err != nil {
			return &CodeError{Code: "E_VMWARE_CBT",
				Message: fmt.Sprintf("el padre de la cadena (%s) no está disponible: %v", parentKey, err)}
		}
		parent, perr := pkgimg.UnManifestForRestore(mb)
		if perr != nil {
			return &CodeError{Code: "E_VMWARE_CBT",
				Message: fmt.Sprintf("el padre de la cadena (%s) es inválido: %v", parentKey, perr)}
		}
		if seen[parent.ManifestID] {
			return &CodeError{Code: "E_VMWARE_CBT", Message: "cadena incremental con ciclo por manifest_id"}
		}
		seen[parent.ManifestID] = true
		current = parent
	}
	return nil
}

func minIntRestore(a, b int) int {
	if a < b {
		return a
	}
	return b
}
