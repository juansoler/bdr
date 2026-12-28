// Formato VMDK streamOptimized: decodificador streaming a bytes raw.
//
// ESXi sirve por NFC el disco exportado como VMDK streamOptimized (grains
// zlib comprimidos con LBA embebido; marcador de fin de stream con
// CmpSize=0). Este lector convierte ese flujo en la imagen raw secuencial
// que consume el motor BDR, rellenando los huecos (grains a cero omitidos)
// con bytes 0x00 y SIN cargar el disco en memoria: un grain (64 KiB por
// defecto) + ventana zlib por vez.
//
// Layout (spec VMDK 5.0 / open-vmdk, igual que vmdk.StreamOptimizedWriter
// de govmomi):
//   - Cabecera SparseExtentHeaderOnDisk (512 bytes, little-endian):
//     GrainSize en sectores (128 → 64 KiB), OverHead en sectores (hueco de
//     metadatos), CompressAlgorithm 1 = zlib, Capacity en sectores.
//   - Tras los metadatos: secuencia de grains; cada uno precedido por 12
//     bytes SparseGrainLBAHeaderOnDisk { Lba uint64 (sector), CmpSize
//     uint32 } seguidos de CmpSize bytes zlib.
//   - Fin de stream: marcador de metadatos cuya lectura como cabecera de
//     grain da CmpSize == 0.
package vmware

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"io"
)

// streamOptimizedMagic es el SparseMagicNumber ("KDMV" little-endian).
const streamOptimizedMagic = 0x564d444b

// vmdkHeaderLen es el tamaño de la cabecera de extent (bytes).
const vmdkHeaderLen = 512

// grainHeaderLen es el tamaño de la cabecera de grain (12 bytes).
const grainHeaderLen = 12

const (
	vmdkGDAtEnd      = ^uint64(0) // 0xFFFFFFFFFFFFFFFF: GD al final (streamOptimized real de ESXi/QEMU)
	markerEOS        = uint32(0)
	markerGT         = uint32(1)
	markerGD         = uint32(2)
	markerFooter     = uint32(3)
	maxMarkerSectors = uint64(1 << 20) // 512 MiB máx. de metadatos por marcador
)

// streamOptimizedReader decodifica un VMDK streamOptimized a bytes raw.
// Implementa io.Reader (solo-avance); consumirlo desordenado es un error.
type streamOptimizedReader struct {
	src           io.Reader
	capacity      int64        // bytes virtuales del disco
	grainBytes    int64        // tamaño de grain (bytes)
	sectorAligned bool         // true en streamOptimized real de ESXi (GDOffset == ^uint64(0))
	cur           int64        // siguiente offset lógico a emitir
	pending       []byte       // resto del grain decodificado
	next          *grainHeader // cabecera leída pendiente de consumir
	eos           bool         // fin de stream alcanzado
	compBuf       []byte       // buffer reutilizable para datos comprimidos
	grainBuf      []byte       // buffer reutilizable para grain descomprimido
	zr            io.ReadCloser
}

type grainHeader struct {
	Lba     uint64
	CmpSize uint32
}

// NewVMDKStreamDecoder envuelve r (el flujo del NFC) como lector raw
// secuencial. Devuelve error si la cabecera no es streamOptimized.
func NewVMDKStreamDecoder(r io.Reader) (*streamOptimizedReader, error) {
	var h struct {
		MagicNumber        uint32
		Version            uint32
		Flags              uint32
		Capacity           uint64
		GrainSize          uint64
		DescriptorOffset   uint64
		DescriptorSize     uint64
		NumGTEsPerGT       uint32
		RGDOffset          uint64
		GDOffset           uint64
		OverHead           uint64
		UncleanShutdown    byte
		SingleEndLine      byte
		NonEndLine         byte
		DoubleEndLineChar1 byte
		DoubleEndLineChar2 byte
		CompressAlgorithm  uint16
		Padding            [433]byte
	}
	if err := binary.Read(io.LimitReader(r, vmdkHeaderLen), binary.LittleEndian, &h); err != nil {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil, Errorf(CodeUnsupported, "el flujo no es un VMDK sparse (cabecera truncada)")
		}
		return nil, Wrap(err, CodeDisk, "leer cabecera VMDK")
	}
	if h.MagicNumber != streamOptimizedMagic {
		return nil, Errorf(CodeUnsupported,
			"el flujo del disco no es un VMDK sparse (magic 0x%x); formato no soportado", h.MagicNumber)
	}
	if h.CompressAlgorithm != 1 {
		return nil, Errorf(CodeUnsupported,
			"VMDK con compresión no soportada (algorithm %d); se espera zlib (1)", h.CompressAlgorithm)
	}
	grainBytes := int64(h.GrainSize) * 512
	if grainBytes <= 0 {
		grainBytes = 64 << 10
	}
	// Los grains empiezan en el offset OverHead*512 desde el inicio del
	// stream (OverHead INCLUYE la cabecera ya leída): saltar el resto.
	if h.OverHead < 1 {
		return nil, Errorf(CodeDisk, "cabecera VMDK sin OverHead (metadatos inválidos)")
	}
	if _, err := io.CopyN(io.Discard, r, (int64(h.OverHead)-1)*512); err != nil {
		return nil, Wrap(err, CodeDisk, "saltar metadatos VMDK")
	}
	return &streamOptimizedReader{
		src:           r,
		capacity:      int64(h.Capacity) * 512,
		grainBytes:    grainBytes,
		sectorAligned: h.GDOffset == vmdkGDAtEnd,
	}, nil
}

// CapacityBytes devuelve el tamaño virtual declarado en la cabecera.
func (d *streamOptimizedReader) CapacityBytes() int64 { return d.capacity }

// Read emite la imagen raw secuencial (con huecos rellenos a cero).
func (d *streamOptimizedReader) Read(p []byte) (int, error) {
	for {
		// EOF lógico: capacidad cubierta.
		if d.cur >= d.capacity {
			return 0, io.EOF
		}
		// Fin de stream alcanzado: rellena hasta la capacidad con ceros
		// (grains finales a cero omitidos o stream truncado).
		if d.eos && len(d.pending) == 0 && d.next == nil {
			n := copyZeroTail(p, d.capacity-d.cur)
			if n == 0 {
				return 0, io.EOF
			}
			d.cur += int64(n)
			return n, nil
		}
		if len(d.pending) > 0 {
			n := copy(p, d.pending)
			d.pending = d.pending[n:]
			d.cur += int64(n)
			return n, nil
		}
		if d.next != nil {
			target := int64(d.next.Lba) * 512
			switch {
			case target < d.cur:
				return 0, Errorf(CodeDisk,
					"grain fuera de orden (LBA %d < cursor %d): el flujo VMDK no es ascendente", d.next.Lba, d.cur)
			case target > d.cur:
				// Hueco (grains a cero omitidos): rellenar hasta el LBA del
				// grain pendiente, conservándolo para la siguiente llamada.
				n := copyZeroTail(p, target-d.cur)
				if n == 0 {
					return 0, Errorf(CodeDisk, "buffer de lectura vacío durante relleno de hueco")
				}
				d.cur += int64(n)
				return n, nil
			}
			// Grain real en el cursor: descomprimir (zlib valida Adler-32).
			g := d.next
			d.next = nil
			maxCmp := d.grainBytes*2 + 1024
			if int64(g.CmpSize) > maxCmp {
				return 0, Errorf(CodeDisk, "tamaño de grain comprimido inválido (%d > %d)", g.CmpSize, maxCmp)
			}
			if cap(d.compBuf) < int(g.CmpSize) {
				d.compBuf = make([]byte, g.CmpSize)
			}
			comp := d.compBuf[:g.CmpSize]
			if _, err := io.ReadFull(d.src, comp); err != nil {
				return 0, Wrap(err, CodeDisk, "leer datos comprimidos del grain")
			}
			if d.sectorAligned {
				if pad := (vmdkHeaderLen - ((grainHeaderLen + int64(g.CmpSize)) % vmdkHeaderLen)) % vmdkHeaderLen; pad > 0 {
					if _, err := io.CopyN(io.Discard, d.src, pad); err != nil {
						return 0, Wrap(err, CodeDisk, "saltar padding de sector del grain")
					}
				}
			}
			var err error
			if d.zr == nil {
				d.zr, err = zlib.NewReader(bytes.NewReader(comp))
			} else if rst, ok := d.zr.(zlib.Resetter); ok {
				err = rst.Reset(bytes.NewReader(comp), nil)
			} else {
				d.zr, err = zlib.NewReader(bytes.NewReader(comp))
			}
			if err != nil {
				return 0, Wrap(err, CodeDisk, "abrir zlib del grain")
			}
			if int64(cap(d.grainBuf)) < d.grainBytes {
				d.grainBuf = make([]byte, d.grainBytes)
			}
			grain := d.grainBuf[:d.grainBytes]
			if _, err := io.ReadFull(d.zr, grain); err != nil {
				return 0, Wrap(err, CodeDisk, "descomprimir grain (datos corruptos)")
			}
			if cerr := d.zr.Close(); cerr != nil {
				return 0, Wrap(cerr, CodeDisk, "checksum zlib del grain inválido")
			}
			if rem := d.capacity - d.cur; rem < d.grainBytes {
				// Último grain parcial.
				grain = grain[:rem]
			}
			d.pending = grain
			continue
		}
		// Leer la cabecera del siguiente grain del stream.
		var gh grainHeader
		if err := binary.Read(io.LimitReader(d.src, grainHeaderLen), binary.LittleEndian, &gh); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				if d.sectorAligned {
					return 0, Errorf(CodeDisk, "flujo VMDK truncado antes del marcador EOS en offset %d/%d", d.cur, d.capacity)
				}
				// Stream sintético sin marcador EOS: rellena hasta capacidad.
				d.eos = true
				continue
			}
			return 0, Wrap(err, CodeDisk, "leer cabecera de grain")
		}
		if gh.CmpSize == 0 {
			var sectorType uint32
			if err := binary.Read(io.LimitReader(d.src, 4), binary.LittleEndian, &sectorType); err != nil {
				if err == io.EOF || err == io.ErrUnexpectedEOF {
					if d.sectorAligned {
						return 0, Errorf(CodeDisk, "flujo VMDK truncado en marcador de metadatos en offset %d/%d", d.cur, d.capacity)
					}
					d.eos = true
					continue
				}
				return 0, Wrap(err, CodeDisk, "leer tipo de marcador VMDK")
			}
			switch sectorType {
			case markerEOS:
				d.eos = true
				continue
			case markerGT, markerGD, markerFooter:
				if _, err := io.CopyN(io.Discard, d.src, vmdkHeaderLen-grainHeaderLen-4); err != nil {
					return 0, Wrap(err, CodeDisk, "saltar cabecera de marcador VMDK")
				}
				if gh.Lba > maxMarkerSectors {
					return 0, Errorf(CodeDisk, "marcador VMDK inválido (type=%d, numSectors=%d)", sectorType, gh.Lba)
				}
				if gh.Lba > 0 {
					if _, err := io.CopyN(io.Discard, d.src, int64(gh.Lba)*vmdkHeaderLen); err != nil {
						return 0, Wrap(err, CodeDisk, "saltar metadatos de marcador VMDK")
					}
				}
				continue
			default:
				return 0, Errorf(CodeDisk, "marcador VMDK streamOptimized desconocido (type=%d, numSectors=%d)", sectorType, gh.Lba)
			}
		}
		if int64(gh.Lba)*512 >= d.capacity {
			// Grain más allá de la capacidad declarada: ignóralo (stream
			// con padding) o error si es incoherente; elegimos terminar.
			d.eos = true
			continue
		}
		d.next = &gh
	}
}

// copyZeroTail copia hasta want bytes a cero en p.
func copyZeroTail(p []byte, want int64) int {
	n := int64(len(p))
	if want < n {
		n = want
	}
	for i := int64(0); i < n; i++ {
		p[i] = 0
	}
	return int(n)
}

// OpenDiskStream decide si el flujo del disco es raw o streamOptimized y
// devuelve el lector raw adecuado. Los primeros bytes leídos se repiten al
// principio del lector resultante (raw) o los consume el decodificador.
// La usa el lease NFC (export.Open) y los tests con fixtures sintéticos.
func OpenDiskStream(body io.Reader) (io.Reader, int64, bool, error) {
	peek := &peekReader{src: body}
	raw, err := io.ReadAll(io.LimitReader(peek, vmdkHeaderLen))
	if err != nil {
		return nil, 0, false, Wrap(err, CodeDisk, "leer inicio del flujo del disco")
	}
	peek.prefix = raw
	if len(raw) >= 4 && binary.LittleEndian.Uint32(raw[:4]) == streamOptimizedMagic {
		dec, err := NewVMDKStreamDecoder(peek)
		if err != nil {
			return nil, 0, true, err
		}
		return dec, dec.CapacityBytes(), true, nil
	}
	// Raw plano: el tamaño virtual lo da el manifiesto.
	return peek, 0, false, nil
}

// peekReader antepone los bytes ya leídos (sondeo de cabecera).
type peekReader struct {
	src    io.Reader
	prefix []byte
}

func (p *peekReader) Read(b []byte) (int, error) {
	if len(p.prefix) > 0 {
		n := copy(b, p.prefix)
		p.prefix = p.prefix[n:]
		return n, nil
	}
	return p.src.Read(b)
}

func describeGrain(b int64) string { return fmt.Sprintf("%d", b) }
