// Package migratestream implementa el protocolo binario en streaming para
// migraciones directas Proxmox → Proxmox a través del relay en memoria de
// bdr-control.
//
// Formato del flujo:
//   - Magic (4B): "BDRM" + Version (1B): 0x01
//   - Header JSON: uint32 len + JSON(Header)
//   - Secuencia de frames:
//     * FrameData     (0x01): diskIndex(u16), offset(u64), rawLen(u32), compLen(u32), zstd(data)
//     * FrameZero     (0x02): diskIndex(u16), offset(u64), zeroLen(u64)
//     * FrameDiskDone (0x03): diskIndex(u16), sha256([32]byte)
//     * FrameEOF      (0x04)
package migratestream

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
)

const (
	magic           = "BDRM"
	protocolVersion = byte(1)
	maxHeaderBytes  = 4 << 20 // 4 MiB
	maxChunkBytes   = 4 << 20 // 4 MiB
	// DefaultChunkSize es el tamaño de bloque por defecto (1 MiB).
	DefaultChunkSize = 1 << 20
)

const (
	FrameData     byte = 0x01
	FrameZero     byte = 0x02
	FrameDiskDone byte = 0x03
	FrameEOF      byte = 0x04
)

// DiskHeader describe un disco incluido en la migración.
type DiskHeader struct {
	Index        int    `json:"index"`
	Key          string `json:"key"`             // scsi0, virtio0, efidisk0…
	VirtualBytes int64  `json:"virtual_bytes"`   // tamaño virtual exacto
	Table        string `json:"table,omitempty"` // gpt | mbr (para P2V finalizeP2VDiskBoot)
}

// Header es la cabecera inicial del stream con la configuración de la VM.
type Header struct {
	VMName string            `json:"vm_name"`
	Config map[string]string `json:"config"`
	Disks  []DiskHeader      `json:"disks"`
	P2V    bool              `json:"p2v,omitempty"`
}

// DiskResult resume la transferencia/verificación de un disco.
type DiskResult struct {
	Index        int
	Key          string
	VirtualBytes int64
	SHA256       string
}

// Writer escribe un stream de migración comprimido con zstd y omisión de ceros.
type Writer struct {
	bw          *bufio.Writer
	enc         *zstd.Encoder
	chunkSize   int
	wireWritten int64
	closed      bool
}

// NewWriter crea un Writer sobre w y escribe el preámbulo + cabecera JSON.
func NewWriter(w io.Writer, hdr Header) (*Writer, error) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
	if err != nil {
		return nil, fmt.Errorf("init zstd encoder: %w", err)
	}
	bw := bufio.NewWriterSize(w, 256<<10)
	wr := &Writer{
		bw:        bw,
		enc:       enc,
		chunkSize: DefaultChunkSize,
	}
	if err := wr.writePreambleAndHeader(hdr); err != nil {
		_ = enc.Close()
		return nil, err
	}
	return wr, nil
}

func (w *Writer) writeBytes(p []byte) error {
	n, err := w.bw.Write(p)
	w.wireWritten += int64(n)
	return err
}

func (w *Writer) writePreambleAndHeader(hdr Header) error {
	pre := [5]byte{magic[0], magic[1], magic[2], magic[3], protocolVersion}
	if err := w.writeBytes(pre[:]); err != nil {
		return err
	}
	raw, err := json.Marshal(hdr)
	if err != nil {
		return fmt.Errorf("marshal header: %w", err)
	}
	if len(raw) > maxHeaderBytes {
		return fmt.Errorf("header exceeds max size (%d > %d)", len(raw), maxHeaderBytes)
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(raw)))
	if err := w.writeBytes(lenBuf[:]); err != nil {
		return err
	}
	if err := w.writeBytes(raw); err != nil {
		return err
	}
	return w.bw.Flush()
}

// WriteDisk lee exactamente virtualBytes de src y emite frames Data/Zero + DiskDone.
// Devuelve el SHA-256 hex del disco completo y los bytes totales en red.
func (w *Writer) WriteDisk(ctx context.Context, diskIndex int, src io.Reader, virtualBytes int64, onProgress func(rawDone, wireTotal int64)) (string, int64, error) {
	if diskIndex < 0 || diskIndex > 0xffff {
		return "", 0, fmt.Errorf("disk index out of range: %d", diskIndex)
	}
	buf := make([]byte, w.chunkSize)
	h := sha256.New()
	var off int64
	var frameHdr [19]byte // max header: 1 + 2 + 8 + 4 + 4

	for off < virtualBytes {
		if err := ctx.Err(); err != nil {
			return "", off, err
		}
		want := int64(len(buf))
		if rem := virtualBytes - off; rem < want {
			want = rem
		}
		n, err := io.ReadFull(src, buf[:want])
		if n > 0 {
			chunk := buf[:n]
			_, _ = h.Write(chunk)
			if isAllZero(chunk) {
				frameHdr[0] = FrameZero
				binary.BigEndian.PutUint16(frameHdr[1:3], uint16(diskIndex))
				binary.BigEndian.PutUint64(frameHdr[3:11], uint64(off))
				binary.BigEndian.PutUint64(frameHdr[11:19], uint64(n))
				if werr := w.writeBytes(frameHdr[:19]); werr != nil {
					return "", off, werr
				}
			} else {
				comp := w.enc.EncodeAll(chunk, nil)
				frameHdr[0] = FrameData
				binary.BigEndian.PutUint16(frameHdr[1:3], uint16(diskIndex))
				binary.BigEndian.PutUint64(frameHdr[3:11], uint64(off))
				binary.BigEndian.PutUint32(frameHdr[11:15], uint32(n))
				binary.BigEndian.PutUint32(frameHdr[15:19], uint32(len(comp)))
				if werr := w.writeBytes(frameHdr[:19]); werr != nil {
					return "", off, werr
				}
				if werr := w.writeBytes(comp); werr != nil {
					return "", off, werr
				}
			}
			off += int64(n)
			if onProgress != nil {
				onProgress(off, w.wireWritten)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				if off < virtualBytes {
					return "", off, fmt.Errorf("unexpected EOF at %d/%d bytes", off, virtualBytes)
				}
				break
			}
			return "", off, err
		}
	}

	var done [35]byte
	done[0] = FrameDiskDone
	binary.BigEndian.PutUint16(done[1:3], uint16(diskIndex))
	sum := h.Sum(nil)
	copy(done[3:35], sum)
	if err := w.writeBytes(done[:]); err != nil {
		return "", off, err
	}
	if err := w.bw.Flush(); err != nil {
		return "", off, err
	}
	return hex.EncodeToString(sum), w.wireWritten, nil
}

// Close emite FrameEOF, vacía el buffer y libera el encoder zstd.
func (w *Writer) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	defer func() { _ = w.enc.Close() }()
	if err := w.writeBytes([]byte{FrameEOF}); err != nil {
		return err
	}
	return w.bw.Flush()
}

// Reader decodifica un stream de migración y verifica la integridad por disco.
type Reader struct {
	br  *bufio.Reader
	dec *zstd.Decoder
	Hdr Header
}

// NewReader valida el preámbulo y lee la cabecera JSON del stream.
func NewReader(r io.Reader) (*Reader, error) {
	br := bufio.NewReaderSize(r, 256<<10)
	var pre [5]byte
	if _, err := io.ReadFull(br, pre[:]); err != nil {
		return nil, fmt.Errorf("read preamble: %w", err)
	}
	if string(pre[:4]) != magic || pre[4] != protocolVersion {
		return nil, fmt.Errorf("invalid stream magic/version: %q v%d", string(pre[:4]), pre[4])
	}
	var lenBuf [4]byte
	if _, err := io.ReadFull(br, lenBuf[:]); err != nil {
		return nil, fmt.Errorf("read header length: %w", err)
	}
	hdrLen := binary.BigEndian.Uint32(lenBuf[:])
	if hdrLen == 0 || hdrLen > maxHeaderBytes {
		return nil, fmt.Errorf("invalid header length: %d", hdrLen)
	}
	raw := make([]byte, hdrLen)
	if _, err := io.ReadFull(br, raw); err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	var hdr Header
	if err := json.Unmarshal(raw, &hdr); err != nil {
		return nil, fmt.Errorf("decode header: %w", err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return nil, fmt.Errorf("init zstd decoder: %w", err)
	}
	return &Reader{br: br, dec: dec, Hdr: hdr}, nil
}

// Close libera el decoder zstd.
func (r *Reader) Close() {
	if r.dec != nil {
		r.dec.Close()
	}
}

// DiskTarget abstrae el destino donde se escribe un disco recibido.
// WriteAt escribe bytes de datos en offset; SeekZero avanza o escribe ceros en
// [offset, offset+zeroLen) preservando sparse cuando el backend lo soporta.
type DiskTarget interface {
	WriteAt(p []byte, off int64) (int, error)
	SeekZero(off, length int64) error
}

// ReceiveAll consume todos los frames del stream, escribe en los destinos
// abiertos con openDisk y verifica el SHA-256 de cada disco.
func (r *Reader) ReceiveAll(
	ctx context.Context,
	openDisk func(d DiskHeader) (DiskTarget, func() error, error),
	onProgress func(diskIdx int, diskDoneBytes, totalDoneBytes int64),
) ([]DiskResult, error) {

	type diskState struct {
		hdr     DiskHeader
		target  DiskTarget
		cleanup func() error
		hasher  interface {
			Write([]byte) (int, error)
			Sum([]byte) []byte
		}
		written int64
		done    bool
	}

	states := make(map[int]*diskState, len(r.Hdr.Disks))
	cleanupAll := func() {
		for _, st := range states {
			if st.cleanup != nil {
				_ = st.cleanup()
				st.cleanup = nil
			}
		}
	}
	defer cleanupAll()

	for _, d := range r.Hdr.Disks {
		states[d.Index] = &diskState{hdr: d, hasher: sha256.New()}
	}

	zeroChunk := make([]byte, 64<<10)
	var totalDone int64
	results := make([]DiskResult, 0, len(r.Hdr.Disks))

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ftype, err := r.br.ReadByte()
		if err != nil {
			return nil, fmt.Errorf("read frame type: %w", err)
		}
		switch ftype {
		case FrameEOF:
			for _, d := range r.Hdr.Disks {
				if !states[d.Index].done {
					return nil, fmt.Errorf("stream ended before disk %d completed", d.Index)
				}
			}
			return results, nil

		case FrameData:
			var hdr [18]byte
			if _, err := io.ReadFull(r.br, hdr[:]); err != nil {
				return nil, fmt.Errorf("read data frame header: %w", err)
			}
			diskIdx := int(binary.BigEndian.Uint16(hdr[0:2]))
			off := int64(binary.BigEndian.Uint64(hdr[2:10]))
			rawLen := int(binary.BigEndian.Uint32(hdr[10:14]))
			compLen := int(binary.BigEndian.Uint32(hdr[14:18]))
			if rawLen <= 0 || rawLen > maxChunkBytes || compLen <= 0 || compLen > maxChunkBytes*2 {
				return nil, fmt.Errorf("invalid data frame sizes raw=%d comp=%d", rawLen, compLen)
			}
			st, ok := states[diskIdx]
			if !ok || st.done {
				return nil, fmt.Errorf("unexpected data frame for disk %d", diskIdx)
			}
			if off != st.written {
				return nil, fmt.Errorf("non-sequential offset for disk %d: got %d want %d", diskIdx, off, st.written)
			}
			if st.target == nil {
				t, cl, oerr := openDisk(st.hdr)
				if oerr != nil {
					return nil, oerr
				}
				st.target = t
				st.cleanup = cl
			}
			comp := make([]byte, compLen)
			if _, err := io.ReadFull(r.br, comp); err != nil {
				return nil, fmt.Errorf("read compressed payload: %w", err)
			}
			raw, err := r.dec.DecodeAll(comp, make([]byte, 0, rawLen))
			if err != nil {
				return nil, fmt.Errorf("zstd decode disk %d: %w", diskIdx, err)
			}
			if len(raw) != rawLen {
				return nil, fmt.Errorf("decoded size mismatch disk %d: got %d want %d", diskIdx, len(raw), rawLen)
			}
			if _, err := st.target.WriteAt(raw, off); err != nil {
				return nil, fmt.Errorf("write disk %d at %d: %w", diskIdx, off, err)
			}
			_, _ = st.hasher.Write(raw)
			st.written += int64(rawLen)
			totalDone += int64(rawLen)
			if onProgress != nil {
				onProgress(diskIdx, st.written, totalDone)
			}

		case FrameZero:
			var hdr [18]byte
			if _, err := io.ReadFull(r.br, hdr[:]); err != nil {
				return nil, fmt.Errorf("read zero frame header: %w", err)
			}
			diskIdx := int(binary.BigEndian.Uint16(hdr[0:2]))
			off := int64(binary.BigEndian.Uint64(hdr[2:10]))
			zlen := int64(binary.BigEndian.Uint64(hdr[10:18]))
			if zlen <= 0 || zlen > maxChunkBytes {
				return nil, fmt.Errorf("invalid zero frame length: %d", zlen)
			}
			st, ok := states[diskIdx]
			if !ok || st.done {
				return nil, fmt.Errorf("unexpected zero frame for disk %d", diskIdx)
			}
			if off != st.written {
				return nil, fmt.Errorf("non-sequential zero offset for disk %d: got %d want %d", diskIdx, off, st.written)
			}
			if st.target == nil {
				t, cl, oerr := openDisk(st.hdr)
				if oerr != nil {
					return nil, oerr
				}
				st.target = t
				st.cleanup = cl
			}
			if err := st.target.SeekZero(off, zlen); err != nil {
				return nil, fmt.Errorf("seek zero disk %d at %d: %w", diskIdx, off, err)
			}
			rem := zlen
			for rem > 0 {
				n := rem
				if n > int64(len(zeroChunk)) {
					n = int64(len(zeroChunk))
				}
				_, _ = st.hasher.Write(zeroChunk[:n])
				rem -= n
			}
			st.written += zlen
			totalDone += zlen
			if onProgress != nil {
				onProgress(diskIdx, st.written, totalDone)
			}

		case FrameDiskDone:
			var hdr [34]byte
			if _, err := io.ReadFull(r.br, hdr[:]); err != nil {
				return nil, fmt.Errorf("read disk done frame: %w", err)
			}
			diskIdx := int(binary.BigEndian.Uint16(hdr[0:2]))
			st, ok := states[diskIdx]
			if !ok || st.done {
				return nil, fmt.Errorf("unexpected disk done for disk %d", diskIdx)
			}
			if st.written != st.hdr.VirtualBytes {
				return nil, fmt.Errorf("disk %d size mismatch: received %d expected %d", diskIdx, st.written, st.hdr.VirtualBytes)
			}
			gotSum := st.hasher.Sum(nil)
			wantSum := hdr[2:34]
			if !bytesEqual(gotSum, wantSum) {
				return nil, fmt.Errorf("E_INTEGRITY: SHA-256 mismatch on disk %d (%s)", diskIdx, st.hdr.Key)
			}
			if st.cleanup != nil {
				if cerr := st.cleanup(); cerr != nil {
					return nil, fmt.Errorf("close disk %d: %w", diskIdx, cerr)
				}
				st.cleanup = nil
			}
			st.done = true
			results = append(results, DiskResult{
				Index:        st.hdr.Index,
				Key:          st.hdr.Key,
				VirtualBytes: st.hdr.VirtualBytes,
				SHA256:       hex.EncodeToString(gotSum),
			})

		default:
			return nil, fmt.Errorf("unknown frame type: 0x%02x", ftype)
		}
	}
}

func isAllZero(b []byte) bool {
	// Comprobación rápida en palabras de 8 bytes.
	i := 0
	for ; i+8 <= len(b); i += 8 {
		if binary.LittleEndian.Uint64(b[i:i+8]) != 0 {
			return false
		}
	}
	for ; i < len(b); i++ {
		if b[i] != 0 {
			return false
		}
	}
	return true
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
