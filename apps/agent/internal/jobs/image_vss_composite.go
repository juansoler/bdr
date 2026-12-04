package jobs

import (
	"fmt"
	"io"
	"path"
	"sort"
	"strings"

	pkgimg "github.com/juansoler/bdr/packages/image"
	"github.com/juansoler/bdr/packages/logging"
)

const rawSectorAlign = int64(4096)

// diskCaptureHandle encapsula el origen de lectura de un disco para captura de
// imagen (directo o compuesto con sombras VSS en Windows) y sus metadatos.
type diskCaptureHandle struct {
	Reader              io.ReaderAt
	Close               func() error
	Mode                pkgimg.ImageMode
	Consistency         string
	UnallocatedCaptured bool
	ExcludedBytes       int64
}

// clusterMask representa los clústeres de un volumen NTFS que deben preservarse
// (bit = 1) frente a los que deben emitirse como 0x00 (bit = 0: espacio libre
// no asignado, pagefile/hiberfil/swapfile y archivos de carpetas excluidas).
type clusterMask struct {
	bytesPerCluster int64
	totalClusters   int64
	allocated       []byte
	excludedBytes   int64
}

// newAllAllocatedMask crea una máscara donde inicialmente todos los clústeres
// están marcados como ocupados (fallback seguro si el bitmap del volumen no
// está disponible).
func newAllAllocatedMask(totalBytes, bytesPerCluster int64) *clusterMask {
	if bytesPerCluster <= 0 {
		bytesPerCluster = 4096
	}
	clusters := (totalBytes + bytesPerCluster - 1) / bytesPerCluster
	if clusters < 1 {
		clusters = 1
	}
	buf := make([]byte, (clusters+7)/8)
	for i := range buf {
		buf[i] = 0xFF
	}
	return &clusterMask{
		bytesPerCluster: bytesPerCluster,
		totalClusters:   clusters,
		allocated:       buf,
	}
}

// newClusterMaskFromBitmap construye la máscara a partir del buffer crudo de
// FSCTL_GET_VOLUME_BITMAP (1 = asignado, 0 = libre). El clúster 0 ($Boot VBR)
// siempre se fuerza a 1 como invariante defensivo.
func newClusterMaskFromBitmap(bitmap []byte, totalClusters, bytesPerCluster int64) *clusterMask {
	if bytesPerCluster <= 0 {
		bytesPerCluster = 4096
	}
	if totalClusters < 1 {
		totalClusters = int64(len(bitmap)) * 8
	}
	need := int((totalClusters + 7) / 8)
	buf := make([]byte, need)
	copy(buf, bitmap)
	// Si el bitmap devuelto fue más corto que totalClusters, conserva por
	// seguridad como asignados los clústeres finales no informados.
	for i := len(bitmap); i < need; i++ {
		buf[i] = 0xFF
	}
	if len(buf) > 0 {
		buf[0] |= 0x01 // clúster 0 ($Boot) nunca se enmascara
	}
	return &clusterMask{
		bytesPerCluster: bytesPerCluster,
		totalClusters:   totalClusters,
		allocated:       buf,
	}
}

func (m *clusterMask) isAllocated(lcn int64) bool {
	if m == nil || lcn <= 0 || lcn >= m.totalClusters {
		return true
	}
	byteIdx := int(lcn >> 3)
	if byteIdx >= len(m.allocated) {
		return true
	}
	return (m.allocated[byteIdx] & (1 << uint(lcn&7))) != 0
}

// excludeExtent marca como excluidos (bit = 0) los clústeres [startLCN, startLCN+count).
// Si countUserExcluded es true, suma los bytes liberados a excludedBytes.
func (m *clusterMask) excludeExtent(startLCN, count int64, countUserExcluded bool) {
	if m == nil || count <= 0 || startLCN < 0 {
		return
	}
	end := startLCN + count
	if end > m.totalClusters {
		end = m.totalClusters
	}
	for lcn := startLCN; lcn < end; lcn++ {
		if lcn == 0 {
			continue // protege $Boot VBR
		}
		byteIdx := int(lcn >> 3)
		if byteIdx >= len(m.allocated) {
			break
		}
		bit := byte(1 << uint(lcn&7))
		if (m.allocated[byteIdx] & bit) != 0 {
			m.allocated[byteIdx] &^= bit
			if countUserExcluded {
				m.excludedBytes += m.bytesPerCluster
			}
		}
	}
}

// allUnallocated devuelve true si todos los clústeres que cubren
// [volOffset, volOffset+length) están marcados como bit == 0 (libres o
// excluidos), permitiendo rellenar con ceros sin hacer lectura física en disco.
func (m *clusterMask) allUnallocated(volOffset, length int64) bool {
	if m == nil || length <= 0 || m.bytesPerCluster <= 0 || volOffset < 0 {
		return false
	}
	endOffset := volOffset + length
	firstCluster := volOffset / m.bytesPerCluster
	lastCluster := (endOffset - 1) / m.bytesPerCluster
	if firstCluster <= 0 || lastCluster >= m.totalClusters {
		return false
	}
	firstByte := int(firstCluster >> 3)
	lastByte := int(lastCluster >> 3)
	if lastByte >= len(m.allocated) {
		return false
	}
	if firstByte == lastByte {
		for lcn := firstCluster; lcn <= lastCluster; lcn++ {
			if m.isAllocated(lcn) {
				return false
			}
		}
		return true
	}
	for lcn := firstCluster; (lcn >> 3) == int64(firstByte); lcn++ {
		if m.isAllocated(lcn) {
			return false
		}
	}
	for b := firstByte + 1; b < lastByte; b++ {
		if m.allocated[b] != 0x00 {
			return false
		}
	}
	for lcn := int64(lastByte) << 3; lcn <= lastCluster; lcn++ {
		if m.isAllocated(lcn) {
			return false
		}
	}
	return true
}

// applyMask pone a 0x00 en buf cualquier rango correspondiente a un clúster con
// bit == 0 dentro del volumen en [volOffset, volOffset+len(buf)).
func (m *clusterMask) applyMask(volOffset int64, buf []byte) {
	if m == nil || len(buf) == 0 || m.bytesPerCluster <= 0 {
		return
	}
	endOffset := volOffset + int64(len(buf))
	firstCluster := volOffset / m.bytesPerCluster
	lastCluster := (endOffset - 1) / m.bytesPerCluster

	for lcn := firstCluster; lcn <= lastCluster; lcn++ {
		if m.isAllocated(lcn) {
			continue
		}
		cStart := lcn * m.bytesPerCluster
		cEnd := cStart + m.bytesPerCluster
		if cStart < volOffset {
			cStart = volOffset
		}
		if cEnd > endOffset {
			cEnd = endOffset
		}
		if cEnd > cStart {
			clear(buf[cStart-volOffset : cEnd-volOffset])
		}
	}
}

// shadowPartitionRegion sustituye el rango físico [offset, offset+size) de un
// disco por la lectura de su instantánea VSS más una máscara de clústeres.
type shadowPartitionRegion struct {
	offset int64
	size   int64
	reader io.ReaderAt
	closer io.Closer
	mask   *clusterMask
}

// compositeDiskReader combina la lectura cruda del disco físico (GPT, ESP, MSR,
// WinRE) con las instantáneas VSS por partición NTFS, garantizando lecturas
// alineadas a rawSectorAlign (4096 bytes) en dispositivos de bloque Windows.
type compositeDiskReader struct {
	raw       io.ReaderAt
	rawCloser io.Closer
	totalSize int64
	align     int64
	regions   []shadowPartitionRegion
}

func newCompositeDiskReader(raw io.ReaderAt, rawCloser io.Closer, totalSize int64, regions []shadowPartitionRegion) *compositeDiskReader {
	cp := append([]shadowPartitionRegion(nil), regions...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].offset < cp[j].offset })
	return &compositeDiskReader{
		raw:       raw,
		rawCloser: rawCloser,
		totalSize: totalSize,
		align:     rawSectorAlign,
		regions:   cp,
	}
}

func (c *compositeDiskReader) Close() error {
	var firstErr error
	for _, r := range c.regions {
		if r.closer != nil {
			if err := r.closer.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if c.rawCloser != nil {
		if err := c.rawCloser.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (c *compositeDiskReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("offset negativo: %d", off)
	}
	if c.totalSize > 0 && off >= c.totalSize {
		return 0, io.EOF
	}
	want := int64(len(p))
	hitEOF := false
	if c.totalSize > 0 && off+want > c.totalSize {
		want = c.totalSize - off
		hitEOF = true
	}

	written := int64(0)
	cur := off
	end := off + want

	for cur < end {
		reg := c.findRegion(cur)
		if reg != nil {
			regEnd := reg.offset + reg.size
			chunkEnd := end
			if regEnd < chunkEnd {
				chunkEnd = regEnd
			}
			subLen := chunkEnd - cur
			volOff := cur - reg.offset
			dst := p[written : written+subLen]
			if reg.mask != nil && reg.mask.allUnallocated(volOff, subLen) {
				clear(dst)
				written += subLen
				cur += subLen
				continue
			}
			n, err := readAlignedAt(reg.reader, dst, volOff, reg.size, c.align)
			if n > 0 && reg.mask != nil {
				reg.mask.applyMask(volOff, dst[:n])
			}
			written += int64(n)
			cur += int64(n)
			if err != nil && err != io.EOF {
				return int(written), err
			}
			if int64(n) < subLen {
				return int(written), io.EOF
			}
			continue
		}

		// Tramo fuera de regiones VSS: acotar hasta la siguiente región.
		chunkEnd := end
		if nextOff := c.nextRegionOffset(cur); nextOff > cur && nextOff < chunkEnd {
			chunkEnd = nextOff
		}
		subLen := chunkEnd - cur
		dst := p[written : written+subLen]
		n, err := readAlignedAt(c.raw, dst, cur, c.totalSize, c.align)
		written += int64(n)
		cur += int64(n)
		if err != nil && err != io.EOF {
			return int(written), err
		}
		if int64(n) < subLen {
			return int(written), io.EOF
		}
	}

	if hitEOF {
		return int(written), io.EOF
	}
	return int(written), nil
}

func (c *compositeDiskReader) findRegion(diskOff int64) *shadowPartitionRegion {
	for i := range c.regions {
		r := &c.regions[i]
		if diskOff >= r.offset && diskOff < r.offset+r.size {
			return r
		}
	}
	return nil
}

func (c *compositeDiskReader) nextRegionOffset(afterOff int64) int64 {
	for i := range c.regions {
		if c.regions[i].offset > afterOff {
			return c.regions[i].offset
		}
	}
	return -1
}

// readAlignedAt lee len(dst) bytes desde src en offset, usando un buffer
// alineado a align cuando offset o len(dst) no son múltiplos de align (requisito
// de handles de volumen/disco crudo en Windows).
func readAlignedAt(src io.ReaderAt, dst []byte, offset, limit, align int64) (int, error) {
	if len(dst) == 0 {
		return 0, nil
	}
	if align <= 1 || (offset%align == 0 && int64(len(dst))%align == 0) {
		return src.ReadAt(dst, offset)
	}
	alignedStart := (offset / align) * align
	end := offset + int64(len(dst))
	alignedEnd := ((end + align - 1) / align) * align
	if limit > 0 && alignedEnd > limit {
		// Redondea hacia arriba al múltiplo de sector si el volumen lo permite,
		// pero ReadAt puede devolver menos bytes en el borde final.
		alignedEnd = ((limit + align - 1) / align) * align
	}
	bounce := make([]byte, alignedEnd-alignedStart)
	n, err := src.ReadAt(bounce, alignedStart)
	lead := int(offset - alignedStart)
	if n <= lead {
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	avail := n - lead
	if avail > len(dst) {
		avail = len(dst)
	}
	copy(dst[:avail], bounce[lead:lead+avail])
	if avail < len(dst) && err == nil {
		err = io.EOF
	}
	if avail == len(dst) && err == io.EOF {
		err = nil
	}
	return avail, err
}

// matchVolumeExclude comprueba si una ruta de exclusión cae dentro de alguno de
// los puntos de montaje del volumen (comparación insensible a mayúsculas en
// rutas Windows con letra de unidad) y devuelve la ruta relativa con barra "/"
// (p. ej. "C:\DATA\Sub" sobre mount ["C:\"] -> "/DATA/Sub", true).
func matchVolumeExclude(excludePath string, mountPoints []string, caseInsensitive bool) (string, bool) {
	ex := strings.TrimSpace(excludePath)
	if ex == "" {
		return "", false
	}
	exNorm := strings.ReplaceAll(ex, `\`, "/")
	exClean := path.Clean(exNorm)

	bestMountLen := -1
	bestRel := ""
	for _, mp := range mountPoints {
		m := strings.TrimSpace(mp)
		if m == "" {
			continue
		}
		mNorm := strings.ReplaceAll(m, `\`, "/")
		mClean := strings.TrimRight(mNorm, "/")
		if mClean == "" {
			// Montaje raíz Unix "/"
			if strings.HasPrefix(exClean, "/") && exClean != "/" {
				if 1 > bestMountLen {
					bestMountLen = 1
					bestRel = exClean
				}
			}
			continue
		}
		mClean = path.Clean(mClean)
		cmpEx, cmpM := exClean, mClean
		if caseInsensitive {
			cmpEx, cmpM = strings.ToLower(cmpEx), strings.ToLower(cmpM)
		}
		prefix := cmpM + "/"
		if strings.HasPrefix(cmpEx, prefix) && len(mClean) > bestMountLen {
			rel := "/" + exClean[len(prefix):]
			if rel != "/" && rel != "/." {
				bestMountLen = len(mClean)
				bestRel = rel
			}
		}
	}
	if bestMountLen < 0 {
		return "", false
	}
	return bestRel, true
}

func appendUniqueString(list []string, val string) []string {
	for _, s := range list {
		if strings.EqualFold(s, val) {
			return list
		}
	}
	return append(list, val)
}

func logDebugOrInfo(log *logging.Logger, msg string, kv ...any) {
	if log != nil {
		log.Info(msg, kv...)
	}
}
