// Package integrity genera y verifica manifiestos criptográficos SHA-256
// para árboles de archivos (formato estándar GNU SHA256SUMS + manifest.json
// con árbol Merkle RootSHA256), garantizando identidad bit a bit entre el
// origen respaldado y el destino restaurado.
package integrity

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SchemaVersion es la versión del manifiesto de integridad de archivos.
const SchemaVersion = 1

// Tipos de entrada en el manifiesto.
const (
	TypeFile    = "file"
	TypeDir     = "dir"
	TypeSymlink = "symlink"
)

// FileStamp registra el tamaño y fecha de modificación observados en el
// pre-escaneo previo a la captura, para detectar archivos que mutaron en
// caliente durante el backup.
type FileStamp struct {
	Size    int64
	ModTime time.Time
	Mode    fs.FileMode
}

// Entry describe un elemento del árbol respaldado.
type Entry struct {
	Path                string `json:"path"` // ruta relativa con "/"
	Type                string `json:"type"` // file | dir | symlink
	Size                int64  `json:"size,omitempty"`
	SHA256              string `json:"sha256,omitempty"`
	LinkTarget          string `json:"link_target,omitempty"`
	Mode                string `json:"mode,omitempty"`
	MutatedDuringBackup bool   `json:"mutated_during_backup,omitempty"`
}

// FileManifest es el inventario criptográfico completo de una captura de archivos.
type FileManifest struct {
	SchemaVersion int     `json:"schema_version"`
	RootPath      string  `json:"root_path,omitempty"`
	CreatedAt     string  `json:"created_at"`
	RootSHA256    string  `json:"root_sha256"`
	FilesCount    int64   `json:"files_count"`
	DirsCount     int64   `json:"dirs_count"`
	SymlinksCount int64   `json:"symlinks_count"`
	BytesTotal    int64   `json:"bytes_total"`
	HotFilesCount int     `json:"hot_files_count,omitempty"`
	Entries       []Entry `json:"entries"`
}

// VerifyReport resume el resultado de una verificación bit a bit en disco.
type VerifyReport struct {
	FilesChecked    int64  `json:"files_checked"`
	DirsChecked     int64  `json:"dirs_checked"`
	SymlinksChecked int64  `json:"symlinks_checked"`
	BytesChecked    int64  `json:"bytes_checked"`
	RootSHA256      string `json:"root_sha256,omitempty"`
}

// PreScanTree recorre root antes de lanzar el snapshot y guarda tamaño y mtime
// de los ficheros regulares para detectar mutaciones durante la captura.
func PreScanTree(root string, ignore func(rel string, isDir bool) bool) (map[string]FileStamp, error) {
	stamps := make(map[string]FileStamp)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // best-effort en pre-scan
		}
		if p == root {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if ignore != nil && ignore(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				stamps[rel] = FileStamp{
					Size:    info.Size(),
					ModTime: info.ModTime(),
					Mode:    info.Mode(),
				}
			}
		}
		return nil
	})
	return stamps, err
}

// BuildManifest construye el FileManifest y el fichero SHA256SUMS estándar
// leyendo en streaming cada archivo del árbol. Si pre != nil y un archivo
// cambió respecto al pre-escaneo, intenta leer la versión capturada mediante
// fallbackReader (p. ej. `kopia show`) para que el hash refleje exactamente
// lo almacenado en el snapshot.
func BuildManifest(
	ctx context.Context,
	root string,
	pre map[string]FileStamp,
	ignore func(rel string, isDir bool) bool,
	fallbackReader func(rel string) (io.ReadCloser, error),
) (*FileManifest, []byte, error) {
	infoRoot, err := os.Lstat(root)
	if err != nil {
		return nil, nil, fmt.Errorf("stat origen %s: %w", root, err)
	}

	m := &FileManifest{
		SchemaVersion: SchemaVersion,
		RootPath:      root,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
	}

	// Caso especial: la ruta origen es un único fichero regular.
	if !infoRoot.IsDir() {
		name := filepath.Base(root)
		sum, size, mutated, err := hashRegularWithFallback(ctx, root, name, pre, infoRoot, fallbackReader)
		if err != nil {
			return nil, nil, err
		}
		m.Entries = []Entry{{
			Path:                name,
			Type:                TypeFile,
			Size:                size,
			SHA256:              sum,
			Mode:                fmt.Sprintf("%04o", infoRoot.Mode().Perm()),
			MutatedDuringBackup: mutated,
		}}
		m.FilesCount = 1
		m.BytesTotal = size
		if mutated {
			m.HotFilesCount = 1
		}
		m.RootSHA256 = computeRootSHA256(m.Entries)
		return m, FormatSHA256Sums(m), nil
	}

	var entries []Entry
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil {
			return werr
		}
		if p == root {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if ignore != nil && ignore(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		info, ierr := os.Lstat(p)
		if ierr != nil {
			return ierr
		}
		modeStr := fmt.Sprintf("%04o", info.Mode().Perm())

		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, lerr := os.Readlink(p)
			if lerr != nil {
				return fmt.Errorf("readlink %s: %w", rel, lerr)
			}
			entries = append(entries, Entry{
				Path:       rel,
				Type:       TypeSymlink,
				LinkTarget: filepath.ToSlash(target),
				Mode:       modeStr,
			})
			m.SymlinksCount++
		case info.IsDir():
			entries = append(entries, Entry{
				Path: rel,
				Type: TypeDir,
				Mode: modeStr,
			})
			m.DirsCount++
		case info.Mode().IsRegular():
			sum, size, mutated, herr := hashRegularWithFallback(ctx, p, rel, pre, info, fallbackReader)
			if herr != nil {
				return herr
			}
			entries = append(entries, Entry{
				Path:                rel,
				Type:                TypeFile,
				Size:                size,
				SHA256:              sum,
				Mode:                modeStr,
				MutatedDuringBackup: mutated,
			})
			m.FilesCount++
			m.BytesTotal += size
			if mutated {
				m.HotFilesCount++
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})
	m.Entries = entries
	m.RootSHA256 = computeRootSHA256(entries)
	return m, FormatSHA256Sums(m), nil
}

func hashRegularWithFallback(
	ctx context.Context,
	fullPath, rel string,
	pre map[string]FileStamp,
	cur fs.FileInfo,
	fallbackReader func(rel string) (io.ReadCloser, error),
) (string, int64, bool, error) {
	mutated := false
	if pre != nil {
		if prev, ok := pre[rel]; ok {
			if prev.Size != cur.Size() || !prev.ModTime.Equal(cur.ModTime()) {
				mutated = true
			}
		} else {
			mutated = true
		}
	}
	if mutated && fallbackReader != nil {
		if rc, err := fallbackReader(rel); err == nil {
			defer rc.Close()
			sum, size, herr := hashReader(ctx, rc)
			if herr == nil {
				return sum, size, true, nil
			}
		}
	}
	sum, size, err := hashFile(ctx, fullPath, false)
	if err != nil {
		return "", 0, mutated, fmt.Errorf("hash %s: %w", rel, err)
	}
	return sum, size, mutated, nil
}

func hashFile(ctx context.Context, path string, dropCache bool) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	if dropCache {
		if st, serr := f.Stat(); serr == nil && st.Size() > 0 {
			DropFileCache(f, 0, st.Size())
		}
	}
	return hashReader(ctx, f)
}

func hashReader(ctx context.Context, r io.Reader) (string, int64, error) {
	h := sha256.New()
	buf := make([]byte, 256<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return "", total, err
		}
		n, err := r.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			total += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", total, err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

// computeRootSHA256 calcula una huella determinista del árbol completo a partir
// de las entradas ordenadas (tipo, ruta, tamaño, sha256 o destino de symlink).
func computeRootSHA256(entries []Entry) string {
	h := sha256.New()
	for _, e := range entries {
		switch e.Type {
		case TypeFile:
			fmt.Fprintf(h, "F\t%s\t%d\t%s\n", e.Path, e.Size, e.SHA256)
		case TypeDir:
			fmt.Fprintf(h, "D\t%s\n", e.Path)
		case TypeSymlink:
			fmt.Fprintf(h, "L\t%s\t%s\n", e.Path, e.LinkTarget)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// FormatSHA256Sums genera un fichero compatible con `sha256sum -c` / `shasum -a 256 -c`.
func FormatSHA256Sums(m *FileManifest) []byte {
	var b bytes.Buffer
	for _, e := range m.Entries {
		if e.Type != TypeFile {
			continue
		}
		// Formato estándar GNU: "<hex>  <ruta>" (dos espacios, modo binario).
		fmt.Fprintf(&b, "%s  %s\n", e.SHA256, e.Path)
	}
	return b.Bytes()
}

// ParseSHA256Sums parsea un fichero SHA256SUMS estándar en un mapa ruta → hex.
func ParseSHA256Sums(data []byte) (map[string]string, error) {
	out := make(map[string]string)
	sc := bufio.NewScanner(bytes.NewReader(data))
	// Líneas con rutas largas
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(line) < 67 || (line[64] != ' ' && line[64] != '\t') {
			return nil, fmt.Errorf("línea %d inválida en SHA256SUMS", lineNo)
		}
		sum := strings.ToLower(line[:64])
		path := strings.TrimLeft(line[65:], " *")
		out[path] = sum
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// VerifyDirectory verifica bit a bit que el contenido restaurado en destRoot
// coincide exactamente con el manifiesto m. Si itemsFilter tiene rutas relativas,
// solo comprueba las entradas que coinciden o cuelgan de esos prefijos.
// Para archivos regulares, fuerza DropFileCache antes de releerlos desde disco.
func VerifyDirectory(
	ctx context.Context,
	destRoot string,
	m *FileManifest,
	itemsFilter []string,
	progress func(done, total int64),
) (*VerifyReport, error) {
	if m == nil {
		return nil, fmt.Errorf("manifiesto de integridad vacío")
	}
	rep := &VerifyReport{RootSHA256: m.RootSHA256}
	infoDest, err := os.Lstat(destRoot)
	if err != nil {
		return rep, fmt.Errorf("destino restaurado inaccesible (%s): %w", destRoot, err)
	}

	// Caso fichero único restaurado directamente a destRoot.
	if !infoDest.IsDir() && len(m.Entries) == 1 && m.Entries[0].Type == TypeFile {
		e := m.Entries[0]
		if err := verifyOneFile(ctx, destRoot, e); err != nil {
			return rep, err
		}
		rep.FilesChecked = 1
		rep.BytesChecked = e.Size
		if progress != nil {
			progress(e.Size, m.BytesTotal)
		}
		return rep, nil
	}

	var doneBytes int64
	for _, e := range m.Entries {
		if ctx.Err() != nil {
			return rep, ctx.Err()
		}
		if !matchesFilter(e.Path, itemsFilter) {
			continue
		}
		if filepath.IsAbs(e.Path) || strings.ContainsRune(e.Path, 0) {
			return rep, fmt.Errorf("ruta no segura en manifiesto: %q", e.Path)
		}
		target := filepath.Join(destRoot, filepath.FromSlash(e.Path))
		relCheck, rerr := filepath.Rel(destRoot, target)
		if rerr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
			return rep, fmt.Errorf("ruta fuera del destino en manifiesto: %q", e.Path)
		}
		switch e.Type {
		case TypeDir:
			fi, serr := os.Lstat(target)
			if serr != nil {
				return rep, fmt.Errorf("directorio ausente tras restaurar: %s (%w)", e.Path, serr)
			}
			if !fi.IsDir() {
				return rep, fmt.Errorf("se esperaba directorio en %s", e.Path)
			}
			rep.DirsChecked++
		case TypeSymlink:
			got, lerr := os.Readlink(target)
			if lerr != nil {
				return rep, fmt.Errorf("enlace simbólico ausente tras restaurar: %s (%w)", e.Path, lerr)
			}
			if filepath.ToSlash(got) != e.LinkTarget {
				return rep, fmt.Errorf("enlace simbólico %s apunta a %q, esperaba %q", e.Path, got, e.LinkTarget)
			}
			rep.SymlinksChecked++
		case TypeFile:
			if err := verifyOneFile(ctx, target, e); err != nil {
				return rep, err
			}
			rep.FilesChecked++
			rep.BytesChecked += e.Size
			doneBytes += e.Size
			if progress != nil {
				progress(doneBytes, m.BytesTotal)
			}
		}
	}
	return rep, nil
}

func verifyOneFile(ctx context.Context, fullPath string, e Entry) error {
	fi, err := os.Lstat(fullPath)
	if err != nil {
		return fmt.Errorf("archivo ausente tras restaurar: %s (%w)", e.Path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("se esperaba archivo regular en %s", e.Path)
	}
	if fi.Size() != e.Size {
		return fmt.Errorf("tamaño distinto en %s: restaurado %d bytes, esperaba %d", e.Path, fi.Size(), e.Size)
	}
	got, _, err := hashFile(ctx, fullPath, true)
	if err != nil {
		return fmt.Errorf("lectura de verificación en %s: %w", e.Path, err)
	}
	if !strings.EqualFold(got, e.SHA256) {
		return fmt.Errorf("SHA-256 no coincide en %s: obtenido %s, esperaba %s", e.Path, got, e.SHA256)
	}
	return nil
}

func matchesFilter(rel string, items []string) bool {
	if len(items) == 0 {
		return true
	}
	for _, it := range items {
		it = strings.Trim(filepath.ToSlash(it), "/")
		if it == "" {
			return true
		}
		if rel == it || strings.HasPrefix(rel, it+"/") {
			return true
		}
	}
	return false
}

// Marshal serializa el FileManifest en JSON legible.
func (m *FileManifest) Marshal() ([]byte, error) {
	return json.MarshalIndent(m, "", "  ")
}

// UnmarshalFileManifest deserializa y valida un FileManifest.
func UnmarshalFileManifest(data []byte) (*FileManifest, error) {
	var m FileManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("schema_version de integridad no soportada: %d", m.SchemaVersion)
	}
	return &m, nil
}
