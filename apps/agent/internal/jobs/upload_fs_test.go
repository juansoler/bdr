package jobs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// TestFSUploadDest: el destino de ruta física escribe segmentos y
// manifiestos como ficheros atómicos y reanuda (salta segmentos existentes).
func TestFSUploadDest(t *testing.T) {
	root := t.TempDir()
	creds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem, Path: root, Prefix: "equipo1",
	}
	dest, err := newFSUploadDest(creds, "image", "", "")
	if err != nil {
		t.Fatalf("newFSUploadDest: %v", err)
	}
	if dest.Prefix() != "equipo1/image/" {
		t.Fatalf("prefix: %q", dest.Prefix())
	}

	ctx := context.Background()
	now := time.Now().UTC()

	// Segmento nuevo: se escribe en <root>/<prefix>/<clave>.
	key, reused, err := dest.putSegment(ctx, dest.Prefix()+"disk0-seg0000-abc", []byte("hola"), now)
	if err != nil {
		t.Fatalf("putSegment: %v", err)
	}
	if reused {
		t.Fatal("el primer putSegment no debía marcarse como reutilizado")
	}
	if key != "equipo1/image/disk0-seg0000-abc" {
		t.Fatalf("key: %q", key)
	}
	data, err := os.ReadFile(filepath.Join(root, "equipo1", "image", "disk0-seg0000-abc"))
	if err != nil || string(data) != "hola" {
		t.Fatalf("fichero del segmento: %v %q", err, data)
	}

	// Reanudación: reanudar con el mismo destino salta el segmento existente.
	resumed, err := newFSUploadDest(creds, "image", "", "")
	if err != nil {
		t.Fatalf("reanudación: %v", err)
	}
	key2, reused2, err := resumed.putSegment(ctx, key, []byte("OTRO"), now)
	if err != nil {
		t.Fatalf("putSegment reanudado: %v", err)
	}
	if !reused2 || key2 != key {
		t.Fatalf("key reanudada: reused=%v key=%q", reused2, key2)
	}
	data, _ = os.ReadFile(filepath.Join(root, "equipo1", "image", "disk0-seg0000-abc"))
	if string(data) != "hola" {
		t.Fatalf("la reanudación reescribió el segmento: %q", data)
	}

	// Manifiesto: idempotente sobrescribe (putRaw siempre escribe).
	mkey := dest.Prefix() + "manifest-img-1.json"
	if err := dest.putRaw(ctx, mkey, []byte(`{"a":1}`), now); err != nil {
		t.Fatalf("putRaw: %v", err)
	}
	mb, err := dest.getManifest(ctx, mkey)
	if err != nil || !strings.Contains(string(mb), `"a"`) {
		t.Fatalf("getManifest: %v %s", err, mb)
	}

	// Lectura de objetos (restauración).
	obj, err := dest.openObject(ctx, key)
	if err != nil {
		t.Fatalf("openObject: %v", err)
	}
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(obj); err != nil {
		t.Fatal(err)
	}
	_ = obj.Close()
	if buf.String() != "hola" {
		t.Fatalf("openObject contenido: %q", buf.String())
	}

	// Claves con recorrido de directorio: rechazadas.
	if _, _, err := dest.putSegment(ctx, "../escape", []byte("x"), now); err == nil {
		t.Fatal("clave con ../ aceptada")
	}
	if _, _, err := dest.putSegment(ctx, "/absoluta", []byte("x"), now); err == nil {
		t.Fatal("clave absoluta aceptada")
	}

	// S3 con kind filesystem pero sin ruta: error claro.
	if _, err := newFSUploadDest(&contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem, Path: "",
	}, "vm", "", ""); err == nil {
		t.Fatal("ruta vacía aceptada")
	}
}

// TestFSUploadDestEstructuraBackup verifica la estructura de backups por
// nodo/máquina y fecha: el destino filesystem escribe los objetos como
// <ruta>/backup/<máquina>/<fecha>/<namespace>/... — con máquina compuesta
// <nodo-proxmox>/<guest> para VMs y LXC —, respeta el prefijo del destino
// (creds.Prefix) y reanuda dentro de la misma carpeta.
func TestFSUploadDestEstructuraBackup(t *testing.T) {
	root := t.TempDir()
	creds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem, Path: root, Prefix: "cliente-a",
	}
	dest, err := newFSUploadDest(creds, "vm", "pve1/servidor-01", "2026-11-23")
	if err != nil {
		t.Fatalf("newFSUploadDest: %v", err)
	}
	wantPrefix := "cliente-a/backup/pve1/servidor-01/2026-11-23/vm/"
	if dest.Prefix() != wantPrefix {
		t.Fatalf("prefix: %q ≠ %q", dest.Prefix(), wantPrefix)
	}

	ctx := context.Background()
	now := time.Now().UTC()

	// Segmento: la clave completa hereda el prefijo nodo/máquina/fecha.
	key, _, err := dest.putSegment(ctx, dest.Prefix()+"disk0-seg0000-abc123", []byte("datos"), now)
	if err != nil {
		t.Fatalf("putSegment: %v", err)
	}
	if key != wantPrefix+"disk0-seg0000-abc123" {
		t.Fatalf("key: %q", key)
	}
	data, err := os.ReadFile(filepath.Join(root, "cliente-a", "backup",
		"pve1", "servidor-01", "2026-11-23", "vm", "disk0-seg0000-abc123"))
	if err != nil || string(data) != "datos" {
		t.Fatalf("fichero del segmento: %v %q", err, data)
	}

	// Reanudación el mismo día: mismo prefijo → salta el segmento.
	resumed, err := newFSUploadDest(creds, "vm", "pve1/servidor-01", "2026-11-23")
	if err != nil {
		t.Fatalf("reanudación: %v", err)
	}
	key2, reused2, err := resumed.putSegment(ctx, key, []byte("CAMBIADO"), now)
	if err != nil {
		t.Fatalf("putSegment reanudado: %v", err)
	}
	if !reused2 || key2 != key {
		t.Fatalf("key reanudada: reused=%v key=%q", reused2, key2)
	}
	data, _ = os.ReadFile(filepath.Join(root, "cliente-a", "backup",
		"pve1", "servidor-01", "2026-11-23", "vm", "disk0-seg0000-abc123"))
	if string(data) != "datos" {
		t.Fatalf("la reanudación reescribió el segmento: %q", data)
	}

	// Otro día: carpeta distinta, no colisiona con la anterior.
	otroDia, err := newFSUploadDest(creds, "vm", "pve1/servidor-01", "2026-11-24")
	if err != nil {
		t.Fatalf("otro día: %v", err)
	}
	if otroDia.Prefix() != "cliente-a/backup/pve1/servidor-01/2026-11-24/vm/" {
		t.Fatalf("prefix otro día: %q", otroDia.Prefix())
	}

	// Sin máquina/fecha (restauración): comportamiento clásico por namespace.
	restore, err := newFSUploadDest(creds, "vm", "", "")
	if err != nil {
		t.Fatalf("restauración: %v", err)
	}
	if restore.Prefix() != "cliente-a/vm/" {
		t.Fatalf("prefix restauración: %q", restore.Prefix())
	}
}

// TestSanitizeMachine cubre la normalización de nombres de máquina para las
// rutas del destino.
func TestSanitizeMachine(t *testing.T) {
	cases := map[string]string{
		"srv-web 01":    "srv-web_01",
		"servidor/nt":   "servidor_nt",
		"  Mi.PC  ":     "Mi.PC",
		"con:caracter?": "con_caracter",
		"":              "",
		"///":           "",
	}
	for in, want := range cases {
		if got := sanitizeMachine(in); got != want {
			t.Errorf("sanitizeMachine(%q) = %q; quiero %q", in, got, want)
		}
	}
}

// TestGuestMachine cubre la composición <nodo-proxmox>/<guest> para la
// estructura de backups de VM y LXC.
func TestGuestMachine(t *testing.T) {
	cases := map[[2]string]string{
		{"pve1", "web-105"}:  "pve1/web-105",
		{"pve 1", "web 105"}: "pve_1/web_105",
		{"", "web-105"}:      "web-105",
		{"pve1", ""}:         "pve1",
		{"", ""}:             "",
	}
	for in, want := range cases {
		if got := guestMachine(in[0], in[1]); got != want {
			t.Errorf("guestMachine(%q, %q) = %q; quiero %q", in[0], in[1], got, want)
		}
	}
}

// TestResumePrefixAcrossDaysReusesSegments reproduce el caso real donde un
// backup de imagen falla tras pasar la medianoche (dejando objetos en
// 2026-12-03/image/) y el reintento el 2026-12-04 usa resume_prefix: debe
// continuar en 2026-12-03/image/, reutilizar los segmentos ya subidos sin
// reescribirlos y subir únicamente los que faltaban.
func TestResumePrefixAcrossDaysReusesSegments(t *testing.T) {
	ajustaTamañosTest(t)
	root := t.TempDir()
	creds := &contracts.RepositoryCredentials{
		Kind: contracts.RepoKindFilesystem, Path: root, Prefix: "backupbdr",
	}

	// Disco de 4 segmentos: el primer intento sube solo los 2 primeros el 2026-12-03.
	fullDisk := make([]byte, 4*testSegmentSize)
	for s := 0; s < 4; s++ {
		for i := 0; i < testSegmentSize; i++ {
			fullDisk[s*testSegmentSize+i] = byte('A' + s)
		}
	}

	day1, err := newFSUploadDestWithResume(creds, "image", "EXCLUIR_CLUSTER_TVGSRV", "2026-12-03", "")
	if err != nil {
		t.Fatal(err)
	}
	m1 := &pkgimg.Manifest{SchemaVersion: 1, Kind: "image"}
	done1 := int64(0)
	stats1, err := captureSource(context.Background(), day1,
		bytes.NewReader(fullDisk[:2*testSegmentSize]),
		pkgimg.Disk{Index: 0, TotalBytes: int64(2 * testSegmentSize)},
		m1, func(int64, int64, string) {}, &done1)
	if err != nil {
		t.Fatalf("intento parcial día 1: %v", err)
	}
	if stats1.BytesUploaded != int64(2*testSegmentSize) || stats1.BytesReused != 0 {
		t.Fatalf("stats día 1 inesperadas: %+v", stats1)
	}

	// Al día siguiente (2026-12-04) llega el reintento con resume_prefix = day1.Prefix().
	day2, err := newFSUploadDestWithResume(creds, "image", "EXCLUIR_CLUSTER_TVGSRV", "2026-12-04", day1.Prefix())
	if err != nil {
		t.Fatal(err)
	}
	if day2.Prefix() != day1.Prefix() {
		t.Fatalf("el reintento cambió de carpeta: %q ≠ %q", day2.Prefix(), day1.Prefix())
	}
	objs, bytesExisting := day2.ExistingStats()
	if objs != 2 || bytesExisting != int64(2*testSegmentSize) {
		t.Fatalf("ExistingStats = (%d, %d); esperaba (2, %d)", objs, bytesExisting, 2*testSegmentSize)
	}

	m2 := &pkgimg.Manifest{SchemaVersion: 1, Kind: "image"}
	done2 := int64(0)
	var lastPct int
	stats2, err := captureSource(context.Background(), day2,
		bytes.NewReader(fullDisk),
		pkgimg.Disk{Index: 0, TotalBytes: int64(len(fullDisk))},
		m2, func(d, tot int64, _ string) {
			if tot > 0 {
				lastPct = int((d * 90) / tot)
			}
		}, &done2)
	if err != nil {
		t.Fatalf("reintento día 2: %v", err)
	}
	if stats2.BytesReused != int64(2*testSegmentSize) {
		t.Fatalf("BytesReused = %d; esperaba %d", stats2.BytesReused, 2*testSegmentSize)
	}
	if stats2.BytesUploaded != int64(2*testSegmentSize) {
		t.Fatalf("BytesUploaded = %d; esperaba solo los %d faltantes", stats2.BytesUploaded, 2*testSegmentSize)
	}
	if lastPct != 90 {
		t.Fatalf("porcentaje final de lectura = %d; esperaba 90", lastPct)
	}
}
