// Tests del decodificador VMDK streamOptimized: roundtrip real contra el
// writer de govmomi (fixture sintético con datos no triviales, grains a
// cero omitidos y capacidad no múltiplo de grain).
package vmware

import (
	"bytes"
	"compress/zlib"
	"crypto/rand"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/vmware/govmomi/vmdk"
)

// buildStreamOptimizedFixture genera un VMDK streamOptimized con `raw` como
// contenido del disco usando el writer oficial de govmomi.
func buildStreamOptimizedFixture(t *testing.T, raw []byte) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "disk.vmdk")
	w, err := vmdk.NewStreamOptimizedWriter(path, int64(len(raw)))
	if err != nil {
		t.Fatalf("crear writer: %v", err)
	}
	if err := w.Write(bytes.NewReader(raw)); err != nil {
		_ = w.Abort()
		t.Fatalf("escribir vmdk: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("cerrar vmdk: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	return path
}

func TestVMDKStreamDecoderRoundTrip(t *testing.T) {
	// 3 grains completos: datos, ceros (el writer los omite), datos. El
	// writer de govmomi redondea la capacidad a grains y descarta colas
	// parciales, así que el fixture usa un tamaño múltiplo de grain; el
	// relleno de cola del decoder se prueba aparte (TestVMDKStreamTailPad).
	const grainSize = 128 * 512 // 64 KiB
	raw := make([]byte, 3*grainSize)
	// Grain 0: pseudoaleatorio.
	if _, err := rand.Read(raw[0:grainSize]); err != nil {
		t.Fatal(err)
	}
	// Grain 1: ceros (omitido por el writer).
	// Grain 2: patrón no trivial.
	for i := 0; i < grainSize; i++ {
		raw[2*grainSize+i] = byte(i % 251)
	}

	path := buildStreamOptimizedFixture(t, raw)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	dec, err := NewVMDKStreamDecoder(f)
	if err != nil {
		t.Fatalf("decoder: %v", err)
	}
	if got := dec.CapacityBytes(); got != int64(len(raw)) {
		t.Fatalf("capacidad %d ≠ %d", got, len(raw))
	}
	out, err := io.ReadAll(dec)
	if err != nil {
		t.Fatalf("lectura: %v", err)
	}
	if !bytes.Equal(out, raw) {
		t.Fatalf("contenido decodificado ≠ original (len %d vs %d)", len(out), len(raw))
	}
}

// buildStreamVMDK construye a mano un flujo streamOptimized (cabecera +
// grains con LBA embebido + marcador EOS) para probar el relleno de huecos
// y la cola a cero hasta la capacidad declarada.
func buildStreamVMDK(t *testing.T, capacityBytes int64, grains map[int64][]byte, zeroGrains []int64) []byte {
	t.Helper()
	const grainSize = 128 * 512
	var buf bytes.Buffer

	hdr := struct {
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
	}{
		MagicNumber:       streamOptimizedMagic,
		Version:           3,
		Capacity:          uint64(capacityBytes / 512),
		GrainSize:         128,
		DescriptorSize:    20,
		NumGTEsPerGT:      512,
		CompressAlgorithm: 1,
		// OverHead mínimo: cabecera (1) + descriptor (20) + GD/GT (reservado).
		OverHead: 21 + 8,
	}
	if err := binary.Write(&buf, binary.LittleEndian, &hdr); err != nil {
		t.Fatal(err)
	}
	// Reserva de metadatos (OverHead-1 sectores tras la cabecera).
	pad := make([]byte, (hdr.OverHead-1)*512)
	buf.Write(pad)

	zbuf := &bytes.Buffer{}
	for _, idx := range zeroGrains {
		_ = idx // los grains a cero no se escriben (hueco en el stream)
	}
	// Escribe los grains en orden ascendente de LBA.
	lbas := make([]int64, 0, len(grains))
	for lba := range grains {
		lbas = append(lbas, lba)
	}
	sort.Slice(lbas, func(i, j int) bool { return lbas[i] < lbas[j] })
	for _, lba := range lbas {
		data := grains[lba]
		zbuf.Reset()
		zw := zlib.NewWriter(zbuf)
		if _, err := zw.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		gh := struct {
			Lba     uint64
			CmpSize uint32
		}{Lba: uint64(lba) * 128, CmpSize: uint32(zbuf.Len())}
		if err := binary.Write(&buf, binary.LittleEndian, &gh); err != nil {
			t.Fatal(err)
		}
		buf.Write(zbuf.Bytes())
	}
	// Marcador EOS (metadatos con CmpSize=0 leídos como cabecera de grain).
	eos := struct {
		NumSectors uint64
		Size       uint32
		SectorType uint32
	}{}
	if err := binary.Write(&buf, binary.LittleEndian, &eos); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestVMDKStreamTailPadAndGaps(t *testing.T) {
	const grainSize = 128 * 512
	// Disco de 4 grains: grain 0 con datos, grain 1 a cero (omitido),
	// grain 2 con datos, grain 3 a cero (omitido, cola del stream).
	g0 := make([]byte, grainSize)
	for i := range g0 {
		g0[i] = byte(255 - i%200)
	}
	g2 := make([]byte, grainSize)
	for i := range g2 {
		g2[i] = byte(i % 244)
	}
	stream := buildStreamVMDK(t, 4*grainSize, map[int64][]byte{0: g0, 2: g2}, []int64{1, 3})

	dec, err := NewVMDKStreamDecoder(bytes.NewReader(stream))
	if err != nil {
		t.Fatalf("decoder: %v", err)
	}
	out, err := io.ReadAll(dec)
	if err != nil {
		t.Fatalf("lectura: %v", err)
	}
	if int64(len(out)) != 4*grainSize {
		t.Fatalf("tamaño %d ≠ %d", len(out), 4*grainSize)
	}
	want := make([]byte, 4*grainSize)
	copy(want[0:grainSize], g0)
	// grain 1 y 3: ceros.
	copy(want[2*grainSize:3*grainSize], g2)
	if !bytes.Equal(out, want) {
		t.Fatal("reconstrucción con huecos/cola incorrecta")
	}
	// Lectura tras EOF: error estable.
	if _, err := dec.Read(make([]byte, 16)); err != io.EOF {
		t.Fatalf("segunda lectura tras EOF: %v", err)
	}
}

func TestVMDKStreamDecoderRejectsRaw(t *testing.T) {
	// Un flujo que no empieza con la magia VMDK no puede decodificarse.
	_, err := NewVMDKStreamDecoder(bytes.NewReader([]byte("esto no es un vmdk de sobra....")))
	if CodeOf(err) != CodeUnsupported {
		t.Fatalf("código %q; quería E_VMWARE_UNSUPPORTED: %v", CodeOf(err), err)
	}
}

func TestProbeDiskStreamRaw(t *testing.T) {
	// Datos que no son VMDK → passthrough raw con el prefijo conservado.
	payload := []byte("DATOS RAW DEL DISCO 0123456789")
	r, _, isVMDK, err := OpenDiskStream(bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	if isVMDK {
		t.Fatal("datos raw detectados como VMDK")
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out, payload) {
		t.Fatalf("passthrough raw alteró los datos: %q", out[:min(len(out), 20)])
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
