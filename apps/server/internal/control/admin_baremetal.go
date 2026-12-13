// Restauración bare-metal e ISO de rescate (RF-18, RF-23): emisión de códigos
// legibles de un solo uso desde el panel, canje seguro desde la ISO para
// obtener el manifiesto y credenciales efímeras del destino sin teclear
// secretos en consola, reporte de finalización en auditoría y servicio/fallback
// de la ISO oficial bdr-rescue-amd64.iso.
package control

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/auth"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"
)

// Alfabeto Crockford sin caracteres ambiguos (0/O/1/I/L) para teclear en consola física.
const rescueCodeAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

const (
	defaultBareMetalTTLMinutes = 120
	minBareMetalTTLMinutes     = 5
	maxBareMetalTTLMinutes     = 24 * 60
	rescueSessionMaxAge        = 48 * time.Hour
)

// Caché en memoria del hash SHA-256 de la ISO local para no releer ~230 MB en cada consulta.
var localISOCache struct {
	mu      sync.Mutex
	path    string
	size    int64
	modTime time.Time
	sha256  string
}

// newRescueCode genera un código BDR-XXXX-XXXX-XXXX (~59,4 bits de entropía) y
// su forma canónica normalizada (12 caracteres sin prefijo ni guiones).
func newRescueCode() (formatted, normalized string, err error) {
	const codeLen = 12
	const maxUnbiased = byte((256 / len(rescueCodeAlphabet)) * len(rescueCodeAlphabet)) // 248
	out := make([]byte, 0, codeLen)
	buf := make([]byte, 32)
	for len(out) < codeLen {
		if _, err := rand.Read(buf); err != nil {
			return "", "", err
		}
		for _, b := range buf {
			if b >= maxUnbiased {
				continue
			}
			out = append(out, rescueCodeAlphabet[int(b)%len(rescueCodeAlphabet)])
			if len(out) == codeLen {
				break
			}
		}
	}
	norm := string(out)
	return fmt.Sprintf("BDR-%s-%s-%s", norm[0:4], norm[4:8], norm[8:12]), norm, nil
}

// normalizeRescueCode limpia espacios/guiones, pasa a mayúsculas y quita el
// prefijo opcional "BDR" para que el operador pueda escribirlo con o sin formato.
func normalizeRescueCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if (r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) == 15 && strings.HasPrefix(s, "BDR") {
		s = s[3:]
	}
	return s
}

// handleBareMetalTokens emite un código de rescate bare-metal de un solo uso.
// POST /api/v1/admin/restores/bare-metal/tokens
func (s *Server) handleBareMetalTokens(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	var req contracts.BareMetalTokenRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	req.RestorePointID = strings.TrimSpace(req.RestorePointID)
	if req.RestorePointID == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "restore_point_id es obligatorio")
		return
	}
	ttlMin := req.TTLMinutes
	if ttlMin <= 0 {
		ttlMin = defaultBareMetalTTLMinutes
	}
	if ttlMin < minBareMetalTTLMinutes {
		ttlMin = minBareMetalTTLMinutes
	}
	if ttlMin > maxBareMetalTTLMinutes {
		ttlMin = maxBareMetalTTLMinutes
	}

	id, err := newID()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	codeFmt, codeNorm, err := newRescueCode()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.Now().UTC()
	expiresAt := now.Add(time.Duration(ttlMin) * time.Minute)
	codeHash := auth.Hash(codeNorm)

	var sourceHost string
	status, msg := http.StatusInternalServerError, ""
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		rp := st.RestorePoints[req.RestorePointID]
		if rp == nil || rp.ExpiredAt != nil {
			status, msg = http.StatusNotFound, "Punto de recuperación no encontrado o expirado"
			return errAbort
		}
		if rp.Kind != "image" && rp.Kind != "vm" {
			status, msg = http.StatusBadRequest, "Solo los puntos de recuperación de imagen completa admiten restauración bare-metal"
			return errAbort
		}
		if rp.SnapshotID == "" {
			status, msg = http.StatusBadRequest, "El punto de recuperación no tiene manifiesto de imagen asociado"
			return errAbort
		}
		tg := st.Storage[rp.TargetID]
		if tg == nil || !tg.Enabled {
			status, msg = http.StatusBadRequest, "El destino de almacenamiento de esta imagen no existe o está deshabilitado"
			return errAbort
		}
		sourceHost = rp.SourceHost
		if sourceHost == "" {
			if ag := st.Agents[rp.AgentID]; ag != nil {
				sourceHost = ag.Hostname
			}
		}
		st.BareMetalTokens[id] = &store.BareMetalToken{
			ID:             id,
			CodeHash:       codeHash,
			RestorePointID: rp.ID,
			CreatedBy:      a.auditName(),
			CreatedAt:      now,
			ExpiresAt:      expiresAt,
		}
		return nil
	})
	if err == errAbort {
		s.problem(w, r, status, codeForStatus(status), msg)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	s.audit(r, a, "baremetal_token.created", "restore_point", req.RestorePointID, "ok", map[string]string{
		"token_id":   id,
		"expires_at": expiresAt.Format(time.RFC3339),
	})
	writeJSON(w, http.StatusCreated, contracts.BareMetalTokenResponse{
		ID:             id,
		Code:           codeFmt,
		ServerURL:      strings.TrimRight(s.publicURLFor(r), "/"),
		RestorePointID: req.RestorePointID,
		SourceHost:     sourceHost,
		ExpiresAt:      expiresAt,
	})
}

// handleRescueSession canjea el código de rescate de un solo uso desde la ISO
// y devuelve el manifiesto junto con las credenciales del destino.
// POST /api/v1/rescue/session
func (s *Server) handleRescueSession(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	if s.rateLimited("rescue:" + s.clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		s.problem(w, r, http.StatusTooManyRequests, "E_RATE_LIMIT", "Demasiados intentos; espera un minuto antes de reintentar")
		return
	}
	var req contracts.RescueSessionRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	norm := normalizeRescueCode(req.Code)
	if len(norm) < 8 {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "Código de rescate inválido")
		return
	}
	codeHash := auth.Hash(norm)
	now := s.Now().UTC()

	// 1. Validar existencia y vigencia en lectura antes de consultar el backend de almacenamiento,
	// para no quemar el código si S3/SMB sufre un corte puntual al leer el manifiesto.
	var (
		tokID      string
		rpCopy     store.RestorePoint
		targetCopy store.StorageTarget
		sourceHost string
		vStatus    int
		vCode      string
		vMsg       string
	)
	err := s.Store.View(r.Context(), func(st *store.State) error {
		tok := st.BareMetalTokenByCodeHash(codeHash)
		if tok == nil || tok.RevokedAt != nil || now.After(tok.ExpiresAt) {
			vStatus, vCode, vMsg = http.StatusNotFound, "E_TOKEN_INVALID", "Código de rescate inexistente, caducado o revocado"
			return errAbort
		}
		if tok.UsedAt != nil {
			vStatus, vCode, vMsg = http.StatusConflict, "E_TOKEN_USED", "Este código de rescate ya fue utilizado; genera uno nuevo desde el panel"
			return errAbort
		}
		rp := st.RestorePoints[tok.RestorePointID]
		if rp == nil || rp.ExpiredAt != nil {
			vStatus, vCode, vMsg = http.StatusNotFound, "E_NOT_FOUND", "El punto de recuperación ya no está disponible"
			return errAbort
		}
		tg := st.Storage[rp.TargetID]
		if tg == nil || !tg.Enabled {
			vStatus, vCode, vMsg = http.StatusBadRequest, "E_STORAGE_DISABLED", "El destino de almacenamiento está deshabilitado"
			return errAbort
		}
		tokID = tok.ID
		rpCopy = *rp
		targetCopy = *tg
		sourceHost = rp.SourceHost
		if sourceHost == "" {
			if ag := st.Agents[rp.AgentID]; ag != nil {
				sourceHost = ag.Hostname
			}
		}
		return nil
	})
	if err == errAbort {
		s.audit(r, nil, "baremetal_session.denied", "baremetal_token", "", "error", map[string]string{"code": vCode})
		s.problem(w, r, vStatus, vCode, vMsg)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	// 2. Descifrar credenciales del destino y leer el manifiesto de imagen.
	creds, err := s.unsealTargetCredentials(&targetCopy, now)
	if err != nil {
		s.problem(w, r, http.StatusInternalServerError, "E_SECRETS", err.Error())
		return
	}
	mCtx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	manifestBytes, err := s.readTargetObject(mCtx, &targetCopy, rpCopy.SnapshotID)
	if err != nil {
		s.problem(w, r, http.StatusBadGateway, "E_MANIFEST", "No se pudo leer el manifiesto en el destino: "+firstLines(err.Error(), 1))
		return
	}
	if !json.Valid(manifestBytes) {
		s.problem(w, r, http.StatusBadGateway, "E_MANIFEST", "El manifiesto recuperado del destino no es JSON válido")
		return
	}

	// 2b. Validar el manifiesto ANTES de consumir el código de un solo uso.
	// Hasta 0.18.1 los agentes sellaban las imágenes sin agent_id y la ISO
	// las rechazaba ("manifest_id, run_id y agent_id son obligatorios") con
	// el código ya gastado. Se rellena desde el punto de recuperación, se
	// vuelve a sellar y se entrega completo; si es irrecuperable, el código
	// sigue válido para un reintento.
	manifestBytes, err = normalizeRescueManifest(manifestBytes, rpCopy.AgentID)
	if err != nil {
		s.problem(w, r, http.StatusBadGateway, "E_MANIFEST", "El manifiesto de imagen almacenado en el destino es inválido: "+err.Error())
		return
	}

	// 3. Consumir el código de forma atómica y registrar el session_token para reporte final.
	sessionToken, err := auth.NewSecret(32)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	sessionHash := auth.Hash(sessionToken)
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		tok := st.BareMetalTokens[tokID]
		if tok == nil || tok.RevokedAt != nil || now.After(tok.ExpiresAt) {
			vStatus, vCode, vMsg = http.StatusNotFound, "E_TOKEN_INVALID", "Código de rescate caducado o revocado"
			return errAbort
		}
		if tok.UsedAt != nil {
			vStatus, vCode, vMsg = http.StatusConflict, "E_TOKEN_USED", "Este código de rescate ya fue utilizado"
			return errAbort
		}
		used := now
		tok.UsedAt = &used
		tok.SessionTokenHash = sessionHash
		return nil
	})
	if err == errAbort {
		s.problem(w, r, vStatus, vCode, vMsg)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	s.audit(r, nil, "baremetal_session.started", "restore_point", rpCopy.ID, "ok", map[string]string{
		"token_id":    tokID,
		"source_host": sourceHost,
		"rescue_host": strings.TrimSpace(req.Hostname),
	})

	writeJSON(w, http.StatusOK, contracts.RescueSessionResponse{
		SessionToken:   sessionToken,
		RestorePointID: rpCopy.ID,
		SourceHost:     sourceHost,
		CreatedAt:      rpCopy.CreatedAt,
		ManifestKey:    rpCopy.SnapshotID,
		ManifestRaw:    json.RawMessage(manifestBytes),
		Credentials:    creds,
	})
}

// normalizeRescueManifest valida el manifiesto leído del destino para su
// restauración y rellena agent_id desde el punto de recuperación cuando el
// agente que lo capturó no lo selló (<= 0.18.1). Si cambia algo lo vuelve a
// sellar: la ISO comprueba Tooling.ManifestSHA256 en VerifyStructure y un
// manifiesto tocado sin re-sellar fallaría como "alterado". Si no cambia
// nada devuelve los bytes originales tal cual están almacenados.
func normalizeRescueManifest(raw []byte, agentID string) ([]byte, error) {
	m, err := pkgimg.UnManifestForRestore(raw)
	if err != nil {
		return nil, err
	}
	if m.AgentID != "" || agentID == "" {
		return raw, nil
	}
	m.AgentID = agentID
	return m.Seal()
}

// unsealTargetCredentials construye RepositoryCredentials listas para lectura
// directa de objetos de imagen sobre S3, SMB o ruta física.
func (s *Server) unsealTargetCredentials(target *store.StorageTarget, now time.Time) (contracts.RepositoryCredentials, error) {
	pw := ""
	if target.RepoPasswordEnc != "" {
		if dec, err := s.Box.Open(target.RepoPasswordEnc); err == nil {
			pw = dec
		}
	}
	if target.IsFilesystem() {
		smbPass := ""
		if target.IsSMB() && target.SMBPasswordEnc != "" {
			var err error
			smbPass, err = s.Box.Open(target.SMBPasswordEnc)
			if err != nil {
				return contracts.RepositoryCredentials{}, fmt.Errorf("no se pudo descifrar la contraseña SMB del destino")
			}
		}
		credPath := target.RepoPath()
		if target.IsSMB() {
			credPath = contracts.NormalizeSMBPath(target.Path + "/" + strings.Trim(target.Prefix, "/"))
		}
		return contracts.RepositoryCredentials{
			RepositoryID: target.ID,
			Kind:         contracts.RepoKindFilesystem,
			Path:         credPath,
			SMBUser:      target.SMBUser,
			SMBPassword:  smbPass,
			SMBDomain:    target.SMBDomain,
			Password:     pw,
			Version:      1,
			IssuedAt:     now,
			ExpiresAt:    now.Add(24 * time.Hour),
		}, nil
	}
	sk, err := s.Box.Open(target.SecretKeyEnc)
	if err != nil {
		return contracts.RepositoryCredentials{}, fmt.Errorf("no se pudo descifrar la clave S3 del destino")
	}
	region := target.Region
	if region == "" {
		region = contracts.DetectS3Region(target.Endpoint)
	}
	return contracts.RepositoryCredentials{
		RepositoryID: target.ID,
		Kind:         contracts.RepoKindS3,
		Endpoint:     target.Endpoint,
		Bucket:       target.Bucket,
		Prefix:       strings.Trim(target.Prefix, "/"),
		Region:       region,
		NoTLS:        target.NoTLS,
		AccessKey:    target.AccessKey,
		SecretKey:    sk,
		Password:     pw,
		Version:      1,
		IssuedAt:     now,
		ExpiresAt:    now.Add(24 * time.Hour),
	}, nil
}

// handleRescueComplete registra en la auditoría el desenlace de una sesión de
// rescate bare-metal autenticada con el session_token emitido en el canje.
// POST /api/v1/rescue/complete
func (s *Server) handleRescueComplete(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	rawTok := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer"))
	if rawTok == "" {
		s.problem(w, r, http.StatusUnauthorized, "E_UNAUTHORIZED", "Falta el token de sesión de rescate")
		return
	}
	var req contracts.RescueCompleteRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	if req.Status != "succeeded" && req.Status != "failed" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "status debe ser succeeded o failed")
		return
	}

	now := s.Now().UTC()
	sessionHash := auth.Hash(rawTok)
	var rpID, tokID string
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		tok := st.BareMetalTokenBySessionHash(sessionHash)
		if tok == nil || tok.RevokedAt != nil || now.Sub(tok.CreatedAt) > rescueSessionMaxAge {
			return errAbort
		}
		tokID = tok.ID
		rpID = tok.RestorePointID
		done := now
		tok.CompletedAt = &done
		return nil
	})
	if err == errAbort {
		s.problem(w, r, http.StatusUnauthorized, "E_SESSION_INVALID", "Sesión de rescate inexistente o expirada")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	auditRes := "ok"
	if req.Status != "succeeded" {
		auditRes = "error"
	}
	details := map[string]string{
		"token_id":      tokID,
		"status":        req.Status,
		"duration_secs": strconv.FormatInt(req.DurationSecs, 10),
	}
	if len(req.TargetDisks) > 0 {
		details["disks"] = strings.Join(req.TargetDisks, ",")
	}
	if req.ErrorMessage != "" {
		details["error"] = firstLines(req.ErrorMessage, 1)
	}
	s.audit(r, nil, "baremetal.restored", "restore_point", rpID, auditRes, details)
	w.WriteHeader(http.StatusNoContent)
}

// --- Información y descarga de la ISO oficial bdr-rescue ---

func rescueISOFilename(arch string) (string, bool) {
	switch arch {
	case "", "amd64", "x86_64":
		return "bdr-rescue-amd64.iso", true
	default:
		return "", false
	}
}

func (s *Server) githubRescueISOURL(filename string) string {
	return "https://github.com/juansoler/bdr/releases/download/v" + strings.TrimPrefix(s.Version, "v") + "/" + filename
}

func inspectLocalISO(path string) (size int64, sum string, ok bool) {
	if path == "" {
		return 0, "", false
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() || fi.Size() <= 0 {
		return 0, "", false
	}
	localISOCache.mu.Lock()
	if localISOCache.path == path && localISOCache.size == fi.Size() && localISOCache.modTime.Equal(fi.ModTime()) && localISOCache.sha256 != "" {
		cached := localISOCache.sha256
		localISOCache.mu.Unlock()
		return fi.Size(), cached, true
	}
	localISOCache.mu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return 0, "", false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return 0, "", false
	}
	digest := hex.EncodeToString(h.Sum(nil))

	localISOCache.mu.Lock()
	localISOCache.path = path
	localISOCache.size = fi.Size()
	localISOCache.modTime = fi.ModTime()
	localISOCache.sha256 = digest
	localISOCache.mu.Unlock()
	return fi.Size(), digest, true
}

// handleRescueISOInfo devuelve metadatos de la ISO de rescate disponible para
// poblar los modales del panel (/restore-points, /agents y /settings).
// GET /api/v1/admin/rescue-iso/info
func (s *Server) handleRescueISOInfo(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	if _, _, ok := s.authorize(w, r, "read"); !ok {
		return
	}
	filename, _ := rescueISOFilename("amd64")
	info := contracts.RescueISOInfo{
		Version:     s.Version,
		Arch:        "amd64",
		Filename:    filename,
		DownloadURL: "/api/v1/download/rescue-iso/amd64",
		Source:      "github_release",
	}
	if s.DownloadsDir != "" {
		localPath := filepath.Join(s.DownloadsDir, filename)
		if sz, sha, ok := inspectLocalISO(localPath); ok {
			info.Source = "local"
			info.SizeBytes = sz
			info.SHA256 = sha
			writeJSON(w, http.StatusOK, info)
			return
		}
	}
	// Si el manifiesto firmado del canal corresponde a nuestra versión, mostrar
	// el SHA-256 y tamaño oficiales aunque se redirija a GitHub Releases.
	if m := updateState.lastManifest.Load(); m != nil && strings.TrimPrefix(m.Version, "v") == strings.TrimPrefix(s.Version, "v") {
		if asset, ok := m.RescueISO["amd64"]; ok {
			info.SHA256 = asset.SHA256
			info.SizeBytes = asset.Size
		}
	}
	writeJSON(w, http.StatusOK, info)
}

// downloadRescueISO sirve bdr-rescue-amd64.iso desde --downloads-dir (soportando
// peticiones HTTP Range para reanudar descargas grandes) o redirige a la release
// oficial de GitHub de la misma versión.
func (s *Server) downloadRescueISO(w http.ResponseWriter, r *http.Request, arch string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		s.problem(w, r, http.StatusMethodNotAllowed, "E_METHOD", "Método no permitido")
		return
	}
	filename, ok := rescueISOFilename(arch)
	if !ok {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "Arquitectura de ISO no soportada; usa amd64")
		return
	}
	if s.DownloadsDir != "" {
		localPath := filepath.Join(s.DownloadsDir, filename)
		if f, err := os.Open(localPath); err == nil {
			defer f.Close()
			if fi, serr := f.Stat(); serr == nil && !fi.IsDir() && fi.Size() > 0 {
				w.Header().Set("Content-Type", "application/x-iso9660-image")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
				http.ServeContent(w, r, filename, fi.ModTime(), f)
				return
			}
		}
	}
	s.audit(r, nil, "download.fallback", "rescue_iso", "amd64", "ok", map[string]string{"dir": s.DownloadsDir})
	http.Redirect(w, r, s.githubRescueISOURL(filename), http.StatusFound)
}
