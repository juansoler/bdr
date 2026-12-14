// Verificación en reposo de puntos de recuperación (carpetas Kopia en repo
// central o dedicado, e imágenes/VMs/LXC en S3, filesystem local o SMB) y
// descarga de manifiestos SHA256SUMS estándar.
package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"

	"github.com/minio/minio-go/v7"
)

// restorePointVerify lanza la verificación en reposo en segundo plano.
// Soporta puntos "file" (Kopia central o dedicado) e "image"/"vm"/"lxc"
// (S3, filesystem local o SMB).
func (s *Server) restorePointVerify(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.VerifyRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if req.FilesPercent < 0 || req.FilesPercent > 100 {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "files_percent debe estar entre 0 y 100")
		return
	}

	var rp *store.RestorePoint
	var target *store.StorageTarget
	var alreadyRunning bool
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		if x := st.RestorePoints[id]; x != nil {
			c := *x
			rp = &c
			if rp.VerifyState == contracts.VerifyRunning {
				alreadyRunning = true
			}
			if rp.TargetID != "" && st.Storage[rp.TargetID] != nil {
				tc := *st.Storage[rp.TargetID]
				target = &tc
			}
		}
		return nil
	})
	if rp == nil {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Punto de recuperación no encontrado")
		return
	}
	if alreadyRunning {
		s.problem(w, r, http.StatusConflict, "E_CONFLICT", "Ya hay una verificación en curso para este punto")
		return
	}

	switch rp.Kind {
	case "file":
		if s.Kopia == nil || !s.Kopia.ServerSide() {
			s.problem(w, r, http.StatusConflict, "E_REPO_UNCONFIGURED",
				"El plano de control no tiene acceso directo al repositorio; la verificación no está disponible")
			return
		}
		if rp.TargetID != "" && target == nil {
			s.problem(w, r, http.StatusConflict, "E_REPO_UNCONFIGURED",
				"El destino de almacenamiento del punto ya no existe")
			return
		}
		if target != nil && target.IsSMB() {
			s.problem(w, r, http.StatusConflict, "E_REPO_UNCONFIGURED",
				"Los destinos SMB no admiten verificación directa de Kopia")
			return
		}
	case "image", "vm", "lxc", "vmware":
		if target == nil {
			s.problem(w, r, http.StatusConflict, "E_REPO_UNCONFIGURED",
				"El punto no tiene un destino de almacenamiento accesible")
			return
		}
	default:
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION",
			"La verificación en reposo no aplica al tipo "+rp.Kind)
		return
	}

	_ = s.Store.Update(r.Context(), func(st *store.State) error {
		if x := st.RestorePoints[id]; x != nil {
			x.VerifyState = contracts.VerifyRunning
		}
		return nil
	})
	s.audit(r, a, "restore_point.verify_started", "restore_point", id, "ok",
		map[string]string{"kind": rp.Kind, "files_percent": fmt.Sprint(req.FilesPercent)})
	go s.verifyRestorePoint(rp, target, req.FilesPercent)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) verifyRestorePoint(rp *store.RestorePoint, target *store.StorageTarget, filesPercent int) {
	ctx, cancel := contextWithTimeout(30 * time.Minute)
	defer cancel()

	var detail string
	var err error
	switch rp.Kind {
	case "file":
		detail, err = s.verifyFileRestorePoint(ctx, rp, target, filesPercent)
	case "image", "vm", "lxc", "vmware":
		detail, err = s.verifyObjectRestorePoint(ctx, rp, target, filesPercent)
	}

	now := s.Now().UTC()
	state := contracts.VerifyOK
	switch {
	case err != nil:
		state = contracts.VerifyFailed
		if detail == "" {
			detail = err.Error()
		}
	case filesPercent >= 100:
		state = contracts.VerifyBitExact
	case filesPercent > 0:
		state = contracts.VerifyContent
	}

	_ = s.Store.Update(context.Background(), func(st *store.State) error {
		if x := st.RestorePoints[rp.ID]; x != nil {
			x.VerifyState = state
			x.VerifiedAt = &now
			x.VerifyDetail = detail
		}
		return nil
	})
	s.Logger.Info("verificación de restore point", "rp", rp.ID, "kind", rp.Kind, "state", state, "detail", detail)
	if state == contracts.VerifyFailed {
		s.raiseAlert(notifPayload{
			Key: "verify:" + rp.ID, Kind: "verify_failed", Severity: contracts.SeverityHigh,
			Title: "Verificación fallida", Detail: detail, AgentID: rp.AgentID, PlanID: rp.PlanID,
		})
	}
}

func (s *Server) verifyFileRestorePoint(ctx context.Context, rp *store.RestorePoint, target *store.StorageTarget, filesPercent int) (string, error) {
	if target == nil {
		return s.Kopia.VerifySnapshot(ctx, rp.SnapshotID, filesPercent)
	}
	pw, err := s.storageEnsureRepo(ctx, target)
	if err != nil {
		return "", fmt.Errorf("preparar destino %s: %w", target.Name, err)
	}
	cfgFile := filepath.Join(filepath.Dir(s.Kopia.ConfigFile), "target-"+target.ID+".config")
	args := []string{"snapshot", "verify"}
	if filesPercent > 0 {
		args = append(args, fmt.Sprintf("--verify-files-percent=%d", filesPercent))
	}
	args = append(args, rp.SnapshotID)
	out, err := s.Kopia.RunRepoOp(ctx, 20*time.Minute, cfgFile, pw, args...)
	if err != nil {
		return firstLines(err.Error(), 2), err
	}
	if filesPercent >= 100 {
		return "contenido verificado al 100 % en " + target.Name, nil
	}
	if filesPercent > 0 {
		return fmt.Sprintf("contenido verificado (%d %% de archivos) en %s", filesPercent, target.Name), nil
	}
	_ = out
	return "estructura verificada en " + target.Name, nil
}

// targetReader abstrae acceso de solo lectura reutilizando una única sesión
// por verificación (evita reconexiones SMB o S3 por cada segmento).
type targetReader struct {
	stat func(ctx context.Context, key string) (int64, error)
	open func(ctx context.Context, key string) (io.ReadCloser, error)
	exit func()
}

func (s *Server) openTargetReader(ctx context.Context, t *store.StorageTarget) (*targetReader, error) {
	switch {
	case t.IsSMB():
		sm, err := s.smbConnect(ctx, t)
		if err != nil {
			return nil, err
		}
		return &targetReader{
			stat: func(_ context.Context, key string) (int64, error) {
				fi, serr := sm.share.Stat(smbObjectPath(t, key))
				if serr != nil {
					return 0, serr
				}
				return fi.Size(), nil
			},
			open: func(_ context.Context, key string) (io.ReadCloser, error) {
				return sm.share.Open(smbObjectPath(t, key))
			},
			exit: sm.close,
		}, nil
	case t.IsFilesystem():
		root := t.RepoPath()
		return &targetReader{
			stat: func(_ context.Context, key string) (int64, error) {
				fi, serr := os.Stat(filepath.Join(root, filepath.FromSlash(key)))
				if serr != nil {
					return 0, serr
				}
				return fi.Size(), nil
			},
			open: func(_ context.Context, key string) (io.ReadCloser, error) {
				return os.Open(filepath.Join(root, filepath.FromSlash(key)))
			},
			exit: func() {},
		}, nil
	default:
		sk, err := s.Box.Open(t.SecretKeyEnc)
		if err != nil {
			return nil, fmt.Errorf("no se pudo descifrar el secreto del destino")
		}
		mc, err := minioClientFor(ctx, t, sk)
		if err != nil {
			return nil, err
		}
		return &targetReader{
			stat: func(c context.Context, key string) (int64, error) {
				info, serr := mc.StatObject(c, t.Bucket, key, minio.StatObjectOptions{})
				if serr != nil {
					return 0, serr
				}
				return info.Size, nil
			},
			open: func(c context.Context, key string) (io.ReadCloser, error) {
				return mc.GetObject(c, t.Bucket, key, minio.GetObjectOptions{})
			},
			exit: func() {},
		}, nil
	}
}

func (s *Server) verifyObjectRestorePoint(ctx context.Context, rp *store.RestorePoint, target *store.StorageTarget, filesPercent int) (string, error) {
	if !validObjectKey(rp.SnapshotID) {
		return "", fmt.Errorf("clave de manifiesto inválida")
	}
	tr, err := s.openTargetReader(ctx, target)
	if err != nil {
		return "", err
	}
	defer tr.exit()

	rc, err := tr.open(ctx, rp.SnapshotID)
	if err != nil {
		return "", fmt.Errorf("leer manifiesto %s: %w", rp.SnapshotID, err)
	}
	mb, rerr := io.ReadAll(io.LimitReader(rc, 32<<20))
	_ = rc.Close()
	if rerr != nil {
		return "", fmt.Errorf("leer manifiesto %s: %w", rp.SnapshotID, rerr)
	}
	var manifest pkgimg.Manifest
	if err := json.Unmarshal(mb, &manifest); err != nil {
		return "", fmt.Errorf("manifiesto inválido: %w", err)
	}
	if err := manifest.VerifyStructure(); err != nil {
		return "", fmt.Errorf("estructura del manifiesto inválida: %w", err)
	}

	// Recoger blobs únicos no nulos manteniendo orden determinista.
	type blobExpect struct {
		blob   string
		bytes  int64
		sha256 string
	}
	seen := map[string]bool{}
	var blobs []blobExpect
	for _, st := range manifest.Streams {
		if st.Zero {
			continue
		}
		if st.Blob == "" || !validObjectKey(st.Blob) {
			return "", fmt.Errorf("segmento %s sin clave de blob válida", st.Name)
		}
		if seen[st.Blob] {
			continue
		}
		seen[st.Blob] = true
		blobs = append(blobs, blobExpect{blob: st.Blob, bytes: st.Bytes, sha256: st.SHA256})
	}

	// Paso 1: comprobar presencia y tamaño exacto de todos los blobs.
	for _, b := range blobs {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		sz, serr := tr.stat(ctx, b.blob)
		if serr != nil {
			return "", fmt.Errorf("segmento ausente (%s): %w", b.blob, serr)
		}
		if sz != b.bytes {
			return "", fmt.Errorf("tamaño distinto en %s: almacenado %d bytes, esperaba %d", b.blob, sz, b.bytes)
		}
	}

	if filesPercent <= 0 {
		return fmt.Sprintf("manifiesto íntegro y %d/%d segmentos presentes", len(blobs), len(blobs)), nil
	}

	// Paso 2: leer en streaming el % pedido (100 % = todos) y verificar SHA-256 bit a bit.
	toRead := len(blobs)
	if filesPercent < 100 {
		toRead = (len(blobs)*filesPercent + 99) / 100
		if toRead < 1 && len(blobs) > 0 {
			toRead = 1
		}
	}
	buf := make([]byte, 256<<10)
	var bytesChecked int64
	for i := 0; i < toRead; i++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		b := blobs[i]
		orc, oerr := tr.open(ctx, b.blob)
		if oerr != nil {
			return "", fmt.Errorf("abrir segmento %s: %w", b.blob, oerr)
		}
		h := sha256.New()
		n, cerr := io.CopyBuffer(h, orc, buf)
		_ = orc.Close()
		if cerr != nil {
			return "", fmt.Errorf("leer segmento %s: %w", b.blob, cerr)
		}
		if n != b.bytes {
			return "", fmt.Errorf("segmento %s truncado: leídos %d bytes, esperaba %d", b.blob, n, b.bytes)
		}
		got := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, b.sha256) {
			return "", fmt.Errorf("corrupción bit a bit en %s: SHA-256 %s ≠ %s", b.blob, got, b.sha256)
		}
		bytesChecked += n
	}
	return fmt.Sprintf("SHA-256 verificado bit a bit en %d/%d segmentos (%s)",
		toRead, len(blobs), humanBytesCtrl(bytesChecked)), nil
}

// restorePointSHA256Sums sirve el fichero SHA256SUMS estándar de un punto de
// recuperación "file" para auditoría externa con sha256sum / shasum.
// GET /api/v1/admin/restore-points/{id}/sha256sums
func (s *Server) restorePointSHA256Sums(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	r, a, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	var rp *store.RestorePoint
	var target *store.StorageTarget
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		if x := st.RestorePoints[id]; x != nil {
			c := *x
			rp = &c
			if rp.TargetID != "" && st.Storage[rp.TargetID] != nil {
				tc := *st.Storage[rp.TargetID]
				target = &tc
			}
		}
		return nil
	})
	if rp == nil {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Punto de recuperación no encontrado")
		return
	}
	if rp.Kind != "file" || rp.ManifestObjectID == "" {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Este punto de recuperación no tiene manifiesto SHA256SUMS")
		return
	}
	if s.Kopia == nil || !s.Kopia.ServerSide() {
		s.problem(w, r, http.StatusConflict, "E_REPO_UNCONFIGURED",
			"El plano de control no tiene acceso directo al repositorio")
		return
	}

	var data []byte
	var err error
	if target == nil {
		rc, oerr := s.Kopia.OpenObject(r.Context(), rp.ManifestObjectID+"/SHA256SUMS")
		if oerr != nil {
			s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "No se pudo abrir SHA256SUMS")
			return
		}
		data, err = io.ReadAll(rc)
		_ = rc.Close()
	} else {
		if target.IsSMB() {
			s.problem(w, r, http.StatusConflict, "E_REPO_UNCONFIGURED", "Los destinos SMB no admiten lectura directa desde Kopia")
			return
		}
		pw, perr := s.storageEnsureRepo(r.Context(), target)
		if perr != nil {
			s.problem(w, r, http.StatusBadGateway, "E_INTERNAL", perr.Error())
			return
		}
		cfgFile := filepath.Join(filepath.Dir(s.Kopia.ConfigFile), "target-"+target.ID+".config")
		out, rerr := s.Kopia.RunRepoOp(r.Context(), 60*time.Second, cfgFile, pw,
			"show", rp.ManifestObjectID+"/SHA256SUMS")
		data = []byte(out)
		err = rerr
	}
	if err != nil {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "No se pudo leer SHA256SUMS: "+firstLines(err.Error(), 1))
		return
	}

	s.audit(r, a, "restore_point.sha256sums_downloaded", "restore_point", id, "ok", nil)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "SHA256SUMS-"+shortID(id)+".txt"))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(data)
}
