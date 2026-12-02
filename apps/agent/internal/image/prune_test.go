package image

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	pkgimg "github.com/juansoler/bdr/packages/image"
)

func TestEmptyExcludedDirectoryPreservesRootAndBlocksSymlinkEscape(t *testing.T) {
	mnt := t.TempDir()
	outside := t.TempDir()
	secretOutside := filepath.Join(outside, "host-secret.txt")
	if err := os.WriteFile(secretOutside, []byte("no-tocar"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Árbol simulado del volumen C: montado:
	//   /Windows/System32/ntoskrnl.exe (debe quedar intacto)
	//   /Data/f1.bin, /Data/sub/f2.bin (debe vaciarse conservando /Data)
	winDir := filepath.Join(mnt, "Windows", "System32")
	if err := os.MkdirAll(winDir, 0o755); err != nil {
		t.Fatal(err)
	}
	kernelFile := filepath.Join(winDir, "ntoskrnl.exe")
	if err := os.WriteFile(kernelFile, []byte("MZ-KERNEL"), 0o644); err != nil {
		t.Fatal(err)
	}

	dataSub := filepath.Join(mnt, "Data", "sub")
	if err := os.MkdirAll(dataSub, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mnt, "Data", "f1.bin"), []byte("1234"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataSub, "f2.bin"), []byte("5678"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Ruta en mayúsculas "/DATA" casa insensible a mayúsculas con "Data".
	if err := EmptyExcludedDirectory(mnt, "/DATA"); err != nil {
		t.Fatalf("EmptyExcludedDirectory(/DATA): %v", err)
	}

	// /Data sigue existiendo como directorio vacío.
	st, err := os.Stat(filepath.Join(mnt, "Data"))
	if err != nil || !st.IsDir() {
		t.Fatalf("la carpeta raíz Data debía conservarse vacía: err=%v", err)
	}
	entries, err := os.ReadDir(filepath.Join(mnt, "Data"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("Data debía quedar vacía, tiene %d entradas (err=%v)", len(entries), err)
	}

	// /Windows/System32/ntoskrnl.exe sigue intacto.
	if got, err := os.ReadFile(kernelFile); err != nil || string(got) != "MZ-KERNEL" {
		t.Fatalf("archivo del SO alterado: %q err=%v", got, err)
	}

	// Seguridad: un symlink intermedio en el volumen restaurado que apunte al
	// host NO debe recorrerse para borrar archivos fuera de mnt.
	escapeLink := filepath.Join(mnt, "Escape")
	if err := os.Symlink(outside, escapeLink); err == nil {
		if err := EmptyExcludedDirectory(mnt, "/Escape/sub"); err != nil {
			t.Fatalf("EmptyExcludedDirectory con symlink intermedio: %v", err)
		}
		if _, err := os.Stat(secretOutside); err != nil {
			t.Fatalf("CRÍTICO: se borró un archivo fuera del montaje a través de un symlink: %v", err)
		}
	}

	// Rechazar vaciado de raíz o '..'.
	if err := EmptyExcludedDirectory(mnt, "/"); err == nil {
		t.Fatal("esperaba error al intentar vaciar '/'")
	}
	if err := EmptyExcludedDirectory(mnt, "/../etc"); err == nil {
		t.Fatal("esperaba error ante '..'")
	}
}

func TestPruneExcludedPathsNoOpAndFallbackWarn(t *testing.T) {
	imgPath := filepath.Join(t.TempDir(), "disk.raw")
	if err := os.WriteFile(imgPath, make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}

	// Sin ExcludedPaths: no emite avisos.
	var warns []string
	PruneExcludedPaths(context.Background(), imgPath, pkgimg.Manifest{
		Disks: []pkgimg.Disk{{
			Index:      0,
			Partitions: []pkgimg.Partition{{Index: 1, Offset: 4096, Size: 512 << 10, Filesystem: "ntfs"}},
		}},
	}, 0, func(msg string) { warns = append(warns, msg) })
	if len(warns) != 0 {
		t.Fatalf("no esperaba avisos sin exclusiones: %v", warns)
	}

	// Con ExcludedPaths sobre fichero sin soporte de montaje NTFS: emite aviso
	// claro pero no provoca pánico ni bloquea.
	PruneExcludedPaths(context.Background(), imgPath, pkgimg.Manifest{
		Disks: []pkgimg.Disk{{
			Index: 0,
			Partitions: []pkgimg.Partition{{
				Index: 1, Offset: 4096, Size: 512 << 10, Filesystem: "ntfs", ExcludedPaths: []string{"/DATA"},
			}},
		}},
	}, 0, func(msg string) { warns = append(warns, msg) })
	if len(warns) == 0 {
		t.Fatal("esperaba aviso cuando no se puede montar la partición para podar")
	}
}
