package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// manifiestoCapturaMinimo es el manifiesto mínimo que produce un runner al
// terminar de capturar un disco (un único stream de ceros que lo cubre).
func manifiestoCapturaMinimo(agentID string) *pkgimg.Manifest {
	return &pkgimg.Manifest{
		SchemaVersion: 1,
		ManifestID:    "img-plan-1-1",
		RunID:         "plan-1",
		AgentID:       agentID,
		Kind:          "image",
		ImageMode:     pkgimg.ModeRawDisk,
		Consistency:   "crash_consistent",
		CapturedAt:    time.Now().UTC().Format(time.RFC3339),
		Disks:         []pkgimg.Disk{{Index: 0, Table: "gpt", SectorSize: 512, TotalBytes: 4096}},
		Streams:       []pkgimg.Stream{{Disk: 0, Segment: 0, Name: "disk0-seg0000", Offset: 0, Bytes: 4096, Zero: true, State: pkgimg.SegmentCompleted}},
	}
}

// TestFinishCaptureRejectsManifestWithoutAgentID guarda la regresión de la
// ISO de rescate: hasta 0.18.1 los runners sellaban agent_id vacío y ninguna
// captura era restaurable. Ahora finishCapture lo rechaza en el momento de
// capturar, con un error explícito, en lugar de subirlo.
func TestFinishCaptureRejectsManifestWithoutAgentID(t *testing.T) {
	dest, _ := destinoTest(t, "image")
	noop := func(int, string, int64) {}

	_, err := finishCapture(context.Background(), dest, manifiestoCapturaMinimo(""), "image", noop, 0)
	var ce *CodeError
	if !errors.As(err, &ce) || ce.Code != "E_IMAGE_MANIFEST" {
		t.Fatalf("esperaba E_IMAGE_MANIFEST sin agent_id, got: %v", err)
	}
	if !strings.Contains(err.Error(), "agent_id") {
		t.Fatalf("el error debe señalar agent_id: %v", err)
	}

	out, err := finishCapture(context.Background(), dest, manifiestoCapturaMinimo("ag-1"), "image", noop, 0)
	if err != nil {
		t.Fatalf("finishCapture con agent_id: %v", err)
	}
	// Lo subido debe pasar el parser estricto de la ISO y conservar el sello.
	subido, err := pkgimg.UnManifest(out.result)
	if err != nil {
		t.Fatalf("UnManifest del manifiesto subido: %v", err)
	}
	if subido.AgentID != "ag-1" {
		t.Fatalf("agent_id = %q, esperaba ag-1", subido.AgentID)
	}
	if err := subido.VerifyStructure(); err != nil {
		t.Fatalf("VerifyStructure del manifiesto subido: %v", err)
	}
}

// TestDiscoverStorageManifestsAcceptsLegacyManifest comprueba que el modo
// Break-Glass (sin plano de control) encuentra las imágenes capturadas por
// agentes <= 0.18.1, que fueron selladas sin agent_id.
func TestDiscoverStorageManifestsAcceptsLegacyManifest(t *testing.T) {
	repoRoot := t.TempDir()
	legacy := manifiestoCapturaMinimo("")
	sealed, err := legacy.Seal()
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	blobDir := "backup/srv-erp/2026-11-30/image"
	manifestKey := blobDir + "/manifest-" + legacy.ManifestID + ".json"
	if err := os.MkdirAll(filepath.Join(repoRoot, filepath.FromSlash(blobDir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoRoot, filepath.FromSlash(manifestKey)), sealed, 0o644); err != nil {
		t.Fatal(err)
	}

	found, err := DiscoverStorageManifests(context.Background(), &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem, Path: repoRoot,
	})
	if err != nil {
		t.Fatalf("DiscoverStorageManifests: %v", err)
	}
	if len(found) != 1 || found[0].ManifestKey != manifestKey {
		t.Fatalf("el manifiesto legado sin agent_id debe descubrirse en Break-Glass: %+v", found)
	}

	// Un manifiesto sin manifest_id ni run_id sí se descarta.
	broken := manifiestoCapturaMinimo("ag-1")
	broken.ManifestID, broken.RunID = "", ""
	brokenSealed, err := broken.Seal()
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoRoot, filepath.FromSlash(blobDir+"/manifest-roto.json")), brokenSealed, 0o644); err != nil {
		t.Fatal(err)
	}
	found, err = DiscoverStorageManifests(context.Background(), &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem, Path: repoRoot,
	})
	if err != nil {
		t.Fatalf("DiscoverStorageManifests: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("un manifiesto sin manifest_id/run_id no debe descubrirse: %+v", found)
	}
}

// TestDiscoverStorageManifestsVM comprueba que el Break-Glass encuentra los
// puntos VMware del namespace vm/ (full e incremental de una cadena): son la
// materia prima para restaurar sin plano de control.
func TestDiscoverStorageManifestsVM(t *testing.T) {
	repoRoot := t.TempDir()
	seg, run := imageSegmentSize, captureRunSize
	imageSegmentSize, captureRunSize = 2<<20, 256<<10
	t.Cleanup(func() { imageSegmentSize, captureRunSize = seg, run })
	const size = 4 << 20

	vmDir := filepath.Join(repoRoot, "vm", "srv-vmw", "2026-12-14")
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dest := newMemDest("vm/srv-vmw/2026-12-14/")
	runnr := NewVMwareRunner("", newDiscardLogger(t))
	runnr.AgentID = "ag-vmw"

	full := buildVMwareTestManifest(t, size)
	mem := bytes.Repeat([]byte{7}, int(size))
	open := func(_ int, deviceKey int32) (io.Reader, int64, error) {
		if deviceKey != 2000 {
			return nil, 0, fmt.Errorf("device %d inesperado", deviceKey)
		}
		return bytes.NewReader(mem), int64(len(mem)), nil
	}
	if _, err := runnr.captureVMDisks(ctx, dest, full, full.VMware, open, func(int, string, int64) {}); err != nil {
		t.Fatalf("captureVMDisks: %v", err)
	}
	full.VMware.ChangeIDs = []pkgimg.VMwareChangeID{{DiskIndex: 0, DeviceKey: 2000, ChangeID: "chid-break"}}
	out, err := finishCapture(ctx, dest, full, "vm", func(int, string, int64) {}, size)
	if err != nil {
		t.Fatalf("finishCapture: %v", err)
	}

	// El destino memDest vive en memoria: escribir el manifiesto también en
	// el filesystem del test para el descubrimiento real.
	parent, err := loadParentManifest(ctx, dest, out.manifestKey)
	if err != nil {
		t.Fatal(err)
	}
	parentRaw, err := parent.Seal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vmDir, "manifest-"+parent.ManifestID+".json"), parentRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	found, err := DiscoverStorageManifests(ctx, &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem, Path: repoRoot,
	})
	if err != nil {
		t.Fatalf("DiscoverStorageManifests: %v", err)
	}
	var vmFound bool
	for _, d := range found {
		if d.Manifest.Kind == "vm" && d.Manifest.Provider == pkgimg.ProviderVMware && d.Manifest.ManifestID == parent.ManifestID {
			vmFound = true
		}
	}
	if !vmFound {
		t.Fatalf("el punto VMware no se descubre en Break-Glass: %+v", found)
	}
}
