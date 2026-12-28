// Backup incremental VMware por CBT (fase 8).
//
// Modelo de datos (manifiesto v2): un incremental NO encadena blobs a nivel
// de lector — sus `streams` cubren el disco COMPLETO, igual que un full:
// los segmentos no modificados heredan el stream (y el blob) del padre y los
// modificados se re-capturan. Así `VerifyStructure` y la restauración de
// cualquier punto funcionan sin reconstruir la cadena, y `changed_ranges`
// documenta exactamente qué rangos son nuevos en este punto.
//
// La lectura del origen por NFC sigue siendo secuencial y completa (no hay
// VDDK): el ahorro del incremental está en lo que se SUBE al destino (solo
// rangos modificados) y en el espacio que ocupan los puntos, no en el
// tráfico ESXi→agente. Se documenta así para no prometer más de lo que hay.
package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// vmwareChangePlan es el plan CBT de un disco: los segmentos modificados
// (alineados a imageSegmentSize) y el ChangeId del que parten.
type vmwareChangePlan struct {
	DiskIndex int
	DeviceKey int32
	ChangeID  string
	Segments  []vmware.ChangedExtent
}

// loadParentManifest descarga, valida y verifica el manifiesto padre de una
// cadena incremental. La verdad del padre vive en el destino (no se duplica
// en el payload del job).
func loadParentManifest(ctx context.Context, dest uploadDest, key string) (*pkgimg.Manifest, error) {
	if key == "" {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: "el incremental exige parent_manifest_key (punto anterior de la cadena)"}
	}
	raw, err := dest.getManifest(ctx, key)
	if err != nil {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: fmt.Sprintf("no se pudo leer el manifiesto padre %s: %v", key, err)}
	}
	parent, err := pkgimg.UnManifestForRestore(raw)
	if err != nil {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: fmt.Sprintf("el manifiesto padre %s es inválido: %v", key, err)}
	}
	if parent.Provider != pkgimg.ProviderVMware || parent.Kind != "vm" {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: fmt.Sprintf("el manifiesto padre %s no es una captura VMware", key)}
	}
	if err := parent.VerifyStructure(); err != nil {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: fmt.Sprintf("el manifiesto padre %s no está íntegro: %v", key, err)}
	}
	switch parent.BackupType {
	case "", pkgimg.BackupTypeFull, pkgimg.BackupTypeIncremental:
	default:
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: fmt.Sprintf("el manifiesto padre %s declara backup_type inválido: %q", key, parent.BackupType)}
	}
	return parent, nil
}

// buildChangePlan consulta CBT para cada disco respaldable y devuelve los
// segmentos modificados alineados al motor de imagen. Falla con E_VMWARE_CBT
// si algún disco no puede hacerse incremental (el llamante degrada a full y
// lo declara, nunca sella un incremental incompleto).
func (r *VMwareRunner) buildChangePlan(ctx context.Context, c *vmware.Client,
	moref string, snap *vmware.SnapshotHandle, meta *pkgimg.VMwareVMInfo,
	disks []pkgimg.Disk, parent *pkgimg.Manifest) ([]vmwareChangePlan, error) {

	if parent.VMware == nil {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: "el manifiesto padre no tiene metadatos VMware"}
	}
	// Identidad: jamás se encadena un incremental a otra VM (VMDK reutilizado,
	// clon, otro vCenter con el mismo nombre).
	if meta.InstanceUUID != "" && parent.VMware.InstanceUUID != "" &&
		meta.InstanceUUID != parent.VMware.InstanceUUID {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: fmt.Sprintf("la VM ha cambiado de identidad desde el padre (%s ≠ %s): usa backup completo",
				meta.InstanceUUID, parent.VMware.InstanceUUID)}
	}
	if meta.InstanceUUID == "" && meta.BiosUUID != "" && parent.VMware.BiosUUID != "" &&
		meta.BiosUUID != parent.VMware.BiosUUID {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: "el bios_uuid de la VM no coincide con el del padre: usa backup completo"}
	}

	changeIDs := map[int32]string{}
	for _, c := range parent.VMware.ChangeIDs {
		if c.DeviceKey != 0 && c.ChangeID != "" {
			changeIDs[c.DeviceKey] = c.ChangeID
		}
	}
	if len(changeIDs) == 0 {
		return nil, &CodeError{Code: "E_VMWARE_CBT",
			Message: "el manifiesto padre no guarda ChangeIds de CBT: haz un backup completo con CBT habilitado antes del primer incremental"}
	}

	// Topología: la herencia de segmentos es por ÍNDICE de disco, así que el
	// orden de deviceKeys debe ser idéntico al del padre. Un disco añadido,
	// quitado o reordenado invalida la base y exige un full (nunca se hereda
	// el contenido de otro disco con el mismo tamaño).
	for i := range disks {
		deviceKey, _ := deviceKeyForDiskIndex(meta, i)
		parentKey, _ := deviceKeyForDiskIndex(parent.VMware, i)
		if deviceKey != parentKey {
			return nil, &CodeError{Code: "E_VMWARE_CBT",
				Message: fmt.Sprintf("la topología de discos cambió (disco %d: device_key %d ≠ %d en el padre): usa backup completo",
					i, deviceKey, parentKey)}
		}
	}

	plans := make([]vmwareChangePlan, 0, len(disks))
	for i := range disks {
		if err := ctx.Err(); err != nil {
			return nil, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		deviceKey, label := deviceKeyForDiskIndex(meta, i)
		chID := changeIDs[deviceKey]
		if chID == "" {
			return nil, &CodeError{Code: "E_VMWARE_CBT",
				Message: fmt.Sprintf("el disco %d (%s, device_key %d) no tiene ChangeId en el padre", i, label, deviceKey)}
		}
		// La topología de discos cambió (añadido/redimensionado): el padre no
		// sirve como base de los rangos de ese disco.
		if i >= len(parent.Disks) || parent.Disks[i].TotalBytes != disks[i].TotalBytes {
			return nil, &CodeError{Code: "E_VMWARE_CBT",
				Message: fmt.Sprintf("el disco %d cambió de tamaño respecto al padre: usa backup completo", i)}
		}
		extents, err := c.QueryChangedAreas(ctx, moref, snap.Ref(), deviceKey, chID, disks[i].TotalBytes)
		if err != nil {
			return nil, err
		}
		plans = append(plans, vmwareChangePlan{
			DiskIndex: i,
			DeviceKey: deviceKey,
			ChangeID:  chID,
			Segments:  vmware.AlignChangedSegments(extents, disks[i].TotalBytes, imageSegmentSize),
		})
	}
	return plans, nil
}

// captureVMDisksIncremental captura los discos heredando del padre los
// segmentos no modificados y subiendo solo los rangos CBT. Calcula además el
// SHA-256 lineal COMPLETO del disco (el flujo se lee entero): la verificación
// post-restore sigue siendo byte-exacta.
func (r *VMwareRunner) captureVMDisksIncremental(ctx context.Context, dest uploadDest,
	manifest *pkgimg.Manifest, parent *pkgimg.Manifest, plans []vmwareChangePlan,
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

	planByDisk := make(map[int]vmwareChangePlan, len(plans))
	for _, p := range plans {
		planByDisk[p.DiskIndex] = p
	}

	skeleton := manifest.Disks
	manifest.Disks = nil
	manifest.Streams = nil
	manifest.ChangedRanges = nil
	segment := imageSegmentSize
	if segment <= 0 {
		return result, &CodeError{Code: "E_INTERNAL", Message: "imageSegmentSize inválido para el incremental"}
	}
	buf := make([]byte, imageSegmentSize)

	for i := range skeleton {
		if err := ctx.Err(); err != nil {
			return result, &CodeError{Code: "E_CANCELED", Message: "job cancelado"}
		}
		plan, ok := planByDisk[i]
		if !ok {
			return result, &CodeError{Code: "E_VMWARE_CBT",
				Message: fmt.Sprintf("falta el plan CBT del disco %d", i)}
		}
		disk := skeleton[i]
		disk.Index = i
		deviceKey, label := deviceKeyForDiskIndex(manifest.VMware, i)
		progress(0, fmt.Sprintf("abriendo disco %d (%s) para incremental", i, label), bytesDone)
		src, _, err := open(i, deviceKey)
		if err != nil {
			return result, toCodeError(err)
		}
		closeSrc := func() {
			if c, ok := src.(io.Closer); ok {
				_ = c.Close()
			}
		}
		r.Log.Info("capturando disco VMware (incremental CBT)",
			"index", i, "device_key", deviceKey, "changed_ranges", len(plan.Segments))

		diskPos := len(manifest.Disks)
		manifest.Disks = append(manifest.Disks, disk)
		hasher := sha256.New()
		freshStart := len(manifest.Streams)
		var stats captureStats
		planIdx := 0

		for seg := 0; ; seg++ {
			offset := int64(seg) * segment
			if offset >= disk.TotalBytes {
				break
			}
			n := disk.TotalBytes - offset
			if n > segment {
				n = segment
			}
			// Avanza el cursor del plan hasta el rango que cubre (o precede a)
			// este segmento. Los rangos están ordenados y alineados.
			for planIdx < len(plan.Segments) &&
				plan.Segments[planIdx].Offset+plan.Segments[planIdx].Length <= offset {
				planIdx++
			}
			changed := false
			if planIdx < len(plan.Segments) {
				rg := plan.Segments[planIdx]
				changed = offset >= rg.Offset && offset < rg.Offset+rg.Length
			}
			if changed {
				if _, rerr := io.ReadFull(src, buf[:n]); rerr != nil {
					closeSrc()
					return result, &CodeError{Code: "E_VMWARE_DISK",
						Message: fmt.Sprintf("disco %d: leer segmento %d (%d bytes) del origen: %v", i, seg, n, rerr)}
				}
				hasher.Write(buf[:n])
				stats.BytesRead += n
				bytesDone += n
				if err := emitSegmentStreams(ctx, dest, i, seg, offset, buf[:n], time.Now().UTC(), manifest, &stats); err != nil {
					closeSrc()
					return result, err
				}
			} else {
				// Segmento heredado: se consume del flujo (NFC es secuencial) y
				// se hashea para el SHA-256 completo del disco, sin subirlo.
				written, cerr := io.CopyN(hasher, src, n)
				stats.BytesRead += written
				bytesDone += written
				if cerr != nil {
					closeSrc()
					return result, &CodeError{Code: "E_VMWARE_DISK",
						Message: fmt.Sprintf("disco %d: consumir segmento heredado %d: %v", i, seg, cerr)}
				}
			}
			if seg%8 == 0 || int64(n) < segment || offset+int64(n) >= disk.TotalBytes {
				prog(bytesDone, totalAll, fmt.Sprintf("disco %d: segmento %d (%s leídos, %s subidos)",
					i, seg, humanBytes(stats.BytesRead), humanBytes(stats.BytesUploaded)))
			}
		}
		closeSrc()

		// Fusiona: streams del padre fuera de los rangos modificados + streams
		// nuevos. La cobertura completa se verifica aquí (nunca se sella un
		// incremental con huecos).
		fresh := append([]pkgimg.Stream(nil), manifest.Streams[freshStart:]...)
		manifest.Streams = manifest.Streams[:freshStart]
		merged, merr := mergeDiskStreams(streamsForDisk(parent.Streams, i), fresh, plan.Segments, disk.TotalBytes)
		if merr != nil {
			return result, &CodeError{Code: "E_VMWARE_CBT",
				Message: fmt.Sprintf("disco %d: no se pudo fusionar la cadena incremental: %v", i, merr)}
		}
		manifest.Streams = append(manifest.Streams, merged...)
		for _, fs := range fresh {
			manifest.ChangedRanges = append(manifest.ChangedRanges, pkgimg.ChangedRange{
				DiskIndex: i, Offset: fs.Offset, Length: fs.Bytes, Blob: fs.Blob,
			})
		}

		stats.DiskSHA256 = hex.EncodeToString(hasher.Sum(nil))
		manifest.Disks[diskPos].TotalBytes = stats.BytesRead
		manifest.Disks[diskPos].SHA256 = stats.DiskSHA256
		result.Disks = append(result.Disks, contracts.ImageDiskResult{
			Index: i, Device: fmt.Sprintf("device-key-%d", deviceKey),
			TotalBytes: stats.BytesRead, Segments: len(merged), SHA256: stats.DiskSHA256,
		})
		result.BytesTotal += stats.BytesRead
		result.BytesUploaded += stats.BytesUploaded
		result.ChangedBytes += stats.BytesUploaded
	}
	result.DurationMS = time.Since(start).Milliseconds()
	return result, nil
}

// streamsForDisk devuelve los streams de un disco concreto (ordenados por
// offset). El manifiesto padre ya está verificado por VerifyStructure.
func streamsForDisk(all []pkgimg.Stream, disk int) []pkgimg.Stream {
	out := make([]pkgimg.Stream, 0, len(all))
	for _, s := range all {
		if s.Disk == disk {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Offset < out[j].Offset })
	return out
}

// mergeDiskStreams combina los streams heredados del padre (fuera de los
// rangos modificados) con los nuevos y verifica cobertura exacta del disco.
func mergeDiskStreams(parent, fresh []pkgimg.Stream, changed []vmware.ChangedExtent, total int64) ([]pkgimg.Stream, error) {
	overlaps := func(off, length int64) (overlap, contained bool) {
		end := off + length
		for _, r := range changed {
			rs, re := r.Offset, r.Offset+r.Length
			if off < re && rs < end {
				return true, off >= rs && end <= re
			}
		}
		return false, false
	}
	kept := make([]pkgimg.Stream, 0, len(parent)+len(fresh))
	for _, s := range parent {
		overlap, contained := overlaps(s.Offset, s.Bytes)
		if !overlap {
			kept = append(kept, s)
			continue
		}
		if !contained {
			return nil, fmt.Errorf("el stream %s del padre cruza la frontera de un rango modificado", s.Name)
		}
		// Cubierto por un rango nuevo: se sustituye.
	}
	kept = append(kept, fresh...)
	sort.Slice(kept, func(i, j int) bool { return kept[i].Offset < kept[j].Offset })
	var cursor int64
	for _, s := range kept {
		if s.Offset != cursor {
			return nil, fmt.Errorf("hueco o solapamiento en offset %d (esperaba %d)", s.Offset, cursor)
		}
		cursor += s.Bytes
	}
	if total > 0 && cursor != total {
		return nil, fmt.Errorf("cobertura %d ≠ total_bytes %d", cursor, total)
	}
	return kept, nil
}

// changeIDsForManifest traduce los ChangeIds del host (por deviceKey) a la
// lista del manifiesto (disk_index = índice del disco en vmware.disks, no en
// la lista de discos de imagen). Solo discos respaldables.
func changeIDsForManifest(meta *pkgimg.VMwareVMInfo, byDevice map[int32]string) []pkgimg.VMwareChangeID {
	if meta == nil || len(byDevice) == 0 {
		return nil
	}
	var out []pkgimg.VMwareChangeID
	for i := range meta.Disks {
		d := meta.Disks[i]
		if !d.Supported {
			continue
		}
		ch := byDevice[d.DeviceKey]
		if ch == "" {
			continue
		}
		out = append(out, pkgimg.VMwareChangeID{
			DiskIndex: i,
			DeviceKey: d.DeviceKey,
			ChangeID:  ch,
		})
	}
	return out
}

// parentManifestChain compone los metadatos de cadena del nuevo punto a partir
// del padre y del payload (que ya los validó como referencia).
func parentManifestChain(parent *pkgimg.Manifest, payload contracts.BackupVMwareJobPayload, parentKey string) *pkgimg.BackupChain {
	baseID := payload.BaseManifestID
	baseKey := payload.BaseManifestKey
	if baseID == "" {
		// El padre es el full base de la cadena.
		baseID = parent.ManifestID
		baseKey = parentKey
	}
	seq := 0
	if parent.BackupType == pkgimg.BackupTypeIncremental && parent.Chain != nil {
		seq = parent.Chain.Sequence
	}
	return &pkgimg.BackupChain{
		BaseManifestID:    baseID,
		BaseManifestKey:   baseKey,
		ParentManifestID:  parent.ManifestID,
		ParentManifestKey: parentKey,
		Sequence:          seq + 1,
	}
}
