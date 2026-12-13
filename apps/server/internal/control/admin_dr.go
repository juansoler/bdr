package control

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/pki"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"golang.org/x/crypto/argon2"
)

const (
	drBundleVersion  = 1
	drMinPassphrase  = 12
	drArgonTime      = 3
	drArgonMemoryKiB = 64 * 1024
	drArgonThreads   = 4
)

// DRBundle es el paquete cifrado de recuperación ante desastre de bdr-control.
// Contiene el estado completo y el par de claves de la CA mTLS para restaurar
// en un servidor limpio sin reenrolar agentes.
type DRBundle struct {
	Version    int    `json:"version"`
	KDF        string `json:"kdf"`
	Salt       string `json:"salt"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
	ExportedAt string `json:"exported_at"`
}

type drPlainPayload struct {
	Version   int          `json:"version"`
	State     *store.State `json:"state"`
	CACertPEM []byte       `json:"ca_cert_pem,omitempty"`
	CAKeyPEM  []byte       `json:"ca_key_pem,omitempty"`
}

func encryptDRBundle(passphrase string, payload drPlainPayload, now time.Time) (*DRBundle, error) {
	if len(passphrase) < drMinPassphrase {
		return nil, errors.New("la passphrase DR debe tener al menos 12 caracteres")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return nil, err
	}
	key := argon2.IDKey([]byte(passphrase), salt, drArgonTime, drArgonMemoryKiB, drArgonThreads, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, nonce, raw, nil)
	return &DRBundle{
		Version:    drBundleVersion,
		KDF:        "argon2id",
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
		ExportedAt: now.UTC().Format(time.RFC3339),
	}, nil
}

func decryptDRBundle(passphrase string, b DRBundle) (*drPlainPayload, error) {
	if b.Version != drBundleVersion || b.KDF != "argon2id" {
		return nil, errors.New("formato de bundle DR no soportado")
	}
	salt, err := base64.StdEncoding.DecodeString(b.Salt)
	if err != nil {
		return nil, err
	}
	nonce, err := base64.StdEncoding.DecodeString(b.Nonce)
	if err != nil {
		return nil, err
	}
	ct, err := base64.StdEncoding.DecodeString(b.Ciphertext)
	if err != nil {
		return nil, err
	}
	key := argon2.IDKey([]byte(passphrase), salt, drArgonTime, drArgonMemoryKiB, drArgonThreads, 32)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// Un nonce de longitud incorrecta provoca un panic en gcm.Open.
	if len(nonce) != gcm.NonceSize() {
		return nil, errors.New("bundle DR corrupto: nonce inválido")
	}
	raw, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, errors.New("passphrase incorrecta o bundle DR corrupto")
	}
	var out drPlainPayload
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// handleDRExport exporta el bundle DR cifrado del servidor.
// POST /api/v1/admin/system/dr-export
func (s *Server) handleDRExport(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, actor, ok := s.authorize(w, r, "admin")
	if !ok {
		return
	}
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	var stateRaw []byte
	if err := s.Store.View(r.Context(), func(st *store.State) error {
		// Copia profunda serializando DENTRO del View: una copia
		// superficial (`cp := *st`) comparte los mapas con el store vivo
		// y serializar fuera del lock provoca «concurrent map iteration
		// and map write» — un fatal irrecuperable del proceso.
		b, merr := json.Marshal(st)
		if merr != nil {
			return merr
		}
		stateRaw = b
		return nil
	}); err != nil {
		s.internalError(w, r, err)
		return
	}
	var snap store.State
	if err := json.Unmarshal(stateRaw, &snap); err != nil {
		s.internalError(w, r, err)
		return
	}
	var payload drPlainPayload
	payload.Version = drBundleVersion
	payload.State = &snap
	if s.CA != nil {
		certPEM, keyPEM, err := s.CA.ExportPEM()
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		payload.CACertPEM = certPEM
		payload.CAKeyPEM = keyPEM
	}
	bundle, err := encryptDRBundle(req.Passphrase, payload, s.Now())
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}
	s.audit(r, actor, "system.dr.exported", "system", "dr", "ok", nil)
	writeJSON(w, http.StatusOK, bundle)
}

// handleDRRestore restaura un bundle DR cifrado (estado + CA mTLS).
// POST /api/v1/admin/system/dr-restore
func (s *Server) handleDRRestore(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, actor, ok := s.authorize(w, r, "admin")
	if !ok {
		return
	}
	var req struct {
		Passphrase string   `json:"passphrase"`
		Bundle     DRBundle `json:"bundle"`
	}
	if !decodeJSON(w, r, &req, 16<<20) {
		return
	}
	payload, err := decryptDRBundle(req.Passphrase, req.Bundle)
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}
	if payload.State == nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "el bundle DR no contiene estado")
		return
	}
	if err := s.Store.Update(r.Context(), func(st *store.State) error {
		*st = *payload.State
		// El bundle puede haberse generado con mapas ausentes (JSON
		// omite los nil); sin esto, el primer write posterior panica.
		st.Normalize()
		return nil
	}); err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(payload.CACertPEM) > 0 && len(payload.CAKeyPEM) > 0 {
		dir := ""
		if s.CA != nil {
			dir = s.CA.Dir()
		}
		ca, err := pki.RestoreFromPEM(dir, payload.CACertPEM, payload.CAKeyPEM)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		s.CA = ca
		s.CertFingerprint = ca.Fingerprint()
	}
	s.audit(r, actor, "system.dr.restored", "system", "dr", "ok", nil)
	writeJSON(w, http.StatusOK, map[string]any{"restored": true, "ca_restored": len(payload.CACertPEM) > 0})
}
