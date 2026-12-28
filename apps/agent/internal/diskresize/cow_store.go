package diskresize

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

// DefaultCoWBlockSize es el tamaño de bloque del overlay Copy-on-Write (64 KiB).
const DefaultCoWBlockSize int64 = 64 << 10

// DefaultSegmentCacheSize es el número máximo de segmentos cacheados en memoria.
const DefaultSegmentCacheSize = 4

// SegmentFetcher descarga el contenido completo de un segmento no-cero del backup.
type SegmentFetcher func(ctx context.Context, s pkgimg.Stream) ([]byte, error)

// StreamReaderAt expone los segmentos de un disco de manifiesto como un
// io.ReaderAt aleatorio con verificación SHA-256 y caché LRU acotada.
type StreamReaderAt struct {
	ctx        context.Context
	streams    []pkgimg.Stream
	totalBytes int64
	fetch      SegmentFetcher
	maxCache   int

	mu    sync.Mutex
	cache []cachedSegment
}

type cachedSegment struct {
	idx  int
	data []byte
}

// NewStreamReaderAt construye un lector aleatorio sobre los streams de un disco.
func NewStreamReaderAt(ctx context.Context, streams []pkgimg.Stream, totalBytes int64, fetch SegmentFetcher, maxCache int) (*StreamReaderAt, error) {
	if fetch == nil {
		return nil, fmt.Errorf("segment fetcher is required")
	}
	if len(streams) == 0 {
		return nil, fmt.Errorf("no segments provided")
	}
	sorted := make([]pkgimg.Stream, len(streams))
	copy(sorted, streams)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Offset < sorted[j].Offset })
	if totalBytes <= 0 {
		last := sorted[len(sorted)-1]
		totalBytes = last.Offset + last.Bytes
	}
	if maxCache <= 0 {
		maxCache = DefaultSegmentCacheSize
	}
	return &StreamReaderAt{
		ctx:        ctx,
		streams:    sorted,
		totalBytes: totalBytes,
		fetch:      fetch,
		maxCache:   maxCache,
	}, nil
}

// Size devuelve el tamaño lógico total del disco en bytes.
func (r *StreamReaderAt) Size() int64 { return r.totalBytes }

// ReadAt lee bytes en el offset indicado desde los segmentos del manifiesto.
func (r *StreamReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	if off >= r.totalBytes {
		return 0, io.EOF
	}
	want := len(p)
	if int64(want) > r.totalBytes-off {
		want = int(r.totalBytes - off)
	}
	var done int
	for done < want {
		cur := off + int64(done)
		idx := r.findSegment(cur)
		if idx < 0 {
			// Hueco entre segmentos: devolver ceros hasta el siguiente segmento o EOF.
			end := r.totalBytes
			if next := r.nextSegment(cur); next >= 0 && r.streams[next].Offset < end {
				end = r.streams[next].Offset
			}
			n := want - done
			if int64(n) > end-cur {
				n = int(end - cur)
			}
			clear(p[done : done+n])
			done += n
			continue
		}
		seg := r.streams[idx]
		segOff := cur - seg.Offset
		avail := seg.Bytes - segOff
		n := want - done
		if int64(n) > avail {
			n = int(avail)
		}
		if seg.Zero {
			clear(p[done : done+n])
			done += n
			continue
		}
		data, err := r.getSegmentData(idx, seg)
		if err != nil {
			return done, err
		}
		copy(p[done:done+n], data[segOff:segOff+int64(n)])
		done += n
	}
	if done < len(p) {
		return done, io.EOF
	}
	return done, nil
}

func (r *StreamReaderAt) findSegment(off int64) int {
	lo, hi := 0, len(r.streams)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		s := r.streams[mid]
		if off < s.Offset {
			hi = mid - 1
		} else if off >= s.Offset+s.Bytes {
			lo = mid + 1
		} else {
			return mid
		}
	}
	return -1
}

func (r *StreamReaderAt) nextSegment(off int64) int {
	lo, hi := 0, len(r.streams)
	for lo < hi {
		mid := (lo + hi) / 2
		if r.streams[mid].Offset <= off {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(r.streams) {
		return lo
	}
	return -1
}

func (r *StreamReaderAt) getSegmentData(idx int, seg pkgimg.Stream) ([]byte, error) {
	r.mu.Lock()
	for i, c := range r.cache {
		if c.idx == idx {
			// Mover al final (LRU).
			if i != len(r.cache)-1 {
				r.cache = append(r.cache[:i], r.cache[i+1:]...)
				r.cache = append(r.cache, c)
			}
			r.mu.Unlock()
			return c.data, nil
		}
	}
	r.mu.Unlock()

	data, err := r.fetch(r.ctx, seg)
	if err != nil {
		return nil, fmt.Errorf("fetch segment %s: %w", seg.Name, err)
	}
	if int64(len(data)) != seg.Bytes {
		return nil, fmt.Errorf("segment %s size mismatch: got %d, expected %d", seg.Name, len(data), seg.Bytes)
	}
	if seg.SHA256 != "" {
		sum := sha256.Sum256(data)
		got := hex.EncodeToString(sum[:])
		if !strings.EqualFold(got, seg.SHA256) {
			return nil, fmt.Errorf("segment %s SHA-256 mismatch: got %s, expected %s", seg.Name, got, seg.SHA256)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.cache {
		if c.idx == idx {
			return c.data, nil
		}
	}
	if len(r.cache) >= r.maxCache {
		copy(r.cache, r.cache[1:])
		r.cache[len(r.cache)-1] = cachedSegment{idx: idx, data: data}
	} else {
		r.cache = append(r.cache, cachedSegment{idx: idx, data: data})
	}
	return data, nil
}

// CoWBlockDevice envuelve un io.ReaderAt de solo lectura con una capa
// Copy-on-Write en bloques almacenada en un fichero temporal. Permite que
// herramientas como ntfsresize escriban sobre el origen virtual sin alterar
// el backup original ni necesitar el disco completo en staging.
type CoWBlockDevice struct {
	base      io.ReaderAt
	size      int64
	blockSize int64

	mu      sync.Mutex
	overlay *os.File
	ovPath  string
	blocks  map[int64]int64 // índice de bloque lógico -> offset en overlay
	nextOff int64
	closed  bool
}

// NewCoWBlockDevice crea un dispositivo Copy-on-Write temporal en stagingDir.
func NewCoWBlockDevice(base io.ReaderAt, size int64, stagingDir string, blockSize int64) (*CoWBlockDevice, error) {
	if base == nil {
		return nil, fmt.Errorf("base ReaderAt is required")
	}
	if size <= 0 {
		return nil, fmt.Errorf("invalid CoW device size %d", size)
	}
	if blockSize <= 0 {
		blockSize = DefaultCoWBlockSize
	}
	f, err := os.CreateTemp(stagingDir, "bdr-cow-*.bin")
	if err != nil {
		return nil, fmt.Errorf("create CoW overlay file: %w", err)
	}
	return &CoWBlockDevice{
		base:      base,
		size:      size,
		blockSize: blockSize,
		overlay:   f,
		ovPath:    f.Name(),
		blocks:    make(map[int64]int64),
	}, nil
}

// Size devuelve el tamaño lógico total del dispositivo virtual.
func (d *CoWBlockDevice) Size() int64 { return d.size }

// ReadAt lee desde el overlay si el bloque fue modificado o desde base en caso contrario.
func (d *CoWBlockDevice) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	if off >= d.size {
		return 0, io.EOF
	}
	want := len(p)
	if int64(want) > d.size-off {
		want = int(d.size - off)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, os.ErrClosed
	}

	var done int
	for done < want {
		cur := off + int64(done)
		blkIdx := cur / d.blockSize
		blkOff := cur % d.blockSize
		n := want - done
		if int64(n) > d.blockSize-blkOff {
			n = int(d.blockSize - blkOff)
		}
		if ovOff, ok := d.blocks[blkIdx]; ok {
			nr, err := d.overlay.ReadAt(p[done:done+n], ovOff+blkOff)
			done += nr
			if err != nil && err != io.EOF {
				return done, err
			}
		} else {
			nr, err := d.base.ReadAt(p[done:done+n], cur)
			done += nr
			if err != nil && err != io.EOF {
				return done, err
			}
		}
	}
	if done < len(p) {
		return done, io.EOF
	}
	return done, nil
}

// WriteAt aplica escrituras read-modify-write por bloque en el fichero overlay.
func (d *CoWBlockDevice) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("negative offset %d", off)
	}
	if off >= d.size {
		return 0, io.EOF
	}
	want := len(p)
	if int64(want) > d.size-off {
		want = int(d.size - off)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, os.ErrClosed
	}

	var done int
	for done < want {
		cur := off + int64(done)
		blkIdx := cur / d.blockSize
		blkOff := cur % d.blockSize
		n := want - done
		if int64(n) > d.blockSize-blkOff {
			n = int(d.blockSize - blkOff)
		}

		ovOff, ok := d.blocks[blkIdx]
		if !ok {
			blkData := make([]byte, d.blockSize)
			baseStart := blkIdx * d.blockSize
			readLen := d.blockSize
			if baseStart+readLen > d.size {
				readLen = d.size - baseStart
			}
			// Solo pre-leer de base si la escritura es parcial.
			if blkOff != 0 || int64(n) != readLen {
				if _, err := d.base.ReadAt(blkData[:readLen], baseStart); err != nil && err != io.EOF {
					return done, fmt.Errorf("CoW read-modify-write block %d: %w", blkIdx, err)
				}
			}
			copy(blkData[blkOff:blkOff+int64(n)], p[done:done+n])
			ovOff = d.nextOff
			if _, err := d.overlay.WriteAt(blkData, ovOff); err != nil {
				return done, fmt.Errorf("CoW write new block %d: %w", blkIdx, err)
			}
			d.blocks[blkIdx] = ovOff
			d.nextOff += d.blockSize
		} else {
			if _, err := d.overlay.WriteAt(p[done:done+n], ovOff+blkOff); err != nil {
				return done, fmt.Errorf("CoW update block %d: %w", blkIdx, err)
			}
		}
		done += n
	}
	if done < len(p) {
		return done, io.ErrShortWrite
	}
	return done, nil
}

// Sync vuelca el fichero overlay a disco.
func (d *CoWBlockDevice) Sync() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	return d.overlay.Sync()
}

// Close cierra y elimina el fichero temporal del overlay.
func (d *CoWBlockDevice) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	cerr := d.overlay.Close()
	rerr := os.Remove(d.ovPath)
	if cerr != nil {
		return cerr
	}
	if rerr != nil && !os.IsNotExist(rerr) {
		return rerr
	}
	return nil
}
