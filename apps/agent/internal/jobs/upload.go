// Destino de subida compartido por los motores de imagen y de VMs: bucket
// S3 (minio-go) o ruta física local, prefijo por namespace, reanudación
// incremental (listado de objetos existentes) y Object Lock opcional (solo
// aplica en S3; en filesystem la retención la gestiona la política del repo).
package jobs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/juansoler/bdr/packages/contracts"

	smb2 "github.com/cloudsoda/go-smb2"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// uploadDest es el destino de los objetos de una captura (imagen o VM):
// bucket S3 del destino de almacenamiento o directorio en una ruta física.
type uploadDest interface {
	// Prefix devuelve el prefijo de claves del namespace, con barra final
	// ("image/" | "vm/", opcionalmente bajo el prefijo del destino).
	Prefix() string
	// ExistingStats devuelve cuántos objetos de datos (sin manifiestos) y bytes
	// había ya en Prefix() al abrir el destino (para informar de reanudación).
	ExistingStats() (objects int, bytes int64)
	// putSegment sube un segmento si no existe ya (reanudación incremental).
	// Devuelve la clave del blob (la propia o una existente con idéntico
	// SHA-256 y tamaño bajo Prefix) y reused=true si se omitió la subida.
	putSegment(ctx context.Context, key string, data []byte, now time.Time) (blobKey string, reused bool, err error)
	// putRaw sube un objeto arbitrario (manifiestos) siempre.
	putRaw(ctx context.Context, key string, data []byte, now time.Time) error
	// getManifest descarga y parsea un objeto manifiesto.
	getManifest(ctx context.Context, key string) ([]byte, error)
	// openObject abre un objeto para lectura (restauración).
	openObject(ctx context.Context, key string) (io.ReadCloser, error)
	// listManifestKeys lista todas las claves manifest-*.json disponibles en el destino (modo Break-Glass).
	listManifestKeys(ctx context.Context) ([]string, error)
}

// newUploadDest prepara el destino para un namespace ("image" | "vm" | "lxc")
// según el tipo de repo de las credenciales: S3 directo, ruta física local o
// compartida SMB. Machine y date (ya normalizados con sanitizeMachine y
// dateFormat) estructuran el destino como
// backup/<máquina>/<fecha>/<namespace>/; si llegan vacíos (restauraciones,
// que leen por clave completa) el prefijo queda como siempre.
func newUploadDest(ctx context.Context, creds *contracts.RepositoryCredentials, ns string,
	machine, date string, retentionDays int) (uploadDest, error) {
	return newUploadDestWithResume(ctx, creds, ns, machine, date, "", retentionDays)
}

// newUploadDestWithResume permite fijar resumePrefix (dest_prefix de un intento
// previo incompleto) para continuar exactamente en la misma carpeta aunque haya
// cambiado el día UTC entre el fallo y el reintento.
func newUploadDestWithResume(ctx context.Context, creds *contracts.RepositoryCredentials, ns string,
	machine, date, resumePrefix string, retentionDays int) (uploadDest, error) {
	if creds == nil {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: "this operation requires a storage target (choose a target in the plan or the action)"}
	}
	switch creds.Kind {
	case contracts.RepoKindFilesystem:
		if contracts.IsSMBPath(creds.Path) {
			return newSMBUploadDestWithResume(ctx, creds, ns, machine, date, resumePrefix)
		}
		return newFSUploadDestWithResume(creds, ns, machine, date, resumePrefix)
	case contracts.RepoKindS3, "":
		return newS3UploadDestWithResume(ctx, creds, ns, machine, date, resumePrefix, retentionDays)
	default:
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: "the target does not support direct image/VM/LXC upload (type " + creds.Kind + ")"}
	}
}

func uploadPrefix(creds *contracts.RepositoryCredentials, ns, machine, date string) string {
	parts := []string{}
	if creds != nil {
		if p := strings.Trim(creds.Prefix, "/"); p != "" {
			parts = append(parts, p)
		}
	}
	if machine != "" && date != "" {
		parts = append(parts, backupRoot, machine, date)
	}
	parts = append(parts, ns)
	return strings.Join(parts, "/") + "/"
}

// resolveUploadPrefix valida resumePrefix (si se indicó al reintentar un job) y
// lo devuelve con barra final; en caso contrario construye el prefijo normal
// para machine/date.
func resolveUploadPrefix(creds *contracts.RepositoryCredentials, ns, machine, date, resumePrefix string) string {
	if rp := strings.Trim(resumePrefix, "/"); rp != "" {
		if _, err := fsKeyPath("/", rp); err == nil && (rp == ns || strings.HasSuffix(rp, "/"+ns)) {
			credPfx := ""
			if creds != nil {
				credPfx = strings.Trim(creds.Prefix, "/")
			}
			if credPfx == "" || strings.HasPrefix(rp, credPfx+"/") {
				return rp + "/"
			}
		}
	}
	return uploadPrefix(creds, ns, machine, date)
}

// existingIndex indexa los objetos ya presentes en el destino por clave exacta
// y por (tamaño, SHA-256) dentro de prefix para reutilizar segmentos en
// reintentos sin volver a transferirlos.
type existingIndex struct {
	prefix string
	byKey  map[string]int64
	byHash map[string]string
	count  int
	bytes  int64
}

func newExistingIndex(prefix string, sizes map[string]int64) *existingIndex {
	idx := &existingIndex{
		prefix: prefix,
		byKey:  make(map[string]int64, len(sizes)),
		byHash: make(map[string]string, len(sizes)),
	}
	for k, sz := range sizes {
		idx.byKey[k] = sz
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		base := path.Base(k)
		if strings.HasPrefix(base, "manifest-") && strings.HasSuffix(base, ".json") {
			continue
		}
		idx.count++
		if sz > 0 {
			idx.bytes += sz
		}
		if h := extractSegmentSHA256(base); h != "" && sz > 0 {
			idx.byHash[fmt.Sprintf("%d:%s", sz, h)] = k
		}
	}
	return idx
}

func (idx *existingIndex) lookup(key string, size int64) (string, bool) {
	if idx == nil {
		return "", false
	}
	if _, ok := idx.byKey[key]; ok {
		return key, true
	}
	if h := extractSegmentSHA256(path.Base(key)); h != "" && size > 0 {
		if prev, ok := idx.byHash[fmt.Sprintf("%d:%s", size, h)]; ok {
			return prev, true
		}
	}
	return "", false
}

func (idx *existingIndex) record(key string, size int64) {
	if idx == nil {
		return
	}
	idx.byKey[key] = size
	if strings.HasPrefix(key, idx.prefix) && size > 0 {
		if h := extractSegmentSHA256(path.Base(key)); h != "" {
			hk := fmt.Sprintf("%d:%s", size, h)
			if _, ok := idx.byHash[hk]; !ok {
				idx.byHash[hk] = key
			}
		}
	}
}

func extractSegmentSHA256(base string) string {
	i := strings.LastIndexByte(base, '-')
	if i < 0 || len(base)-(i+1) != 64 {
		return ""
	}
	h := base[i+1:]
	for j := 0; j < len(h); j++ {
		c := h[j]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return ""
		}
	}
	return strings.ToLower(h)
}

// fsKeyPath resuelve la ruta local de una clave y rechaza recorridos de
// directorio (.., /absoluta) para no salir del destino.
func fsKeyPath(root, key string) (string, error) {
	if key == "" || strings.HasPrefix(key, "/") || strings.ContainsRune(key, 0) {
		return "", fmt.Errorf("invalid object key: %q", key)
	}
	for _, part := range strings.Split(key, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("invalid object key: %q", key)
		}
	}
	return filepath.Join(root, filepath.FromSlash(key)), nil
}

// --- Destino filesystem (ruta física) ---

type fsUploadDest struct {
	root     string // ruta base del destino
	prefix   string // con barra final
	existing *existingIndex
}

func newFSUploadDest(creds *contracts.RepositoryCredentials, ns, machine, date string) (*fsUploadDest, error) {
	return newFSUploadDestWithResume(creds, ns, machine, date, "")
}

func newFSUploadDestWithResume(creds *contracts.RepositoryCredentials, ns, machine, date, resumePrefix string) (*fsUploadDest, error) {
	if creds.Path == "" {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: "the target credentials do not include the physical path"}
	}
	root := filepath.Clean(creds.Path)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: "prepare the target path: " + err.Error()}
	}
	prefix := resolveUploadPrefix(creds, ns, machine, date, resumePrefix)
	sizes, err := listFSKeySizes(root, prefix)
	if err != nil {
		return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: "list target: " + err.Error()}
	}
	return &fsUploadDest{root: root, prefix: prefix, existing: newExistingIndex(prefix, sizes)}, nil
}

// listFSKeySizes recorre la subcarpeta de prefix dentro de root y devuelve las
// claves existentes con su tamaño en bytes. Si aún no existe, devuelve vacío.
func listFSKeySizes(root, prefix string) (map[string]int64, error) {
	out := map[string]int64{}
	scanDir := root
	if trimmed := strings.Trim(prefix, "/"); trimmed != "" {
		if p, err := fsKeyPath(root, trimmed); err == nil {
			scanDir = p
		}
	}
	err := filepath.WalkDir(scanDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return rerr
		}
		var sz int64
		if fi, ierr := d.Info(); ierr == nil {
			sz = fi.Size()
		}
		out[filepath.ToSlash(rel)] = sz
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// listFSKeys recorre el árbol completo del destino y devuelve las claves existentes.
func listFSKeys(root string) (map[string]bool, error) {
	sizes, err := listFSKeySizes(root, "")
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(sizes))
	for k := range sizes {
		out[k] = true
	}
	return out, nil
}

func (u *fsUploadDest) Prefix() string { return u.prefix }

func (u *fsUploadDest) ExistingStats() (int, int64) {
	if u.existing == nil {
		return 0, 0
	}
	return u.existing.count, u.existing.bytes
}

// putSegment escribe el segmento si no existe ya (reanudación incremental).
func (u *fsUploadDest) putSegment(ctx context.Context, key string, data []byte, now time.Time) (string, bool, error) {
	if existingKey, ok := u.existing.lookup(key, int64(len(data))); ok {
		return existingKey, true, nil
	}
	if err := u.writeFS(key, data); err != nil {
		return "", false, err
	}
	u.existing.record(key, int64(len(data)))
	return key, false, nil
}

func (u *fsUploadDest) putRaw(ctx context.Context, key string, data []byte, now time.Time) error {
	return u.writeFS(key, data)
}

// writeFS escribe un objeto en la ruta de forma atómica (temporal + rename):
// evita ficheros a medias si el job muere en mitad de la escritura.
func (u *fsUploadDest) writeFS(key string, data []byte) error {
	p, err := fsKeyPath(u.root, key)
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".bdr-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (u *fsUploadDest) getManifest(ctx context.Context, key string) ([]byte, error) {
	p, err := fsKeyPath(u.root, key)
	if err != nil {
		return nil, fmt.Errorf("manifiesto: %w", err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("manifiesto: %w", err)
	}
	return data, nil
}

func (u *fsUploadDest) openObject(ctx context.Context, key string) (io.ReadCloser, error) {
	p, err := fsKeyPath(u.root, key)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

func (u *fsUploadDest) listManifestKeys(ctx context.Context) ([]string, error) {
	keys, err := listFSKeys(u.root)
	if err != nil {
		return nil, err
	}
	return filterManifestKeys(keys), nil
}

func filterManifestKeys(keys map[string]bool) []string {
	var out []string
	for k := range keys {
		base := path.Base(k)
		if strings.HasPrefix(base, "manifest-") && strings.HasSuffix(base, ".json") {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// --- Destino S3 (minio-go) ---

type s3UploadDest struct {
	mc         *minio.Client
	bucket     string
	rootPrefix string // prefijo raíz del destino (sin /image/)
	prefix     string // con barra final
	retain     bool
	retainDays int
	existing   *existingIndex
	// newClient crea un cliente S3 nuevo (misma configuración): los
	// reintentos lo usan para descartar conexiones keep-alive envenenadas.
	newClient func() (*minio.Client, error)
	// rec guarda el último error HTTP del backend para incluirlo en el
	// mensaje del panel.
	rec *s3Recorder
	// uploadMode recuerda el camino que acepta este destino para objetos
	// grandes y se escala cuando el backend rechaza uno con 400
	// InvalidRequest (Hetzner/Ceph rechaza el PUT simple). Los objetos
	// pequeños (manifiestos) no heredan el modo: prueban desde el principio.
	// Las subidas son secuenciales, así que no necesita sincronización.
	uploadMode int
}

// Modos de subida, de más simple a más compatible. El destino arranca en
// s3ModeSingle y escala al que funcione.
const (
	s3ModeSingle    = iota // PUT único con firma SigV4 del payload
	s3ModeUnsigned         // PUT único con UNSIGNED-PAYLOAD (sin aws-chunked)
	s3ModeMD5              // PUT único con Content-MD5 (algunos Ceph lo exigen)
	s3ModeMultipart        // multipart manual (1 parte para objetos pequeños)
)

// s3ModeNames son los nombres de los modos para los mensajes de error.
var s3ModeNames = [...]string{"put", "put-sin-firma", "put-md5", "multipart"}

// s3RetryDelay es la espera base entre reintentos de subida (crece con el
// intento). Variable para que los tests no esperen.
var s3RetryDelay = 3 * time.Second

// s3PutAttemptTimeout acota cada intento individual de subida S3 para que una
// conexión colgada se descarte y reintente con cliente nuevo, sin imponer un
// tope global de reloj al job completo (que puede durar más de 24 h).
var s3PutAttemptTimeout = 15 * time.Minute

// multipartPartSize es el tamaño de parte del multipart manual: 8 MiB está
// por debajo de cualquier límite de PUT observado en los backends Ceph de
// proveedor.
const multipartPartSize = 8 << 20

// s3Recorder guarda el último error HTTP del backend. Ceph RGW (Hetzner
// Object Storage) devuelve 400 InvalidRequest con Message vacío y sin pistas;
// el cuerpo XML de la respuesta, el tamaño de la petición y los headers que
// envió el cliente son lo único que permite saber por qué rechaza.
type s3Recorder struct {
	mu     sync.Mutex
	detail string
}

func (r *s3Recorder) reset() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.detail = ""
	r.mu.Unlock()
}

func (r *s3Recorder) set(s string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.detail = s
	r.mu.Unlock()
}

func (r *s3Recorder) get() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.detail
}

// s3RecordTransport anota las peticiones que el backend rechaza (4xx/5xx).
type s3RecordTransport struct {
	base     http.RoundTripper
	recorder *s3Recorder
}

// s3DumpHeaders son los headers que explican un rechazo de PUT en Ceph RGW.
var s3DumpHeaders = []string{
	"Content-Type", "Content-MD5", "x-amz-content-sha256", "x-amz-sdk-checksum-algorithm",
	"x-amz-checksum-crc32", "x-amz-checksum-crc32c", "x-amz-checksum-sha256",
	"x-amz-object-lock-mode", "x-amz-object-lock-retain-until-date", "x-amz-trailer",
	"Transfer-Encoding", "Expect",
}

func (t *s3RecordTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode < 400 {
		return resp, err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))

	var b strings.Builder
	fmt.Fprintf(&b, "%s %s → %d", req.Method, s3SafeURI(req.URL), resp.StatusCode)
	if req.ContentLength > 0 {
		fmt.Fprintf(&b, "; Content-Length=%d", req.ContentLength)
	}
	for _, h := range s3DumpHeaders {
		if v := req.Header.Get(h); v != "" {
			fmt.Fprintf(&b, "; %s=%s", h, v)
		}
	}
	if id := resp.Header.Get("x-amz-request-id"); id != "" {
		fmt.Fprintf(&b, "; request-id=%s", id)
	}
	if msg := strings.TrimSpace(strings.Join(strings.Fields(string(body)), " ")); msg != "" {
		if r := []rune(msg); len(r) > 400 {
			msg = string(r[:400]) + "…"
		}
		fmt.Fprintf(&b, "; respuesta=%s", msg)
	}
	t.recorder.set(b.String())
	return resp, nil
}

// s3SafeURI devuelve path?query sin los parámetros de firma (el Authorization
// nunca se registra).
func s3SafeURI(u *url.URL) string {
	if u == nil {
		return ""
	}
	q := u.Query()
	for k := range q {
		if strings.HasPrefix(k, "X-Amz-") {
			q.Del(k)
		}
	}
	c := url.URL{Path: u.Path, RawQuery: q.Encode()}
	return c.RequestURI()
}

func newS3UploadDest(ctx context.Context, creds *contracts.RepositoryCredentials, ns string,
	machine, date string, retentionDays int) (*s3UploadDest, error) {
	return newS3UploadDestWithResume(ctx, creds, ns, machine, date, "", retentionDays)
}

func newS3UploadDestWithResume(ctx context.Context, creds *contracts.RepositoryCredentials, ns string,
	machine, date, resumePrefix string, retentionDays int) (*s3UploadDest, error) {
	if creds.Endpoint == "" || creds.Bucket == "" {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: "the S3 target credentials do not include an endpoint or bucket"}
	}
	region := creds.Region
	if region == "" {
		region = contracts.DetectS3Region(creds.Endpoint)
	}
	rec := &s3Recorder{}
	clientFactory := func() (*minio.Client, error) {
		base, terr := minio.DefaultTransport(!creds.NoTLS)
		if terr != nil {
			return nil, terr
		}
		// El CompleteMultipartUpload de Ceph RGW puede tardar más de 60 s
		// bajo carga. Con el timeout de cabecera por defecto el cliente
		// corta, minio-go reintenta el POST (cuerpo re-encaminable) y Ceph
		// rechaza el duplicado con "This multipart completion is already in
		// progress": dar tiempo a que el primer complete termine. El contexto
		// del job sigue acotando el conjunto.
		base.ResponseHeaderTimeout = 10 * time.Minute
		return minio.New(creds.Endpoint, &minio.Options{
			Creds:        credentials.NewStaticV4(creds.AccessKey, creds.SecretKey, ""),
			Secure:       !creds.NoTLS,
			Region:       region,
			BucketLookup: minio.BucketLookupPath,
			Transport:    &s3RecordTransport{base: base, recorder: rec},
		})
	}
	mc, err := clientFactory()
	if err != nil {
		return nil, &CodeError{Code: "E_VALIDATION", Message: "invalid target endpoint"}
	}
	prefix := resolveUploadPrefix(creds, ns, machine, date, resumePrefix)
	sizes, err := listKeySizes(ctx, mc, creds.Bucket, prefix)
	if err != nil {
		return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: "list target: " + s3ErrDetail(err)}
	}
	return &s3UploadDest{
		mc: mc, bucket: creds.Bucket, rootPrefix: strings.Trim(creds.Prefix, "/"), prefix: prefix,
		retain: retentionDays > 0, retainDays: retentionDays, existing: newExistingIndex(prefix, sizes),
		newClient: clientFactory, rec: rec,
	}, nil
}

func listKeySizes(ctx context.Context, mc *minio.Client, bucket, prefix string) (map[string]int64, error) {
	out := map[string]int64{}
	objects := mc.ListObjects(ctx, bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true})
	for obj := range objects {
		if obj.Err != nil {
			return nil, obj.Err
		}
		out[obj.Key] = obj.Size
	}
	return out, nil
}

func listKeys(ctx context.Context, mc *minio.Client, bucket, prefix string) (map[string]bool, error) {
	sizes, err := listKeySizes(ctx, mc, bucket, prefix)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(sizes))
	for k := range sizes {
		out[k] = true
	}
	return out, nil
}

func (u *s3UploadDest) Prefix() string { return u.prefix }

func (u *s3UploadDest) ExistingStats() (int, int64) {
	if u.existing == nil {
		return 0, 0
	}
	return u.existing.count, u.existing.bytes
}

// putOpts aplica Object Lock GOVERNANCE si el destino lo pide y parte de
// un PUT único (sin multipart). putOnce ajusta DisableMultipart, PartSize y
// los checksums según el camino elegido.
func (u *s3UploadDest) putOpts(now time.Time) minio.PutObjectOptions {
	opts := minio.PutObjectOptions{DisableMultipart: true}
	if u.retain {
		opts.Mode = minio.Governance
		opts.RetainUntilDate = now.UTC().AddDate(0, 0, u.retainDays)
	}
	return opts
}

// esRetryableS3 decide si un error de la API S3 admite reintentar la
// subida: siempre los de transporte (sin ErrorResponse) y los 5xx; además
// los 400 InvalidRequest sin mensaje que emiten de forma esporádica los
// backends Ceph de proveedores como Hetzner Object Storage bajo carga
// (documentado: sus guías piden reintentar en el cliente). El RequestID no
// se usa para filtrar: S3 siempre lo asigna, el fallo flaky trae el código
// con Message vacío.
func esRetryableS3(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var resp minio.ErrorResponse
	if !errors.As(err, &resp) {
		return true // fallo de transporte (conexión, TLS, timeout…)
	}
	if resp.StatusCode >= 500 {
		return true
	}
	switch resp.Code {
	case "SlowDown", "InternalError", "ServiceUnavailable", "RequestTimeout":
		return true
	case "InvalidRequest":
		return resp.Message == ""
	}
	return false
}

// putObject sube un objeto al destino S3 y escala de estrategia cuando el
// backend la rechaza con 400 InvalidRequest. Hetzner Object Storage (Ceph
// RGW) rechaza el PUT simple —también para objetos pequeños y runs dispersos
// de 4 MiB— mientras el ciclo multipart sí funciona. El orden es:
// PUT único firmado → PUT con UNSIGNED-PAYLOAD → PUT con Content-MD5 →
// multipart manual (una sola parte para objetos ≤ 8 MiB, que minio-go no
// enviaría por multipart por sí solo).
//
// Todos los objetos no vacíos (segmentos de 16 MiB, runs dispersos de 4 MiB y
// manifiestos) reutilizan y fijan uploadMode en cuanto un camino funciona,
// evitando repetir los PUT simples rechazados (y sus esperas de reintento) en
// cada run disperso. Si un modo heredado (> s3ModeSingle) fallase con
// InvalidRequest en un objeto posterior, se prueban también los modos previos.
func (u *s3UploadDest) putObject(ctx context.Context, key string, data []byte, now time.Time) error {
	start := u.uploadMode
	if len(data) == 0 {
		start = s3ModeSingle
	}
	order := make([]int, 0, s3ModeMultipart+1)
	for mode := start; mode <= s3ModeMultipart; mode++ {
		if len(data) == 0 && mode == s3ModeMultipart {
			continue
		}
		order = append(order, mode)
	}
	for mode := s3ModeSingle; mode < start; mode++ {
		order = append(order, mode)
	}

	var probados []string
	for _, mode := range order {
		err := u.putObjectRetries(ctx, key, data, now, mode)
		if err == nil {
			if len(data) > 0 {
				u.uploadMode = mode
			}
			return nil
		}
		if ctx.Err() != nil {
			return u.uploadErr(key, data, s3ModeNames[mode]+": "+s3ErrDetail(ctx.Err()))
		}
		if !esInvalidRequest(err) {
			return u.uploadErr(key, data, s3ModeNames[mode]+": "+s3ErrDetail(err))
		}
		probados = append(probados, s3ModeNames[mode])
	}
	return u.uploadErr(key, data,
		"no accepted path ("+strings.Join(probados, ", ")+")")
}

// uploadErr compone el mensaje de error de una subida: objeto, tamaño, la
// última respuesta del backend (cuerpo XML y headers, lo que de verdad
// explica el rechazo) y qué caminos se probaron. La respuesta va primero
// porque el panel recorta los errores largos por el final.
func (u *s3UploadDest) uploadErr(key string, data []byte, causa string) error {
	detalle := ""
	if d := u.rec.get(); d != "" {
		detalle = "backend response: " + d + "; "
	}
	return fmt.Errorf("%s (%s): %s%s", s3KeyName(key), humanBytes(int64(len(data))), detalle, causa)
}

// putObjectRetries ejecuta la subida en el modo indicado con reintentos y
// espera creciente: el PUT es idempotente (clave y contenido fijos), así que
// reintentar no puede dejar objetos duplicados ni corruptos. Cada reintento
// usa un CLIENTE S3 NUEVO: una conexión keep-alive envenenada (NAT, proxy o
// front sobrecargado) falla siempre con el mismo 400, y reintentar sobre la
// misma conexión hereda el fallo.
func (u *s3UploadDest) putObjectRetries(ctx context.Context, key string, data []byte, now time.Time, mode int) error {
	var lastErr error
	for intento := 0; intento < 4; intento++ {
		if intento > 0 {
			if u.newClient != nil {
				if nc, cerr := u.newClient(); cerr == nil {
					u.mc = nc
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(intento) * s3RetryDelay):
			}
		}
		u.rec.reset()
		attemptCtx, cancel := context.WithTimeout(ctx, s3PutAttemptTimeout)
		err := u.putOnce(attemptCtx, key, data, now, mode)
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !esRetryableS3(err) {
			return err
		}
		lastErr = err
	}
	return lastErr
}

// putOnce hace una sola subida en el modo indicado.
func (u *s3UploadDest) putOnce(ctx context.Context, key string, data []byte, now time.Time, mode int) error {
	opts := u.putOpts(now)
	switch mode {
	case s3ModeUnsigned:
		opts.DisableMultipart = true
		opts.DisableContentSha256 = true
	case s3ModeMD5:
		opts.DisableMultipart = true
		opts.SendContentMd5 = true
	case s3ModeMultipart:
		return u.putMultipartOnce(ctx, key, data, now, opts)
	default:
		opts.DisableMultipart = true
	}
	_, err := u.mc.PutObject(ctx, u.bucket, key, bytes.NewReader(data),
		int64(len(data)), opts)
	return err
}

// putMultipartOnce sube el objeto con el ciclo multipart manual
// (initiate → partes de 8 MiB → complete). Los objetos pequeños van como una
// única parte: es válido mientras solo la última parte pueda ser menor de
// 5 MiB, y evita el PUT simple que los backends Ceph de Hetzner rechazan.
func (u *s3UploadDest) putMultipartOnce(ctx context.Context, key string, data []byte, now time.Time, opts minio.PutObjectOptions) error {
	core := minio.Core{Client: u.mc}
	uploadID, err := core.NewMultipartUpload(ctx, u.bucket, key, opts)
	if err != nil {
		return err
	}
	// fail aborta el multipart y reporta la causa. Si el abort también falla
	// (Ceph rechaza el DELETE mientras el complete anterior sigue en marcha)
	// se advierte: puede quedar un upload huérfano ocupando en el bucket.
	fail := func(causa error) error {
		if aerr := core.AbortMultipartUpload(context.WithoutCancel(ctx), u.bucket, key, uploadID); aerr != nil {
			return fmt.Errorf("%w (multipart abort also failed: %v; an orphaned upload may remain)",
				causa, aerr)
		}
		return causa
	}

	partSize := int(multipartPartSize)
	var parts []minio.CompletePart
	partNumber := 1
	for off := 0; ; {
		end := off + partSize
		if end > len(data) {
			end = len(data)
		}
		chunk := data[off:end]
		part, perr := core.PutObjectPart(ctx, u.bucket, key, uploadID, partNumber,
			bytes.NewReader(chunk), int64(len(chunk)), minio.PutObjectPartOptions{})
		if perr != nil {
			return fail(perr)
		}
		parts = append(parts, minio.CompletePart{PartNumber: partNumber, ETag: part.ETag})
		partNumber++
		if end >= len(data) {
			break
		}
		off = end
	}
	// Un objeto vacío no puede ir multipart: no hay parte que subir.
	if len(parts) == 0 {
		return fail(fmt.Errorf("empty object does not support multipart"))
	}
	if _, cerr := core.CompleteMultipartUpload(ctx, u.bucket, key, uploadID, parts, opts); cerr != nil {
		// Carrera conocida de Ceph RGW: si la respuesta del complete se
		// pierde, el SDK reintenta el POST (cuerpo re-encaminable) y Ceph
		// rechaza el duplicado con 500 "This multipart completion is already
		// in progress" mientras el primero termina en segundo plano. La
		// clave es dirección de contenido (lleva el SHA-256), así que basta
		// con comprobar que el objeto existe con el tamaño esperado.
		if u.waitUploaded(ctx, key, int64(len(data))) {
			return nil
		}
		return fail(cerr)
	}
	return nil
}

// s3CompletePollDelay y s3CompletePollTries controlan la comprobación del
// objeto tras un complete fallido. Variables para que los tests no esperen.
var (
	s3CompletePollDelay = 5 * time.Second
	s3CompletePollTries = 6
)

// waitUploaded espera a que el objeto exista con el tamaño esperado tras un
// CompleteMultipartUpload fallido. Ceph RGW materializa el objeto aunque la
// respuesta del complete se pierda o se rechace un complete duplicado, pero
// puede tardar unos segundos en hacerlo visible.
func (u *s3UploadDest) waitUploaded(ctx context.Context, key string, size int64) bool {
	for intento := 0; intento < s3CompletePollTries; intento++ {
		if intento > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(s3CompletePollDelay):
			}
		}
		info, err := u.mc.StatObject(ctx, u.bucket, key, minio.StatObjectOptions{})
		if err == nil && info.Size == size {
			return true
		}
	}
	return false
}

// esInvalidRequest indica si el error es un 400 InvalidRequest del backend
// (con o sin mensaje): el PUT único no es aceptado por este destino.
func esInvalidRequest(err error) bool {
	var resp minio.ErrorResponse
	if !errors.As(err, &resp) {
		return false
	}
	return resp.StatusCode == 400 && resp.Code == "InvalidRequest"
}

// s3KeyName devuelve el nombre final de una clave (sin el prefijo), para
// los mensajes de error del panel.
func s3KeyName(key string) string {
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		return key[i+1:]
	}
	return key
}

// isClockSkewErr detecta si el fallo de S3 o TLS se debe a un reloj local
// desincronizado (RequestTimeTooSkewed o certificado TLS aún no válido /
// caducado al arrancar desde la ISO sin NTP). Nunca debe activarse ante
// context.DeadlineExceeded ni errores de red ordinarios.
func isClockSkewErr(err error) bool {
	if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}
	var resp minio.ErrorResponse
	if errors.As(err, &resp) {
		msg := strings.ToLower(resp.Message)
		return resp.Code == "RequestTimeTooSkewed" ||
			strings.Contains(msg, "difference between the request time") ||
			strings.Contains(msg, "time is too skewed")
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "requesttimetooskewed") ||
		strings.Contains(msg, "difference between the request time") ||
		strings.Contains(msg, "time is too skewed") ||
		strings.Contains(msg, "not yet valid") ||
		strings.Contains(msg, "certificate has expired")
}

// s3ErrDetail describe un error de S3 con el código HTTP, mensaje y
// RequestID/HostID del backend, para diagnosticar fallos de implementaciones
// compatibles que devuelven mensajes vacíos. Si el rechazo es por desfase de
// reloj (RequestTimeTooSkewed) añade qué hacer: es el fallo típico al
// restaurar desde una ISO de rescate, que arranca sin cliente de hora.
func s3ErrDetail(err error) string {
	if err == nil {
		return ""
	}
	var resp minio.ErrorResponse
	if !errors.As(err, &resp) {
		if isClockSkewErr(err) {
			return withClockHint(err.Error())
		}
		return err.Error()
	}
	base := ""
	if resp.Message == "" {
		base = fmt.Sprintf("HTTP %d, code %s, empty message, request %q, host %q",
			resp.StatusCode, resp.Code, resp.RequestID, resp.HostID)
	} else {
		base = fmt.Sprintf("%v (HTTP %d, code %s, message %q, request %q, host %q)",
			err, resp.StatusCode, resp.Code, resp.Message, resp.RequestID, resp.HostID)
	}
	if isClockSkewErr(err) {
		return withClockHint(base)
	}
	return base
}

// withClockHint añade la explicación accionable del desfase de reloj.
func withClockHint(msg string) string {
	return msg + "\n  The machine clock differs from the S3 server by more than 15 min (signing uses local time)." +
		"\n  Synchronize it in the assistant (option 5) or with: ntpd -n -q -p pool.ntp.org"
}

// putSegment sube un segmento si no existe ya (reanudación incremental).
// Devuelve la clave del objeto y si fue reutilizado sin transferir.
func (u *s3UploadDest) putSegment(ctx context.Context, key string, data []byte, now time.Time) (string, bool, error) {
	if existingKey, ok := u.existing.lookup(key, int64(len(data))); ok {
		return existingKey, true, nil
	}
	if err := u.putObject(ctx, key, data, now); err != nil {
		return "", false, err
	}
	u.existing.record(key, int64(len(data)))
	return key, false, nil
}

// putRaw sube un objeto arbitrario (manifiestos) siempre.
func (u *s3UploadDest) putRaw(ctx context.Context, key string, data []byte, now time.Time) error {
	return u.putObject(ctx, key, data, now)
}

// getManifest descarga y parsea un objeto manifiesto.
func (u *s3UploadDest) getManifest(ctx context.Context, key string) ([]byte, error) {
	obj, err := u.mc.GetObject(ctx, u.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("manifiesto: %w", err)
	}
	defer obj.Close()
	data, err := io.ReadAll(obj)
	if err != nil {
		return nil, fmt.Errorf("manifiesto: %w", err)
	}
	return data, nil
}

func (u *s3UploadDest) openObject(ctx context.Context, key string) (io.ReadCloser, error) {
	return u.mc.GetObject(ctx, u.bucket, key, minio.GetObjectOptions{})
}

func (u *s3UploadDest) listManifestKeys(ctx context.Context) ([]string, error) {
	pfx := u.rootPrefix
	if pfx != "" {
		pfx += "/"
	}
	keys, err := listKeys(ctx, u.mc, u.bucket, pfx)
	if err != nil {
		return nil, errors.New(s3ErrDetail(err))
	}
	return filterManifestKeys(keys), nil
}

// --- Destino SMB (recurso compartido, cliente nativo sin montaje) ---

type smbUploadDest struct {
	sess     *smb2.Session
	share    *smb2.Share
	root     string // subdirectorio dentro del recurso (subdir + prefijo)
	prefix   string // con barra final
	existing *existingIndex
}

// defaultSMBPort añade el puerto 445 al host si no lo trae (admite [IPv6]).
func defaultSMBPort(host string) string {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]:445"
	}
	return host + ":445"
}

func newSMBUploadDest(ctx context.Context, creds *contracts.RepositoryCredentials, ns, machine, date string) (*smbUploadDest, error) {
	return newSMBUploadDestWithResume(ctx, creds, ns, machine, date, "")
}

func newSMBUploadDestWithResume(ctx context.Context, creds *contracts.RepositoryCredentials, ns, machine, date, resumePrefix string) (*smbUploadDest, error) {
	info, ok := contracts.ParseSMBPath(creds.Path)
	if !ok || info.Share == "" {
		return nil, &CodeError{Code: "E_VALIDATION",
			Message: "the target SMB path is not valid (//server/share or smb://server/share)"}
	}
	dialer := &smb2.Dialer{
		Initiator: &smb2.NTLMInitiator{
			User: creds.SMBUser, Password: creds.SMBPassword, Domain: creds.SMBDomain,
		},
	}
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	sess, err := dialer.Dial(dctx, defaultSMBPort(info.Host))
	if err != nil {
		return nil, &CodeError{Code: "E_IMAGE_UPLOAD",
			Message: "SMB connection to " + info.Host + ": " + err.Error()}
	}
	share, err := sess.Mount(info.Share)
	if err != nil {
		_ = sess.Logoff()
		return nil, &CodeError{Code: "E_IMAGE_UPLOAD",
			Message: "could not mount the share " + info.Share + ": " + err.Error()}
	}
	root := info.Subdir
	if p := strings.Trim(creds.Prefix, "/"); p != "" {
		if root != "" {
			root += "/" + p
		} else {
			root = p
		}
	}
	prefix := resolveUploadPrefix(creds, ns, machine, date, resumePrefix)
	trimmed := strings.Trim(prefix, "/")
	listRoot := smbJoin(root, trimmed)
	sizes, err := listSMBKeySizes(share, listRoot)
	if err != nil {
		_ = share.Umount()
		_ = sess.Logoff()
		return nil, &CodeError{Code: "E_IMAGE_UPLOAD", Message: "list SMB target: " + err.Error()}
	}
	if trimmed != "" && len(sizes) > 0 {
		fullSizes := make(map[string]int64, len(sizes))
		for k, v := range sizes {
			fullSizes[trimmed+"/"+k] = v
		}
		sizes = fullSizes
	}
	return &smbUploadDest{
		sess: sess, share: share, root: root,
		prefix: prefix, existing: newExistingIndex(prefix, sizes),
	}, nil
}

// smbPath une el root del destino con la clave (claves ya validadas por
// fsKeyPath en los métodos de escritura; aquí se revalida por defensa).
func (u *smbUploadDest) smbPath(key string) (string, error) {
	return fsKeyPath("/", key) // valida la clave…
}

// listSMBKeySizes recorre el árbol del recurso y devuelve las claves existentes
// (relativas a root) con su tamaño en bytes.
func listSMBKeySizes(share *smb2.Share, root string) (map[string]int64, error) {
	out := map[string]int64{}
	var walk func(dir string) error
	walk = func(dir string) error {
		entries, err := share.ReadDir(smbJoin(root, dir))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if name == "." || name == ".." {
				continue
			}
			p := name
			if dir != "" {
				p = dir + "/" + name
			}
			if e.IsDir() {
				if err := walk(p); err != nil {
					return err
				}
				continue
			}
			out[p] = e.Size()
		}
		return nil
	}
	if err := walk(""); err != nil {
		return nil, err
	}
	return out, nil
}

// listSMBKeys recorre el árbol del recurso y devuelve las claves existentes
// como rutas relativas con "/" (vacío si el root aún no existe).
func listSMBKeys(share *smb2.Share, root string) (map[string]bool, error) {
	sizes, err := listSMBKeySizes(share, root)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(sizes))
	for k := range sizes {
		out[k] = true
	}
	return out, nil
}

// smbJoin une componentes de ruta SMB con "/" (el cliente normaliza a "\").
func smbJoin(parts ...string) string {
	nonEmpty := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.Trim(p, "/"); p != "" {
			nonEmpty = append(nonEmpty, p)
		}
	}
	return strings.Join(nonEmpty, "/")
}

func (u *smbUploadDest) Prefix() string { return u.prefix }

func (u *smbUploadDest) ExistingStats() (int, int64) {
	if u.existing == nil {
		return 0, 0
	}
	return u.existing.count, u.existing.bytes
}

func (u *smbUploadDest) objectPath(key string) (string, error) {
	if _, err := fsKeyPath("/", key); err != nil {
		return "", err
	}
	return smbJoin(u.root, key), nil
}

// writeSMB escribe un objeto de forma atómica dentro del recurso (temporal
// + rename) para no dejar ficheros a medias si el job muere.
func (u *smbUploadDest) writeSMB(key string, data []byte) error {
	obj, err := u.objectPath(key)
	if err != nil {
		return err
	}
	if dir := path.Dir(obj); dir != "" && dir != "." {
		if err := u.share.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp := obj + ".bdr-tmp"
	f, err := u.share.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = u.share.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = u.share.Remove(tmp)
		return err
	}
	if err := u.share.Rename(tmp, obj); err != nil {
		_ = u.share.Remove(tmp)
		return err
	}
	return nil
}

func (u *smbUploadDest) putSegment(ctx context.Context, key string, data []byte, now time.Time) (string, bool, error) {
	if existingKey, ok := u.existing.lookup(key, int64(len(data))); ok {
		return existingKey, true, nil
	}
	if err := u.writeSMB(key, data); err != nil {
		return "", false, err
	}
	u.existing.record(key, int64(len(data)))
	return key, false, nil
}

func (u *smbUploadDest) putRaw(ctx context.Context, key string, data []byte, now time.Time) error {
	return u.writeSMB(key, data)
}

func (u *smbUploadDest) getManifest(ctx context.Context, key string) ([]byte, error) {
	obj, err := u.objectPath(key)
	if err != nil {
		return nil, fmt.Errorf("manifiesto: %w", err)
	}
	f, err := u.share.Open(obj)
	if err != nil {
		return nil, fmt.Errorf("manifiesto: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("manifiesto: %w", err)
	}
	return data, nil
}

func (u *smbUploadDest) openObject(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := u.objectPath(key)
	if err != nil {
		return nil, err
	}
	return u.share.Open(obj)
}

func (u *smbUploadDest) listManifestKeys(ctx context.Context) ([]string, error) {
	keys, err := listSMBKeys(u.share, u.root)
	if err != nil {
		return nil, err
	}
	return filterManifestKeys(keys), nil
}

// backupRoot es el primer componente de la estructura de backups: los
// segmentos y manifiestos de imagen/VM/LXC se agrupan como
// backup/<máquina>/<fecha>/<namespace>/... (sin barra inicial para que sea
// válida como clave de objeto: fsKeyPath rechaza claves absolutas).
const backupRoot = "backup"

// dateFormat es el formato de fecha usado para agrupar backups por día.
const dateFormat = "2006-01-02"

// guestMachine construye el componente de máquina para un guest de Proxmox
// como <nodo>/<guest>: el primer nivel identifica el servidor Proxmox donde
// vive la VM/CT y el segundo el propio guest, dando la estructura
// backup/<nodo>/<guest>/<fecha>/<namespace>/. Si el payload no trae nodo
// (o sanitiza a vacío) la ruta queda solo con el guest.
func guestMachine(node, guest string) string {
	n, g := sanitizeMachine(node), sanitizeMachine(guest)
	switch {
	case n != "" && g != "":
		return n + "/" + g
	case g != "":
		return g
	default:
		return n
	}
}

// sanitizeMachine normaliza el nombre de la máquina para usarlo como
// componente de ruta en el destino (S3, ruta física o SMB): sustituye todo
// lo que no sea letra, dígito, punto, guion o guion bajo por "_", colapsa
// separadores repetidos y recorta bordes. Puede devolver "" si el nombre
// era vacío o no tenía caracteres válidos (el llamador debe usar un
// fallback: p. ej. "vm105").
func sanitizeMachine(name string) string {
	name = strings.TrimSpace(name)
	out := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '-' || r == '_' || r == '.':
			return r
		default:
			return '_'
		}
	}, name)
	for strings.Contains(out, "__") {
		out = strings.ReplaceAll(out, "__", "_")
	}
	return strings.Trim(out, "_.-")
}
