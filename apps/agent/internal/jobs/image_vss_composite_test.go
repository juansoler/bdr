package jobs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

// strictAlignedReader simula un handle crudo de volumen/disco Windows que
// rechaza con error cualquier ReadAt cuyo offset o longitud no sean múltiplos
// de 4096 bytes.
type strictAlignedReader struct {
	data  []byte
	align int64
}

func (s *strictAlignedReader) ReadAt(p []byte, off int64) (int, error) {
	if s.align > 1 && (off%s.align != 0 || int64(len(p))%s.align != 0) {
		return 0, fmt.Errorf("lectura desalineada: off=%d len=%d (align=%d)", off, len(p), s.align)
	}
	if off >= int64(len(s.data)) {
		return 0, io.EOF
	}
	n := copy(p, s.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func TestMatchVolumeExclude(t *testing.T) {
	cases := []struct {
		ex        string
		mounts    []string
		win       bool
		wantRel   string
		wantMatch bool
	}{
		{`C:\DATA`, []string{`C:\`}, true, "/DATA", true},
		{`c:/data/SubFolder/`, []string{`C:\`}, true, "/data/SubFolder", true},
		{`D:\DATA`, []string{`C:\`}, true, "", false},
		// Punto de montaje de volumen anidado tiene prioridad sobre raíz.
		{`C:\Mounts\SQL\Temp`, []string{`C:\`, `C:\Mounts\SQL\`}, true, "/Temp", true},
		{`/srv/datos/cache`, []string{"/", "/srv"}, false, "/datos/cache", true},
	}
	for _, tc := range cases {
		rel, ok := matchVolumeExclude(tc.ex, tc.mounts, tc.win)
		if ok != tc.wantMatch || rel != tc.wantRel {
			t.Fatalf("matchVolumeExclude(%q, %v) = (%q, %v), esperaba (%q, %v)",
				tc.ex, tc.mounts, rel, ok, tc.wantRel, tc.wantMatch)
		}
	}
}

func TestCompositeDiskReaderWithExcludedClustersAndCapture(t *testing.T) {
	ajustaTamañosTest(t) // seg=2 MiB, run=256 KiB

	const (
		clusterSize = 4096
		totalDisk   = 4 * testSegmentSize // 8 MiB
		// Frontera deliberadamente NO múltiplo de 2 MiB (pero sí de 4 KiB) para
		// verificar el cruce de partición dentro de un mismo segmento:
		//   [0 .. 520 KiB)           -> GPT + ESP (crudo)
		//   [520 KiB .. 7 MiB+12KiB) -> Partición C: NTFS (sombra VSS)
		//   [7 MiB+12KiB .. 8 MiB)   -> Partición Recovery + GPT backup (crudo)
		cOffset = 520 << 10
		cSize   = (7 << 20) + (12 << 10) - cOffset
	)

	rawBuf := bytes.Repeat([]byte{0x11}, totalDisk)
	// Marcadores distintivos en ESP y Recovery (fuera de C:).
	copy(rawBuf[0:16], []byte("GPT-ESP-HEADER!!"))
	copy(rawBuf[totalDisk-16:], []byte("GPT-BACKUP-TAIL!"))

	// Contenido de la sombra VSS de C: (distinto de rawBuf: 0xAA para el SO y
	// 0xDD para la carpeta excluida C:\DATA).
	shadowBuf := bytes.Repeat([]byte{0xAA}, cSize)
	totalClusters := int64(cSize / clusterSize)

	// Bitmap: clústeres 0..127 asignados (SO = 512 KiB), 128..895 asignados a
	// C:\DATA (3 MiB que vamos a excluir), y el resto (896..totalClusters-1)
	// espacio libre no asignado en NTFS (bit = 0 en bitmap original).
	bitmapBytes := make([]byte, (totalClusters+7)/8)
	for lcn := int64(0); lcn < 896; lcn++ {
		bitmapBytes[lcn/8] |= 1 << uint(lcn%8)
	}
	for lcn := int64(128); lcn < 896; lcn++ {
		off := lcn * clusterSize
		for b := int64(0); b < clusterSize; b++ {
			shadowBuf[off+b] = 0xDD // datos de C:\DATA en la sombra
		}
	}

	mask := newClusterMaskFromBitmap(bitmapBytes, totalClusters, clusterSize)
	// Intentar excluir clúster 0 debe ignorar el clúster 0 ($Boot VBR protegido).
	mask.excludeExtent(0, 1, true)
	if !mask.isAllocated(0) {
		t.Fatal("el clúster 0 ($Boot VBR) nunca debe quedar excluido")
	}

	// Excluir los extents de C:\DATA (clústeres 128..895 = 768 clústeres = 3 MiB).
	mask.excludeExtent(128, 896-128, true)
	wantExcluded := int64(896-128) * clusterSize
	if mask.excludedBytes != wantExcluded {
		t.Fatalf("excludedBytes = %d, esperaba %d", mask.excludedBytes, wantExcluded)
	}

	comp := newCompositeDiskReader(
		&strictAlignedReader{data: rawBuf, align: 4096},
		nil,
		totalDisk,
		[]shadowPartitionRegion{
			{
				offset: cOffset,
				size:   cSize,
				reader: &strictAlignedReader{data: shadowBuf, align: 4096},
				mask:   mask,
			},
		},
	)

	dest, _ := destinoTest(t, "image")
	manifest := &pkgimg.Manifest{
		SchemaVersion:            1,
		ManifestID:               "img-vss-e2e",
		RunID:                    "plan-vss",
		AgentID:                  "ag-win",
		Kind:                     "image",
		ImageMode:                pkgimg.ModeVSSVolumes,
		Consistency:              "app_consistent",
		CapturedAt:               "2026-12-01T10:00:00Z",
		Excludes:                 []string{`C:\DATA`},
		UnallocatedBytesCaptured: false,
	}
	disk := pkgimg.Disk{
		Index:      0,
		Table:      "gpt",
		SectorSize: 512,
		TotalBytes: totalDisk,
		Partitions: []pkgimg.Partition{
			{Index: 1, Offset: 4096, Size: cOffset - 4096, Role: pkgimg.RoleESP, Filesystem: "fat32"},
			{Index: 2, Offset: cOffset, Size: cSize, Role: pkgimg.RoleOS, Filesystem: "ntfs", MountPoint: `C:\`, ExcludedPaths: []string{"/DATA"}},
			{Index: 3, Offset: cOffset + cSize, Size: totalDisk - (cOffset + cSize), Role: pkgimg.RoleRecovery},
		},
	}

	var done int64
	stats, err := captureSource(context.Background(), dest, comp, disk, manifest, func(int64, int64, string) {}, &done)
	if err != nil {
		t.Fatalf("captureSource sobre compositeDiskReader: %v", err)
	}
	if stats.BytesRead != totalDisk {
		t.Fatalf("BytesRead = %d, esperaba %d", stats.BytesRead, totalDisk)
	}
	// Segmentos 1 y 2 enteros (C:\DATA + espacio libre) no suben ni un byte;
	// solo suben seg 0 (ESP + SO >= 50%) y seg 3 (Recovery >= 50%) = 4 MiB.
	wantUploaded := int64(2 * testSegmentSize)
	if stats.BytesUploaded != wantUploaded {
		t.Fatalf("BytesUploaded = %d, esperaba exactamente %d (0 bytes subidos para C:\\DATA)",
			stats.BytesUploaded, wantUploaded)
	}
	if _, err := manifest.Seal(); err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if err := manifest.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure: %v", err)
	}

	// Restaurar sobre un disco destino sucio y verificar integridad exacta:
	// - GPT/ESP y Recovery intactos
	// - Clústeres del SO (0..127 de C:) = 0xAA intactos desde la sombra VSS
	// - Clústeres de C:\DATA (128..895) y espacio libre = 0x00 (ni 0xDD ni 0x11)
	restored := &memDisk{b: bytes.Repeat([]byte{0xEE}, totalDisk)}
	if err := writeStreams(context.Background(), dest, *manifest, 0, restored, totalDisk, nil, func(int) {}, func(string) {}); err != nil {
		t.Fatalf("writeStreams: %v", err)
	}
	if string(restored.b[0:16]) != "GPT-ESP-HEADER!!" {
		t.Fatalf("cabecera GPT/ESP corrupta: %q", restored.b[0:16])
	}
	if string(restored.b[totalDisk-16:]) != "GPT-BACKUP-TAIL!" {
		t.Fatalf("cola GPT/Recovery corrupta: %q", restored.b[totalDisk-16:])
	}
	// Verifica SO en C: (clústeres 0..127 -> 512 KiB todos a 0xAA).
	osSlice := restored.b[cOffset : cOffset+128*clusterSize]
	for i, b := range osSlice {
		if b != 0xAA {
			t.Fatalf("byte del SO alterado en offset relativo %d: got 0x%02x, esperaba 0xAA", i, b)
		}
	}
	// Verifica que C:\DATA y el espacio libre de C: quedaron íntegros a 0x00.
	excludedAndFree := restored.b[cOffset+128*clusterSize : cOffset+cSize]
	for i, b := range excludedAndFree {
		if b != 0x00 {
			t.Fatalf("fuga de datos excluidos/libres en C: offset %d: got 0x%02x, esperaba 0x00", i, b)
		}
	}
}
