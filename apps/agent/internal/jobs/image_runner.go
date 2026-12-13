// Captura de imagen completa del equipo (bare-metal) para BACKUP_IMAGE.
//
// Flujo: enumera los discos fijos y sube cada segmento DIRECTAMENTE al
// bucket del destino (minio-go) sin staging en disco — el espacio local que
// usa es el journal/manifest, no los datos. Los objetos se nombran con el
// SHA-256 del segmento, lo que da reanudación incremental y salto de
// segmentos enteramente a cero.
package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/inventory"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
	"github.com/juansoler/bdr/packages/version"
)

// imageSegmentSize es el tamaño de segmento para capturas de disco. Es
// variable para que los tests puedan encogerlo. En producción vale 16 MiB:
// Hetzner Object Storage rechaza con 400 InvalidRequest los PUT directos
// grandes (64 MiB falla al instante) aunque acepte partes multipart de
// 16 MiB; con segmentos de 16 MiB cada segmento va en un único PUT.
var imageSegmentSize = int64(16 << 20)

// captureRunSize es el tamaño de run dentro de un segmento disperso: los
// trozos no nulos se suben con este tamaño en lugar de arrastrar el
// segmento entero. Así un solo byte no nulo en un espacio libre
// fragmentado cuesta 4 MiB subidos en vez de 64 MiB.
var captureRunSize = int64(4 << 20) // 64 MiB

// maxUnreadableTail es la tolerancia de cola ilegible en capturas de
// disco: solo se recorta la imagen si el primer offset ilegible está
// dentro de los últimos 16 MiB del disco (redondeo del tamaño reportado
// por Windows). Cualquier fallo antes (sombras VSS invalidadas, discos
// que desaparecen) aborta la captura en vez de sellar una imagen
// truncada como completa.
const maxUnreadableTail = 16 << 20

// ImageRunner captura imágenes completas de disco (equipos físicos).
type ImageRunner struct {
	DataDir     string
	Log         *logging.Logger
	KopiaBinary string
	KopiaConfig string // modo heredado; vacío = conexión del agente
	// AgentID es la identidad del agente; se sella en el manifiesto
	// (agent_id). Sin él Validate rechaza la captura: la ISO de rescate
	// exige manifest_id, run_id y agent_id.
	AgentID string
}

// NewImageRunner crea el runner de imágenes.
func NewImageRunner(dataDir string, log *logging.Logger, kopiaBinary, kopiaConfig string) *ImageRunner {
	return &ImageRunner{DataDir: dataDir, Log: log, KopiaBinary: kopiaBinary, KopiaConfig: kopiaConfig}
}

// Capture ejecuta el job de imagen sobre los discos físicos del equipo.
// Los objetos se agrupan en el destino como
// backup/<plan>/<fecha>/image/<segmentos y manifiesto>.
func (r *ImageRunner) Capture(ctx context.Context, creds *contracts.RepositoryCredentials,
	payload contracts.ImageJobPayload, progress func(percent int, msg string, bytesDone int64)) (res json.RawMessage, err error) {

	machine := sanitizeMachine(payload.PlanName)
	if machine == "" {
		machine = sanitizeMachine(payload.PlanID)
	}
	if machine == "" {
		machine = "unnamed"
	}
	date := time.Now().UTC().Format(dateFormat)
	dest, err := newUploadDestWithResume(ctx, creds, "image", machine, date, payload.ResumePrefix, payload.RetentionDays)
	if err != nil {
		return nil, err
	}
	defer func() { attachCleanupPrefix(err, dest) }()
	if objs, existingBytes := dest.ExistingStats(); objs > 0 {
		progress(0, fmt.Sprintf("resuming in %s (%d objects, %s already in target)", dest.Prefix(), objs, humanBytes(existingBytes)), 0)
	}

	start := time.Now()
	CleanupOrphanVSSShadows(r.DataDir, r.Log)
	disks, err := r.enumerateDisks()
	if err != nil {
		return nil, &CodeError{Code: "E_IMAGE_ENUM", Message: err.Error()}
	}
	if len(disks) == 0 {
		return nil, &CodeError{Code: "E_IMAGE_ENUM", Message: "no fixed disks to capture"}
	}
	disks, err = filterImageDisks(disks, payload.Disks)
	if err != nil {
		return nil, err
	}

	hostMeta, secMeta := hostIdentityAndSecurity(ctx, disks)
	manifest := &pkgimg.Manifest{
		SchemaVersion:            1,
		ManifestID:               fmt.Sprintf("img-%s-%d", payload.PlanID, start.UnixMilli()),
		RunID:                    payload.PlanID,
		AgentID:                  r.AgentID,
		Host:                     hostMeta,
		Kind:                     "image",
		ImageMode:                pkgimg.ModeRawDisk,
		Consistency:              "crash_consistent",
		CapturedAt:               start.UTC().Format(time.RFC3339),
		Security:                 secMeta,
		Excludes:                 append([]string(nil), payload.Excludes...),
		UnallocatedBytesCaptured: true,
		Tooling:                  pkgimg.Tooling{AgentVersion: version.Version},
		RestoreHints:             pkgimg.RestoreHints{ExpectedFirmware: secMeta.BootMode, SystemDisk: disks[0].Index},
	}

	result := contracts.ImageJobResult{Disks: []contracts.ImageDiskResult{}}
	var totalAll int64
	for _, d := range disks {
		totalAll += d.TotalBytes
	}
	bytesDone := int64(0)
	prog := func(done, total int64, msg string) {
		if total <= 0 {
			total = totalAll
		}
		pct := 0
		if total > 0 {
			pct = int((done * 90) / total)
			if pct > 90 {
				pct = 90
			}
		}
		progress(pct, msg, done)
	}
	for i := range disks {
		if err := ctx.Err(); err != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		basePct := (i * 90) / len(disks)
		if totalAll > 0 {
			basePct = int((bytesDone * 90) / totalAll)
		}
		progress(basePct, fmt.Sprintf("capturing disk %d (%s) of %d", disks[i].Index, disks[i].DevicePath, len(disks)), bytesDone)

		capHandle, oerr := openDiskCaptureSource(ctx, r.DataDir, &disks[i], payload.Excludes, r.Log, func(msg string) {
			progress(basePct, msg, bytesDone)
		})
		if oerr != nil {
			return nil, oerr
		}
		if capHandle.Mode == pkgimg.ModeVSSVolumes {
			manifest.ImageMode = pkgimg.ModeVSSVolumes
			manifest.Consistency = capHandle.Consistency
			manifest.UnallocatedBytesCaptured = capHandle.UnallocatedCaptured
		}
		d := disks[i]
		stats, cerr := captureSource(ctx, dest, capHandle.Reader, d, manifest, prog, &bytesDone)
		_ = capHandle.Close()
		if cerr != nil {
			return nil, cerr
		}
		result.Disks = append(result.Disks, contracts.ImageDiskResult{
			Index: d.Index, Device: d.DevicePath, Table: d.Table,
			TotalBytes: stats.BytesRead, Segments: stats.Streams, SHA256: stats.DiskSHA256,
		})
		result.BytesTotal += stats.BytesRead
		result.BytesUploaded += stats.BytesUploaded
		result.BytesReused += stats.BytesReused
		result.ExcludedBytes += capHandle.ExcludedBytes
	}

	out, err := finishCapture(ctx, dest, manifest, "image", progress, result.BytesTotal)
	if err != nil {
		return nil, err
	}
	result.ManifestID = manifest.ManifestID
	result.ManifestKey = out.manifestKey
	result.ManifestSHA256 = manifest.Tooling.ManifestSHA256
	result.ImageMode = string(manifest.ImageMode)
	result.DurationMS = time.Since(start).Milliseconds()
	return json.Marshal(result)
}

// filterImageDisks aplica el filtro de índices del payload de imagen
// (vacío = todos los discos). No muta el slice de entrada. Falla con
// E_VALIDATION si ningún índice pedido coincide con un disco real.
func filterImageDisks(disks []pkgimg.Disk, want []int) ([]pkgimg.Disk, error) {
	if len(want) == 0 {
		return disks, nil
	}
	filtered := make([]pkgimg.Disk, 0, len(disks))
	for _, d := range disks {
		for _, w := range want {
			if d.Index == w {
				filtered = append(filtered, d)
				break
			}
		}
	}
	if len(filtered) == 0 {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "the disk filter does not match any disk"}
	}
	return filtered, nil
}

// captureStats resume la captura de un disco.
type captureStats struct {
	// Streams es el número de streams añadidos al manifiesto (incluye los
	// streams Zero, que no se suben).
	Streams int
	// BytesRead son los bytes leídos del origen: siempre el tamaño virtual
	// completo del disco.
	BytesRead int64
	// BytesUploaded son los bytes transferidos al destino en esta ejecución
	// (solo blobs nuevos): los huecos a cero no se suben y los runs dispersos
	// se suben a su tamaño real.
	BytesUploaded int64
	// BytesReused son los bytes ya existentes en el destino reutilizados sin
	// volver a subirlos durante una reanudación.
	BytesReused int64
	// DiskSHA256 es el hash SHA-256 lineal completo del disco capturado.
	DiskSHA256 string
}

// captureSource captura un origen de disco (dispositivo físico o volumen
// NBD) en segmentos subidos al destino. Reutilizable por imagen y VMs.
// Añade el disco al manifiesto.
//
// Segmentación híbrida para minimizar lo subido sin fragmentar las zonas
// densas: cada segmento se escanea en runs de captureRunSize; si es todo
// ceros no se sube nada (stream Zero); si la mitad o más del segmento
// contiene datos se sube entero (una sola petición, como siempre); si está
// disperso se suben solo los runs no nulos y los runs nulos contiguos se
// coalescen en streams Zero. Cada byte del disco queda cubierto por
// exactamente un stream (cero o blob), de modo que el restore es
// byte-exacto aunque el volumen destino contenga datos viejos.
func captureSource(ctx context.Context, dest uploadDest, src io.ReaderAt, disk pkgimg.Disk,
	manifest *pkgimg.Manifest,
	progress func(done, total int64, msg string), bytesDone *int64) (captureStats, error) {

	diskPos := len(manifest.Disks)
	manifest.Disks = append(manifest.Disks, disk)
	total := disk.TotalBytes
	idx := disk.Index
	buf := make([]byte, imageSegmentSize)
	var stats captureStats
	diskHasher := sha256.New()
	for seg := 0; ; seg++ {
		if err := ctx.Err(); err != nil {
			return stats, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		offset := int64(seg) * imageSegmentSize
		if offset >= total {
			break
		}
		n, rerr := src.ReadAt(buf, offset)
		// Lectura de 0 bytes sin error con el disco pendiente: el
		// dispositivo NBD aún no expone el tamaño tras qemu-nbd --connect.
		// Se reintenta hasta ~10 s antes de fallar.
		if n == 0 && (rerr == nil || rerr == io.EOF) && offset < total {
			for retry := 0; retry < 20 && n == 0; retry++ {
				time.Sleep(500 * time.Millisecond)
				n, rerr = src.ReadAt(buf, offset)
			}
		}
		if n == 0 && rerr != nil && rerr != io.EOF {
			// Cola ilegible (discos con tamaño redondeado en Windows): solo
			// se tolera cuando el fallo está en el TRAMO FINAL del disco —
			// el tamaño reportado puede exceder el final real legible por
			// encima. Un error lejos del final (sombra VSS invalidada,
			// dispositivo caído) es un fallo real: abortar en vez de sellar
			// una imagen truncada como si fuera completa. Un fallo en el
			// primer segmento es un disco realmente ilegible.
			remaining := total - offset
			if seg > 0 && remaining <= maxUnreadableTail {
				disk.TotalBytes = offset
				progress(*bytesDone, 0, fmt.Sprintf(
					"warning: disk %d: unreadable tail from offset %d; trimmed to the readable end", idx, offset))
				break
			}
			return stats, &CodeError{Code: "E_IMAGE_CAPTURE",
				Message: fmt.Sprintf("disk %d seg %d: %v", idx, seg, rerr)}
		}
		if n == 0 && offset < total {
			return stats, &CodeError{Code: "E_IMAGE_CAPTURE",
				Message: fmt.Sprintf("disk %d seg %d: short read at offset %d of %d (device not ready?)", idx, seg, offset, total)}
		}
		chunk := buf[:n]
		diskHasher.Write(chunk)
		stats.BytesRead += int64(n)
		*bytesDone += int64(n)
		if err := emitSegmentStreams(ctx, dest, idx, seg, offset, chunk, time.Now().UTC(), manifest, &stats); err != nil {
			return stats, err
		}
		if stats.Streams == 1 || stats.Streams%20 == 0 || offset+int64(n) >= total || n < int(imageSegmentSize) {
			if stats.BytesReused > 0 {
				progress(*bytesDone, total, fmt.Sprintf("disk %d: segment %d (%s read, %s reused, %s uploaded)",
					idx, seg, humanBytes(stats.BytesRead), humanBytes(stats.BytesReused), humanBytes(stats.BytesUploaded)))
			} else {
				progress(*bytesDone, total, fmt.Sprintf("disk %d: segment %d (%s read, %s uploaded)",
					idx, seg, humanBytes(stats.BytesRead), humanBytes(stats.BytesUploaded)))
			}
		}
		if n < int(imageSegmentSize) {
			break
		}
	}
	stats.DiskSHA256 = hex.EncodeToString(diskHasher.Sum(nil))
	manifest.Disks[diskPos].TotalBytes = stats.BytesRead
	manifest.Disks[diskPos].SHA256 = stats.DiskSHA256
	return stats, nil
}

// emitSegmentStreams convierte el segmento leído en streams del manifiesto
// según su densidad de datos (ver captureSource).
func emitSegmentStreams(ctx context.Context, dest uploadDest, diskIdx, seg int, offset int64,
	chunk []byte, now time.Time, manifest *pkgimg.Manifest, stats *captureStats) error {

	base := fmt.Sprintf("disk%d-seg%04d", diskIdx, seg)
	segLen := int64(len(chunk))

	// Clasifica los runs del segmento.
	type run struct {
		off, size int64
		zero      bool
	}
	runSize := captureRunSize
	if runSize <= 0 || runSize > segLen {
		runSize = segLen
	}
	var runs []run
	var nonZeroBytes int64
	for ro := int64(0); ro < segLen; ro += runSize {
		size := segLen - ro
		if size > runSize {
			size = runSize
		}
		z := allZero(chunk[ro : ro+size])
		runs = append(runs, run{off: offset + ro, size: size, zero: z})
		if !z {
			nonZeroBytes += size
		}
	}

	switch {
	case nonZeroBytes == 0:
		// Segmento vacío: un único stream Zero; no se sube nada.
		manifest.Streams = append(manifest.Streams, pkgimg.Stream{
			Disk: diskIdx, Segment: seg, Name: base,
			Offset: offset, Bytes: segLen,
			State: pkgimg.SegmentCompleted, Zero: true,
		})
		stats.Streams++
		return nil
	case nonZeroBytes*2 >= segLen:
		// Denso: el segmento entero en una sola petición, como siempre.
		sum := sha256Hex(chunk)
		key, reused, err := dest.putSegment(ctx, dest.Prefix()+base+"-"+sum, chunk, now)
		if err != nil {
			return &CodeError{Code: "E_IMAGE_UPLOAD",
				Message: fmt.Sprintf("disk %d seg %d: %v", diskIdx, seg, err)}
		}
		manifest.Streams = append(manifest.Streams, pkgimg.Stream{
			Disk: diskIdx, Segment: seg, Name: base,
			Offset: offset, Bytes: segLen, SHA256: sum,
			State: pkgimg.SegmentCompleted, Blob: key,
		})
		stats.Streams++
		if reused {
			stats.BytesReused += segLen
		} else {
			stats.BytesUploaded += segLen
		}
		return nil
	}

	// Disperso: blob por run no nulo; los runs nulos contiguos se coalescen
	// en un único stream Zero cada vez.
	for i := 0; i < len(runs); {
		r := runs[i]
		if r.zero {
			end := r.off + r.size
			j := i
			for j+1 < len(runs) && runs[j+1].zero {
				j++
				end = runs[j].off + runs[j].size
			}
			manifest.Streams = append(manifest.Streams, pkgimg.Stream{
				Disk: diskIdx, Segment: seg,
				Name:   fmt.Sprintf("%s-zero%03d", base, i),
				Offset: r.off, Bytes: end - r.off,
				State: pkgimg.SegmentCompleted, Zero: true,
			})
			stats.Streams++
			i = j + 1
			continue
		}
		rel := r.off - offset
		data := chunk[rel : rel+r.size]
		sum := sha256Hex(data)
		name := fmt.Sprintf("%s-run%03d", base, i)
		key, reused, err := dest.putSegment(ctx, dest.Prefix()+name+"-"+sum, data, now)
		if err != nil {
			return &CodeError{Code: "E_IMAGE_UPLOAD",
				Message: fmt.Sprintf("disk %d seg %d run %d: %v", diskIdx, seg, i, err)}
		}
		manifest.Streams = append(manifest.Streams, pkgimg.Stream{
			Disk: diskIdx, Segment: seg, Name: name,
			Offset: r.off, Bytes: r.size, SHA256: sum,
			State: pkgimg.SegmentCompleted, Blob: key,
		})
		stats.Streams++
		if reused {
			stats.BytesReused += r.size
		} else {
			stats.BytesUploaded += r.size
		}
		i++
	}
	return nil
}

type captureResult struct {
	manifestKey string
	result      []byte
}

// hostIdentityAndSecurity describe el equipo físico que se está capturando
// (hostname, SO, arquitectura y modo de firmware UEFI/BIOS + Secure Boot + TPM)
// combinando el inventario del agente con la tabla de particiones detectada.
func hostIdentityAndSecurity(ctx context.Context, disks []pkgimg.Disk) (pkgimg.Host, pkgimg.Security) {
	host := pkgimg.Host{OSFamily: runtime.GOOS, Arch: runtime.GOARCH}
	sec := pkgimg.Security{BootMode: "uefi"}
	hasESP := false
	for _, d := range disks {
		for _, p := range d.Partitions {
			if p.Role == pkgimg.RoleESP && p.Size > 0 {
				hasESP = true
				break
			}
		}
	}
	if !hasESP && len(disks) > 0 && strings.EqualFold(disks[0].Table, "mbr") {
		sec.BootMode = "bios"
	}

	inv, err := inventory.Collect(ctx)
	if err != nil {
		return host, sec
	}
	if inv.Hostname != "" {
		host.Hostname = inv.Hostname
	}
	if inv.OSFamily != "" {
		host.OSFamily = inv.OSFamily
	}
	if inv.OSVersion != "" {
		host.OSVersion = inv.OSVersion
	}
	if inv.Arch != "" {
		host.Arch = inv.Arch
	}
	if inv.Firmware != nil {
		mode := strings.ToLower(strings.TrimSpace(inv.Firmware.Mode))
		if mode == "bios" || mode == "uefi" {
			sec.BootMode = mode
		}
		if inv.Firmware.SecureBoot != nil {
			sec.SecureBoot = *inv.Firmware.SecureBoot
		}
		if inv.Firmware.TPM != nil {
			sec.TPM = *inv.Firmware.TPM
		}
	}
	return host, sec
}

// guestOSFamily clasifica el ostype de qm config (win11, l26, other…) en la
// familia que espera el manifiesto. Los contenedores LXC son siempre Linux.
func guestOSFamily(ostype string) string {
	switch {
	case strings.HasPrefix(ostype, "w"):
		return "windows"
	case strings.HasPrefix(ostype, "l"), ostype == "":
		return "linux"
	}
	return "other"
}

// finishCapture sella el manifiesto (Tooling.ManifestSHA256), lo sube como objeto y serializa el resultado.
func finishCapture(ctx context.Context, dest uploadDest, manifest *pkgimg.Manifest,
	ns string, progress func(percent int, msg string, bytesDone int64), bytesDone int64) (captureResult, error) {

	// Valida antes de sellar: hasta 0.18.1 los runners no sellaban agent_id y
	// la ISO de rescate (UnManifest) rechazaba toda imagen. Un manifiesto
	// incompleto debe fallar aquí, en captura, no en el rescate.
	if err := manifest.Validate(); err != nil {
		return captureResult{}, &CodeError{Code: "E_IMAGE_MANIFEST", Message: "manifiesto de imagen incompleto: " + err.Error()}
	}
	mb, err := manifest.Seal()
	if err != nil {
		return captureResult{}, &CodeError{Code: "E_INTERNAL", Message: "manifiesto: " + err.Error()}
	}
	manifestKey := fmt.Sprintf("%smanifest-%s.json", dest.Prefix(), manifest.ManifestID)
	if err := dest.putRaw(ctx, manifestKey, mb, time.Now().UTC()); err != nil {
		return captureResult{}, &CodeError{Code: "E_IMAGE_UPLOAD", Message: "manifiesto: " + err.Error()}
	}
	progress(100, fmt.Sprintf("capture complete on the target (%s)", manifestKey), bytesDone)
	return captureResult{manifestKey: manifestKey, result: mb}, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// allZero indica si el buffer es enteramente cero.
func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<40:
		return fmt.Sprintf("%.1f TiB", float64(n)/(1<<40))
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	default:
		return fmt.Sprintf("%.0f MiB", float64(n)/(1<<20))
	}
}

// enumerateDisks lista los discos fijos con su tabla de particiones.
func (r *ImageRunner) enumerateDisks() ([]pkgimg.Disk, error) {
	switch runtime.GOOS {
	case "linux":
		return enumerateDisksLinux()
	case "windows":
		return enumerateDisksWindows()
	default:
		return nil, fmt.Errorf("image capture not supported on %s", runtime.GOOS)
	}
}

// runProbe ejecuta un comando de sondeo y devuelve su stdout como texto.
func runProbe(timeoutSeconds int, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeoutSeconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = probeSysProcAttr()
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s: %s", name, msg)
	}
	return stdout.String(), nil
}
