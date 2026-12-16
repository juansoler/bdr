// Relay en memoria para migraciones directas Proxmox → Proxmox.
//
// Conecta el agente emisor (PUT /api/v1/agent/migrate-streams/{session_id}/push)
// con el agente receptor (GET /api/v1/agent/migrate-streams/{session_id}/pull)
// mediante un io.Pipe en memoria: 0 bytes escritos en disco en bdr-control y
// backpressure automático entre origen y destino.
package control

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
)

const (
	migrateRelayHandshakeTimeout = 5 * time.Minute
	migrateRelayIdleTTL          = 10 * time.Minute
)

type migrateSession struct {
	id              string
	senderAgentID   string
	senderJobID     string
	receiverAgentID string
	receiverJobID   string
	createdAt       time.Time

	pr *io.PipeReader
	pw *io.PipeWriter

	mu           sync.Mutex
	senderHere   bool
	receiverHere bool
	pullDone     chan error
	closed       bool
}

// MigrateRelay gestiona sesiones efímeras de streaming entre dos agentes.
type MigrateRelay struct {
	mu       sync.Mutex
	sessions map[string]*migrateSession
}

// NewMigrateRelay crea un gestor de relay vacío.
func NewMigrateRelay() *MigrateRelay {
	return &MigrateRelay{sessions: make(map[string]*migrateSession)}
}

func (s *Server) migrateRelay() *MigrateRelay {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.MigrateRelay == nil {
		s.MigrateRelay = NewMigrateRelay()
	}
	return s.MigrateRelay
}

// CreateSession registra una nueva sesión de relay para un par de jobs SEND/RECV.
func (r *MigrateRelay) CreateSession(senderAgentID, senderJobID, receiverAgentID, receiverJobID string) (string, error) {
	id, err := newID()
	if err != nil {
		return "", err
	}
	pr, pw := io.Pipe()
	sess := &migrateSession{
		id:              id,
		senderAgentID:   senderAgentID,
		senderJobID:     senderJobID,
		receiverAgentID: receiverAgentID,
		receiverJobID:   receiverJobID,
		createdAt:       time.Now().UTC(),
		pr:              pr,
		pw:              pw,
		pullDone:        make(chan error, 1),
	}
	r.mu.Lock()
	r.reapLocked(time.Now().UTC())
	r.sessions[id] = sess
	r.mu.Unlock()
	return id, nil
}

func (r *MigrateRelay) get(id string) *migrateSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions[id]
}

func (r *MigrateRelay) remove(id string) {
	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
}

func (r *MigrateRelay) reapLocked(now time.Time) {
	for id, sess := range r.sessions {
		sess.mu.Lock()
		stale := !sess.senderHere && !sess.receiverHere && now.Sub(sess.createdAt) > migrateRelayIdleTTL
		if stale {
			sess.closed = true
			_ = sess.pw.CloseWithError(errors.New("migrate relay session expired"))
			_ = sess.pr.CloseWithError(errors.New("migrate relay session expired"))
			delete(r.sessions, id)
		}
		sess.mu.Unlock()
	}
}

// CancelByJob cierra el pipe de cualquier sesión asociada a jobID y devuelve
// el ID del job pareja (si existe) para propagar la cancelación.
func (r *MigrateRelay) CancelByJob(jobID string, reason string) string {
	if r == nil || jobID == "" {
		return ""
	}
	var peer string
	r.mu.Lock()
	for id, sess := range r.sessions {
		if sess.senderJobID == jobID || sess.receiverJobID == jobID {
			if sess.senderJobID == jobID {
				peer = sess.receiverJobID
			} else {
				peer = sess.senderJobID
			}
			sess.mu.Lock()
			if !sess.closed {
				sess.closed = true
				err := errors.New(reason)
				_ = sess.pw.CloseWithError(err)
				_ = sess.pr.CloseWithError(err)
			}
			sess.mu.Unlock()
			delete(r.sessions, id)
			break
		}
	}
	r.mu.Unlock()
	return peer
}

func (s *Server) cancelMigratePeer(ctx context.Context, jobID, reason string) {
	if s.MigrateRelay == nil {
		return
	}
	peerID := s.MigrateRelay.CancelByJob(jobID, reason)
	if peerID == "" {
		return
	}
	now := s.Now().UTC()
	_ = s.Store.Update(ctx, func(st *store.State) error {
		pj := st.Jobs[peerID]
		if pj == nil || contractsJobFinal(pj.State) {
			return nil
		}
		if pj.CancelRequestedAt == nil {
			pj.CancelRequestedAt = &now
			st.AppendJobEvent(contracts.JobEvent{JobID: peerID, Kind: "state", State: "cancel_requested", At: now})
		}
		if pj.State == store.JobPending || (pj.State == store.JobLeased && pj.StartedAt == nil) {
			pj.State = store.JobCanceled
			pj.ErrorCode = "E_CANCELED"
			pj.ErrorMessage = reason
			pj.FinishedAt = &now
			pj.UpdatedAt = now
			pj.LeaseUntil = nil
			st.AppendJobEvent(contracts.JobEvent{JobID: peerID, Kind: "state", State: store.JobCanceled, At: now})
		}
		return nil
	})
}

func contractsJobFinal(state string) bool {
	return state == store.JobSucceeded || state == store.JobFailed ||
		state == store.JobCanceled || state == store.JobExpired
}

// handleAgentMigrateStreamPush recibe el flujo del agente origen y lo inyecta en el pipe.
// PUT /api/v1/agent/migrate-streams/{session_id}/push
func (s *Server) handleAgentMigrateStreamPush(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPut) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	sessionID := r.PathValue("session_id")
	relay := s.migrateRelay()
	sess := relay.get(sessionID)
	if sess == nil {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Sesión de migración no encontrada o expirada")
		return
	}
	if sess.senderAgentID != agent.ID {
		s.problem(w, r, http.StatusForbidden, "E_FORBIDDEN", "El agente no es el emisor autorizado de esta sesión")
		return
	}

	sess.mu.Lock()
	if sess.closed || sess.senderHere {
		sess.mu.Unlock()
		s.problem(w, r, http.StatusConflict, "E_CONFLICT", "La sesión de envío ya está cerrada o en uso")
		return
	}
	sess.senderHere = true
	sess.mu.Unlock()

	// Limpiar deadlines globales (30s) para transferencias largas.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	buf := make([]byte, 256<<10)
	_, copyErr := io.CopyBuffer(sess.pw, r.Body, buf)
	if copyErr != nil {
		_ = sess.pw.CloseWithError(fmt.Errorf("sender stream error: %w", copyErr))
		relay.remove(sessionID)
		s.problem(w, r, http.StatusBadGateway, "E_STREAM", copyErr.Error())
		return
	}
	_ = sess.pw.Close()

	// Esperar a que el receptor confirme la recepción/verificación antes de 200 OK.
	select {
	case pullErr := <-sess.pullDone:
		relay.remove(sessionID)
		if pullErr != nil {
			s.problem(w, r, http.StatusBadGateway, "E_STREAM", pullErr.Error())
			return
		}
		w.WriteHeader(http.StatusOK)
	case <-time.After(migrateRelayHandshakeTimeout):
		relay.remove(sessionID)
		s.problem(w, r, http.StatusGatewayTimeout, "E_TIMEOUT", "El receptor no completó la lectura a tiempo")
	case <-r.Context().Done():
		_ = sess.pr.CloseWithError(r.Context().Err())
		relay.remove(sessionID)
	}
}

// handleAgentMigrateStreamPull sirve el flujo del pipe al agente receptor.
// GET /api/v1/agent/migrate-streams/{session_id}/pull
func (s *Server) handleAgentMigrateStreamPull(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	sessionID := r.PathValue("session_id")
	relay := s.migrateRelay()
	sess := relay.get(sessionID)
	if sess == nil {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Sesión de migración no encontrada o expirada")
		return
	}
	if sess.receiverAgentID != agent.ID {
		s.problem(w, r, http.StatusForbidden, "E_FORBIDDEN", "El agente no es el receptor autorizado de esta sesión")
		return
	}

	sess.mu.Lock()
	if sess.closed || sess.receiverHere {
		sess.mu.Unlock()
		s.problem(w, r, http.StatusConflict, "E_CONFLICT", "La sesión de recepción ya está cerrada o en uso")
		return
	}
	sess.receiverHere = true
	sess.mu.Unlock()

	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	buf := make([]byte, 256<<10)
	_, copyErr := io.CopyBuffer(flushWriter{w: w, rc: rc}, sess.pr, buf)
	if copyErr != nil {
		_ = sess.pr.CloseWithError(copyErr)
		select {
		case sess.pullDone <- copyErr:
		default:
		}
		return
	}
	_ = sess.pr.Close()
	select {
	case sess.pullDone <- nil:
	default:
	}
}

type flushWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if n > 0 {
		_ = f.rc.Flush()
	}
	return n, err
}
