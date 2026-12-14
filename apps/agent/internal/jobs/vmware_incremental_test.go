// Tests de la fase 8 (CBT incremental): alineación de rangos, fusión de
// streams con el padre (herencia de blobs) y una captura incremental REAL
// sobre un destino en memoria: se comprueba que el manifiesto resultante
// valida, cubre el disco completo y reconstruye el contenido byte a byte.
package jobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/juansoler/bdr/apps/agent/internal/jobs/vmware"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// memDest es un uploadDest en memoria que conserva el CONTENIDO de los
// objetos: imprescindible para verificar la reconstrucción byte a byte de un
// punto incremental (heredando blobs del padre).
type memDest struct {
	mu     sync.Mutex
	prefix string
	objs   map[string][]byte
}

func newMemDest(prefix string) *memDest {
	return &memDest{prefix: prefix, objs: map[string][]byte{}}
}

func (d *memDest) Prefix() string { return d.prefix }

func (d *memDest) ExistingStats() (int, int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var n int64
	for k, v := range d.objs {
		if !strings.Contains(k, "manifest-") {
			n += int64(len(v))
		}
	}
	return len(d.objs), n
}

func (d *memDest) putSegment(_ context.Context, key string, data []byte, _ time.Time) (string, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.objs[key]; ok {
		return key, true, nil
	}
	d.objs[key] = append([]byte(nil), data...)
	return key, false, nil
}

func (d *memDest) putRaw(_ context.Context, key string, data []byte, _ time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.objs[key] = append([]byte(nil), data...)
	return nil
}

func (d *memDest) getManifest(_ context.Context, key string) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.objs[key]
	if !ok {
		return nil, fmt.Errorf("objeto %s no encontrado", key)
	}
	return b, nil
}

func (d *memDest) openObject(_ context.Context, key string) (io.ReadCloser, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	b, ok := d.objs[key]
	if !ok {
		return nil, fmt.Errorf("objeto %s no encontrado", key)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (d *memDest) listManifestKeys(_ context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for k := range d.objs {
		if strings.Contains(k, "manifest-") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (d *memDest) keys() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, 0, len(d.objs))
	for k := range d.objs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestAlignChangedSegments(t *testing.T) {
	const seg = 64 << 10
	const total = 10*seg + 100

	// Rango desalineado a caballo de dos segmentos: se expande a fronteras.
	got := vmware.AlignChangedSegments([]vmware.ChangedExtent{
		{Offset: seg + 10, Length: 3 * seg},
	}, total, seg)
	if len(got) != 1 || got[0].Offset != seg || got[0].Length != 4*seg {
		t.Fatalf("alineación: %+v", got)
	}

	// Rangos solapados y contiguos se fusionan en uno.
	got = vmware.AlignChangedSegments([]vmware.ChangedExtent{
		{Offset: 0, Length: 10},
		{Offset: 10, Length: 10},
		{Offset: 5 * seg, Length: 1},
	}, total, seg)
	if len(got) != 2 || got[0].Offset != 0 || got[0].Length != seg ||
		got[1].Offset != 5*seg || got[1].Length != seg {
		t.Fatalf("fusión: %+v", got)
	}

	// El final se recorta al tamaño del disco y se descarta lo posterior.
	got = vmware.AlignChangedSegments([]vmware.ChangedExtent{
		{Offset: 10 * seg, Length: 5 * seg},
		{Offset: 0, Length: 0},
		{Offset: 99 * seg, Length: seg},
	}, total, seg)
	if len(got) != 1 || got[0].Offset != 10*seg || got[0].Offset+got[0].Length != total {
		t.Fatalf("recorte: %+v", got)
	}

	// Sin rangos → nil (disco sin cambios: el punto hereda el padre entero).
	if got = vmware.AlignChangedSegments(nil, total, seg); got != nil {
		t.Fatalf("se esperaba nil, got %+v", got)
	}
}

func TestMergeDiskStreams(t *testing.T) {
	p := func(off, size int64, name string) pkgimg.Stream {
		return pkgimg.Stream{Disk: 0, Name: name, Offset: off, Bytes: size, SHA256: strings.Repeat("a", 64), Blob: "k-" + name}
	}
	parent := []pkgimg.Stream{p(0, 10, "s0"), p(10, 10, "s1"), p(20, 10, "s2")}

	// Sustituye el segmento central por un stream nuevo.
	merged, err := mergeDiskStreams(parent, []pkgimg.Stream{p(10, 10, "n1")},
		[]vmware.ChangedExtent{{Offset: 10, Length: 10}}, 30)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if len(merged) != 3 || merged[0].Name != "s0" || merged[1].Name != "n1" || merged[2].Name != "s2" {
		t.Fatalf("merge inesperado: %+v", merged)
	}

	// Un stream del padre que cruza la frontera del rango modificado no puede
	// heredarse a medias: debe fallar (nunca sellar un punto corrupto).
	if _, err := mergeDiskStreams(parent, []pkgimg.Stream{p(10, 10, "n1")},
		[]vmware.ChangedExtent{{Offset: 15, Length: 5}}, 30); err == nil {
		t.Fatal("se esperaba error por stream del padre a caballo del rango modificado")
	}

	// Hueco en la cobertura (falta un tramo) → error.
	if _, err := mergeDiskStreams(parent[:2], nil, nil, 30); err == nil {
		t.Fatal("se esperaba error por cobertura incompleta")
	}

	// Solapamiento entre streams nuevos → error.
	if _, err := mergeDiskStreams(nil, []pkgimg.Stream{p(0, 10, "a"), p(5, 10, "b")}, nil, 30); err == nil {
		t.Fatal("se esperaba error por solapamiento")
	}
}

// buildVMwareTestManifest crea el manifiesto v2 de una VM con un disco del
// tamaño indicado (deviceKey 2000).
func buildVMwareTestManifest(t *testing.T, size int64) *pkgimg.Manifest {
	t.Helper()
	m, err := vmware.ManifestFromVM(contracts.VMwareVM{
		MoRefID: "vm-8", InstanceUUID: "iu-fase8", BiosUUID: "bu-fase8", Name: "srv-fase8",
		Firmware: "bios", NumCPU: 2, MemoryMB: 2048,
		Controllers: []contracts.VMwareControllerMeta{
			{DeviceKey: 1000, Type: "scsi", Variant: "lsilogic", BusNumber: 0},
		},
		Disks: []contracts.VMwareDiskMeta{
			{DeviceKey: 2000, ControllerKey: 1000, UnitNumber: 0, CapacityBytes: size,
				Label: "Hard disk 1", DatastoreName: "ds1", Supported: true,
				ControllerType: "scsi", ControllerBus: 0},
		},
	}, vmware.VMwareManifestSource{Type: "esxi", Endpoint: "https://esxi.lab.local/sdk",
		InstanceID: "inst-fase8"},
		time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ManifestFromVM: %v", err)
	}
	m.AgentID = "ag-fase8"
	m.Consistency = "cold_stopped"
	return m
}

func patternBytes(n int, seed byte) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((i+int(seed))%251) + 1
	}
	return out
}

func TestVMwareIncrementalCapture(t *testing.T) {
	ajustaTamañosTest(t)
	seg := imageSegmentSize
	// 3 segmentos completos + cola parcial: el último segmento NO está
	// alineado, como en un disco real.
	total := 3*seg + 1234

	mem := make([]byte, total)
	copy(mem[0:], patternBytes(int(seg), 0))                       // seg 0: datos
	// seg 1: ceros (heredado tal cual)
	copy(mem[2*seg:], patternBytes(int(seg), 7))                   // seg 2: datos
	copy(mem[3*seg:], patternBytes(int(total-3*seg), 13))          // cola

	ctx := context.Background()
	dest := newMemDest("vm/srv-fase8/2026-12-14/")
	run := NewVMwareRunner("", newDiscardLogger(t))
	run.AgentID = "ag-fase8"
	open := func(_ int, deviceKey int32) (io.Reader, int64, error) {
		if deviceKey != 2000 {
			return nil, 0, fmt.Errorf("device %d inesperado", deviceKey)
		}
		return bytes.NewReader(mem), int64(len(mem)), nil
	}

	// --- Backup completo (base de la cadena). ---
	full := buildVMwareTestManifest(t, total)
	fullRes, err := run.captureVMDisks(ctx, dest, full, full.VMware, open, func(int, string, int64) {})
	if err != nil {
		t.Fatalf("captureVMDisks: %v", err)
	}
	if fullRes.BytesTotal != total {
		t.Fatalf("full bytes_total %d ≠ %d", fullRes.BytesTotal, total)
	}
	// En producción los ChangeIds se leen del snapshot tras capturar; aquí
	// se simulan: el padre debe llevarlos para poder encadenar.
	full.VMware.ChangeIDs = []pkgimg.VMwareChangeID{
		{DiskIndex: 0, DeviceKey: 2000, ChangeID: "chid-fase8-1"},
	}
	out, err := finishCapture(ctx, dest, full, "vm", func(int, string, int64) {}, fullRes.BytesTotal)
	if err != nil {
		t.Fatalf("finishCapture full: %v", err)
	}
	parent, err := loadParentManifest(ctx, dest, out.manifestKey)
	if err != nil {
		t.Fatalf("loadParentManifest: %v", err)
	}
	if parent.BackupType != pkgimg.BackupTypeFull {
		t.Fatalf("el padre debería ser full: %q", parent.BackupType)
	}

	// --- Cambios en el origen: segmento 1 (que era cero) y parte del 2. ---
	copy(mem[seg:], patternBytes(int(seg), 31))
	copy(mem[2*seg:2*seg+4096], patternBytes(4096, 51))

	// Rango CBT desalineado que cubre seg 1 y la mitad de seg 2: la
	// alineación debe expandirlo a [seg, 3*seg).
	changed := vmware.AlignChangedSegments([]vmware.ChangedExtent{
		{Offset: seg + 100, Length: seg + 4000},
	}, total, seg)
	if len(changed) != 1 || changed[0].Offset != seg || changed[0].Length != 2*seg {
		t.Fatalf("plan CBT alineado inesperado: %+v", changed)
	}
	plans := []vmwareChangePlan{{
		DiskIndex: 0, DeviceKey: 2000, ChangeID: parent.VMware.ChangeIDs[0].ChangeID,
		Segments: changed,
	}}

	inc := buildVMwareTestManifest(t, total)
	inc.BackupType = pkgimg.BackupTypeIncremental
	inc.Chain = parentManifestChain(parent, contracts.BackupVMwareJobPayload{}, out.manifestKey)
	inc.VMware.ChangeIDs = []pkgimg.VMwareChangeID{{DiskIndex: 0, DeviceKey: 2000, ChangeID: "chid-fase8-2"}}

	incRes, err := run.captureVMDisksIncremental(ctx, dest, inc, parent, plans, open, func(int, string, int64) {})
	if err != nil {
		t.Fatalf("captureVMDisksIncremental: %v", err)
	}
	// Solo se sube lo modificado (2 segmentos completos); se lee todo.
	if incRes.ChangedBytes != 2*seg {
		t.Fatalf("changed_bytes %d ≠ %d", incRes.ChangedBytes, 2*seg)
	}
	if incRes.BytesTotal != total {
		t.Fatalf("incremental bytes_total %d ≠ %d", incRes.BytesTotal, total)
	}
	if incRes.Disks[0].SHA256 != sha256Hex(mem) {
		t.Fatalf("SHA-256 del punto incremental no corresponde al contenido capturado")
	}

	// Herencia: el segmento 0 y la cola final conservan los blobs del padre.
	parentSeg0 := streamsForDisk(parent.Streams, 0)[0]
	merged := streamsForDisk(inc.Streams, 0)
	if len(merged) == 0 {
		t.Fatal("sin streams en el incremental")
	}
	if merged[0].Blob != parentSeg0.Blob {
		t.Fatalf("el primer segmento debería heredarse del padre (%q ≠ %q)", merged[0].Blob, parentSeg0.Blob)
	}
	last := merged[len(merged)-1]
	parentLast := streamsForDisk(parent.Streams, 0)
	if last.Blob != parentLast[len(parentLast)-1].Blob {
		t.Fatalf("la cola del disco debería heredarse del padre")
	}

	// changed_ranges: solo los rangos nuevos, con blob (o cero) y dentro del disco.
	if len(inc.ChangedRanges) == 0 {
		t.Fatal("sin changed_ranges")
	}
	var changedCovered int64
	for _, r := range inc.ChangedRanges {
		if r.DiskIndex != 0 {
			t.Fatalf("changed_range de otro disco: %d", r.DiskIndex)
		}
		if r.Offset < seg || r.Offset+r.Length > 3*seg {
			t.Fatalf("changed_range fuera del rango modificado: %+v", r)
		}
		changedCovered += r.Length
	}
	if changedCovered != 2*seg {
		t.Fatalf("changed_ranges cubren %d ≠ %d", changedCovered, 2*seg)
	}

	// Sella y revalida: manifiesto v2 incremental íntegro y restaurable.
	outInc, err := finishCapture(ctx, dest, inc, "vm", func(int, string, int64) {}, incRes.BytesTotal)
	if err != nil {
		t.Fatalf("finishCapture incremental (validación v2): %v", err)
	}
	raw, err := dest.getManifest(ctx, outInc.manifestKey)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := pkgimg.UnManifestForRestore(raw)
	if err != nil {
		t.Fatalf("el manifiesto incremental no es restaurable: %v", err)
	}
	if err := restored.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure incremental: %v", err)
	}

	// Reconstrucción byte a byte del disco desde los streams del punto
	// (heredados + nuevos).
	rebuilt := make([]byte, total)
	var cursor int64
	for _, s := range streamsForDisk(restored.Streams, 0) {
		if s.Offset != cursor {
			t.Fatalf("hueco en la reconstrucción en %d", s.Offset)
		}
		if s.Zero {
			cursor += s.Bytes
			continue
		}
		rc, err := dest.openObject(ctx, s.Blob)
		if err != nil {
			t.Fatalf("blob %s: %v", s.Blob, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(data)) != s.Bytes {
			t.Fatalf("blob %s: %d bytes ≠ %d", s.Blob, len(data), s.Bytes)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != s.SHA256 {
			t.Fatalf("blob %s: SHA-256 no coincide con el stream", s.Blob)
		}
		copy(rebuilt[s.Offset:], data)
		cursor += s.Bytes
	}
	if !bytes.Equal(rebuilt, mem) {
		t.Fatal("el disco reconstruido desde el incremental difiere del contenido capturado")
	}

	// El padre sigue intacto y la cadena apunta a él.
	if restored.Chain == nil || restored.Chain.ParentManifestID != parent.ManifestID ||
		restored.Chain.Sequence != 1 {
		t.Fatalf("cadena incremental incorrecta: %+v", restored.Chain)
	}
	if restored.Chain.BaseManifestID != parent.ManifestID {
		t.Fatalf("la base debe ser el full padre: %+v", restored.Chain)
	}
}

func TestLoadParentManifestRechazos(t *testing.T) {
	ctx := context.Background()
	dest := newMemDest("vm/x/y/")
	if _, err := loadParentManifest(ctx, dest, ""); err == nil {
		t.Fatal("se esperaba error sin parent_manifest_key")
	}
	if _, err := loadParentManifest(ctx, dest, dest.Prefix()+"manifest-inexistente.json"); err == nil {
		t.Fatal("se esperaba error con un padre inexistente")
	}

	// Manifiesto v1 (Proxmox) en el destino: no es una captura VMware.
	m := &pkgimg.Manifest{SchemaVersion: 1, ManifestID: "m1", Provider: ""}
	raw, _ := m.Seal()
	key := dest.Prefix() + "manifest-m1.json"
	if err := dest.putRaw(ctx, key, raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := loadParentManifest(ctx, dest, key); err == nil {
		t.Fatal("se esperaba error con un padre que no es VMware")
	}
}

func TestChangeIDsForManifest(t *testing.T) {
	meta := &pkgimg.VMwareVMInfo{Disks: []pkgimg.VMwareDisk{
		{DeviceKey: 2000, Supported: true},
		{DeviceKey: 2001, Supported: false, ExcludeReason: "RDM"},
		{DeviceKey: 2002, Supported: true},
	}}
	got := changeIDsForManifest(meta, map[int32]string{2000: "a", 2001: "b", 2002: "c"})
	if len(got) != 2 {
		t.Fatalf("change_ids: %+v (el disco no soportado no debe aparecer)", got)
	}
	// disk_index es el índice en vmware.disks (2002 → 2), no el de la lista
	// de discos de imagen (donde sería 1): validateV2 lo exige así.
	if got[0].DiskIndex != 0 || got[1].DiskIndex != 2 || got[1].ChangeID != "c" {
		t.Fatalf("mapeo de change_ids incorrecto: %+v", got)
	}
}
