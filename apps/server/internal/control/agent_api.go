package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/auth"
	"github.com/juansoler/bdr/apps/server/internal/pki"
	"github.com/juansoler/bdr/apps/server/internal/selfupdate"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	"github.com/juansoler/bdr/packages/version"
)

// handleAgentEnroll registra un agente con un token de un solo uso.
// Con csr_pem y la CA activa emite además un certificado de cliente mTLS.
func (s *Server) handleAgentEnroll(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	var req contracts.EnrollRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	req.Hostname = strings.TrimSpace(req.Hostname)
	if req.Token == "" || req.Hostname == "" {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "token y hostname son obligatorios")
		return
	}
	// windows y linux son los sistemas soportados; darwin se acepta para
	// desarrollo (el smoke y el panel corren en el equipo del operador).
	switch req.OSFamily {
	case "windows", "linux", "darwin":
	default:
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "os_family debe ser windows o linux")
		return
	}

	now := s.Now().UTC()
	var consumed store.EnrollmentToken
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		t := st.TokenByHash(auth.Hash(req.Token))
		if t == nil {
			return store.ErrNotFound
		}
		if t.RevokedAt != nil {
			return store.ErrTokenRevoked
		}
		if t.UsedAt != nil {
			return store.ErrTokenUsed
		}
		if now.After(t.ExpiresAt) {
			return store.ErrTokenExpired
		}
		if t.ExpectedHostname != "" && !strings.EqualFold(strings.TrimSpace(t.ExpectedHostname), req.Hostname) {
			return store.ErrTokenHostname
		}
		used := now
		t.UsedAt = &used
		t.UsedByAgentID = t.AgentID // vacío en tokens normales de alta
		consumed = *t
		return nil
	})
	if err != nil {
		switch err {
		case store.ErrTokenUsed:
			s.problem(w, r, http.StatusGone, "E_ENROLL_USED", "El token ya se ha utilizado")
		case store.ErrTokenExpired:
			s.problem(w, r, http.StatusGone, "E_ENROLL_EXPIRED", "El token ha caducado")
		case store.ErrTokenHostname:
			s.problem(w, r, http.StatusForbidden, "E_ENROLL_HOSTNAME", "El hostname no coincide con el token")
		case store.ErrTokenRevoked:
			s.problem(w, r, http.StatusGone, "E_ENROLL_REVOKED", "El token fue revocado")
		default:
			s.problem(w, r, http.StatusUnauthorized, "E_ENROLL_INVALID", "Token de enrolamiento inválido")
		}
		return
	}

	// Token de reconexión: no se crea un agente nuevo; se reenlaza el
	// existente conservando su identidad (grupos, planes e historial).
	if consumed.AgentID != "" {
		s.reconnectAgent(w, r, consumed, req, now)
		return
	}

	agentID, err := newID()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	apiKey, err := auth.NewSecret(32)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	agent := store.Agent{
		ID: agentID, Hostname: req.Hostname, OSFamily: req.OSFamily,
		OSVersion: req.OSVersion, Arch: req.Arch, AgentVersion: req.AgentVersion,
		EnrolledAt: now, APIKeyHash: auth.Hash(apiKey),
	}
	// Aplica grupo/plan del token automáticamente.
	autoAssign := func(st *store.State) {
		if consumed.GroupID != "" && st.Groups[consumed.GroupID] != nil {
			g := st.Groups[consumed.GroupID]
			g.MemberIDs = append(g.MemberIDs, agentID)
			g.UpdatedAt = now
		}
		if consumed.PlanID != "" && st.Plans[consumed.PlanID] != nil {
			id, _ := newID()
			a := &store.Assignment{ID: id, PlanID: consumed.PlanID,
				TargetType: contracts.TargetAgent, TargetID: agentID, AgentID: agentID,
				Enabled: true, CreatedAt: now}
			st.Assignments[id] = a
		}
	}
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		if st.AgentByAPIKeyHash(agent.APIKeyHash) != nil {
			return store.ErrConflict
		}
		st.Agents[agent.ID] = &agent
		autoAssign(st)
		st.BumpConfig()
		return nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	out := contracts.EnrollResponse{
		AgentID: agentID, APIKey: apiKey, HeartbeatSeconds: s.HeartbeatSeconds,
		AgentURL: s.AgentPublicURL, ServerFingerprint: s.CertFingerprint,
	}
	// Emisión de certificado si el agente envió CSR y hay CA.
	if req.CSRPEM != "" && s.CA != nil {
		if issued, err := s.CA.SignAgentCSR(req.CSRPEM, agentID, now); err == nil {
			out.CertificatePEM = issued.PEM
			exp := issued.NotAfter
			out.CertificateExpiry = &exp
			out.CAPEM = string(s.CA.CertPEM)
			if out.AgentURL != "" {
				out.AgentURL = s.AgentPublicURL
			}
			_ = s.Store.Update(r.Context(), func(st *store.State) error {
				if a := st.Agents[agentID]; a != nil {
					a.CertSerial = issued.Serial
					a.CertNotAfter = &exp
				}
				return nil
			})
		} else {
			s.Logger.Warn("csr inválido en enrolamiento", "agent", agentID, "error", err.Error())
		}
	}
	s.Logger.Info("agent enrolled", "agent_id", agentID, "hostname", req.Hostname, "token_id", consumed.ID)
	writeJSON(w, http.StatusCreated, out)
}

// errReconnectRevoked marca un intento de reconexión sobre un agente revocado.
var errReconnectRevoked = errors.New("agente revocado")

// reconnectAgent re-enrola un agente existente (token de reconexión):
// conserva su ID —grupos, planes e historial intactos— pero rota la API key
// y reemite el certificado mTLS desde la CSR presentada. Devuelve 200 (el
// agente ya existía; el alta de un agente nuevo devuelve 201).
func (s *Server) reconnectAgent(w http.ResponseWriter, r *http.Request, consumed store.EnrollmentToken, req contracts.EnrollRequest, now time.Time) {
	agentID := consumed.AgentID
	apiKey, err := auth.NewSecret(32)
	if err != nil {
		s.internalError(w, r, err)
		return
	}

	var certPEM, caPEM string
	var certExpiry *time.Time
	var serial string
	if req.CSRPEM != "" && s.CA != nil {
		if issued, err := s.CA.SignAgentCSR(req.CSRPEM, agentID, now); err != nil {
			s.Logger.Warn("csr inválida en reconexión", "agent", agentID, "error", err.Error())
		} else {
			certPEM, caPEM = issued.PEM, string(s.CA.CertPEM)
			exp := issued.NotAfter
			certExpiry = &exp
			serial = issued.Serial
		}
	}

	err = s.Store.Update(r.Context(), func(st *store.State) error {
		a := st.Agents[agentID]
		if a == nil {
			return store.ErrNotFound
		}
		if a.RevokedAt != nil {
			return errReconnectRevoked
		}
		a.APIKeyHash = auth.Hash(apiKey)
		a.Hostname = req.Hostname
		a.OSFamily = req.OSFamily
		a.OSVersion = req.OSVersion
		a.Arch = req.Arch
		a.AgentVersion = req.AgentVersion
		if serial != "" {
			a.CertSerial = serial
			a.CertNotAfter = certExpiry
		}
		st.BumpConfig()
		return nil
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.problem(w, r, http.StatusNotFound, "E_AGENT_NOT_FOUND", "El agente a reconectar no existe")
		return
	case errors.Is(err, errReconnectRevoked):
		s.problem(w, r, http.StatusForbidden, "E_AGENT_REVOKED", "El agente está revocado; enrola uno nuevo")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}

	out := contracts.EnrollResponse{
		AgentID: agentID, APIKey: apiKey, HeartbeatSeconds: s.HeartbeatSeconds,
		AgentURL: s.AgentPublicURL, ServerFingerprint: s.CertFingerprint,
		CertificatePEM: certPEM, CAPEM: caPEM, CertificateExpiry: certExpiry,
	}
	s.audit(r, &actor{kind: "agent", id: agentID, name: req.Hostname},
		"agent.reconnected", "agent", agentID, "ok",
		map[string]string{"token_id": consumed.ID, "requested_by": consumed.CreatedBy})
	s.Logger.Info("agent reconnected", "agent_id", agentID, "hostname", req.Hostname)
	writeJSON(w, http.StatusOK, out)
}

// handleAgentRenewCert renueva el certificado mTLS del agente autenticado.
func (s *Server) handleAgentRenewCert(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	if s.CA == nil {
		s.problem(w, r, http.StatusConflict, "E_NO_CA", "El servidor no emite certificados")
		return
	}
	var req contracts.RenewCertRequest
	if !decodeJSON(w, r, &req, maxBodyAdmin) {
		return
	}
	now := s.Now().UTC()
	issued, err := s.CA.SignAgentCSR(req.CSRPEM, agent.ID, now)
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", err.Error())
		return
	}
	_ = s.Store.Update(r.Context(), func(st *store.State) error {
		if a := st.Agents[agent.ID]; a != nil {
			a.CertSerial = issued.Serial
			a.CertNotAfter = &issued.NotAfter
		}
		return nil
	})
	s.audit(r, &actor{kind: "agent", id: agent.ID, name: agent.Hostname}, "agent.cert_renewed", "agent", agent.ID, "ok", nil)
	writeJSON(w, http.StatusOK, contracts.RenewCertResponse{
		CertificatePEM: issued.PEM, CertificateExpiry: issued.NotAfter, CAPEM: string(s.CA.CertPEM),
	})
}

func (s *Server) handleAgentHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	var req contracts.HeartbeatRequest
	if !decodeJSON(w, r, &req, maxBodyAgent) {
		return
	}
	now := s.Now().UTC()
	var resp contracts.HeartbeatResponse
	resp.ServerTime = now
	resp.PendingJobs = []string{}
	resp.CancelRequested = []string{}
	err := s.Store.UpdateLazy(r.Context(), func(st *store.State) error {
		a := st.Agents[agent.ID]
		if a == nil {
			return store.ErrNotFound
		}
		a.LastSeenAt = &now
		a.AgentVersion = req.AgentVersion
		a.ReportedState = req.State
		a.CurrentJobID = req.CurrentJobID
		// Negociación de capacidades: solo se actualiza si el agente lo
		// anuncia (agentes antiguos no envían el campo).
		if len(req.Capabilities) > 0 {
			a.Capabilities = req.Capabilities
		}
		resp.ConfigVersion = st.Meta.ConfigVersion
		resp.HeartbeatSeconds = s.HeartbeatSeconds
		// Jobs pendientes y cancelaciones solicitadas.
		for _, j := range st.Jobs {
			if j.AgentID != agent.ID {
				continue
			}
			if j.State == store.JobPending {
				resp.PendingJobs = append(resp.PendingJobs, j.ID)
			}
			if j.CancelRequestedAt != nil && (j.State == store.JobLeased || j.State == store.JobRunning) {
				resp.CancelRequested = append(resp.CancelRequested, j.ID)
			}
		}
		if a.CertNotAfter != nil && now.Add(14*24*time.Hour).After(*a.CertNotAfter) {
			t := now.Add(7 * 24 * time.Hour)
			resp.CertRenewAfter = &t
		}
		return nil
	})
	if err != nil {
		s.problem(w, r, http.StatusUnauthorized, "E_AUTH_TOKEN", "API key de agente inválida")
		return
	}
	// Oferta de autoactualización si el agente reporta otra versión y hay
	// binario publicado con su SHA-256.
	resp.Upgrade = s.agentUpgradeOffer(agent.OSFamily, agent.Arch, req.AgentVersion)
	// «Forzar actualización» del operador: oferta marcada como forzada y
	// limpieza del flag. El agente la aplica al quedar libre.
	if agent.UpgradeRequestedAt != nil {
		if req.AgentVersion == version.Version {
			// Ya actualizado: solicitud cumplida.
			_ = s.Store.Update(r.Context(), func(st *store.State) error {
				if a := st.Agents[agent.ID]; a != nil {
					a.UpgradeRequestedAt = nil
				}
				return nil
			})
			s.auditCtx(r.Context(), s.systemActor(), "agent.upgrade.completed", "agent", agent.ID, "ok",
				map[string]string{"version": req.AgentVersion})
		} else if resp.Upgrade != nil {
			resp.Upgrade.Force = true
			_ = s.Store.Update(r.Context(), func(st *store.State) error {
				if a := st.Agents[agent.ID]; a != nil {
					a.UpgradeRequestedAt = nil
				}
				return nil
			})
			s.auditCtx(r.Context(), s.systemActor(), "agent.upgrade.offered", "agent", agent.ID, "ok",
				map[string]string{"target": version.Version, "reported": req.AgentVersion})
		}
		// Si no hubo oferta (sin binario servible) el flag sigue: se reintenta
		// en cada heartbeat.
	} else if resp.Upgrade == nil && req.AgentVersion != "" && req.AgentVersion != version.Version {
		// Diagnóstico: por qué este agente no recibe oferta (agents.json
		// ausente, binario no servible…). Visible con nivel debug.
		s.Logger.Debug("agente desactualizado sin oferta posible",
			"agent_id", agent.ID, "hostname", agent.Hostname,
			"reported", req.AgentVersion, "current", version.Version)
	}
	// URL vigente del plano de control para agentes: la adoptan los agentes
	// con URL obsoleta (p. ej. --agent-url cambiado de LAN a NetBird).
	if s.AgentPublicURL != "" {
		resp.AgentURL = s.AgentPublicURL
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAgentInventory(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPut) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyAgent))
	if err != nil {
		s.problem(w, r, http.StatusRequestEntityTooLarge, "E_BODY_TOO_LARGE", "El inventario supera el tamaño permitido")
		return
	}
	if !json.Valid(body) {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "El inventario no es JSON válido")
		return
	}
	hash := auth.Hash(string(body))
	now := s.Now().UTC()
	changed := false
	err = s.Store.Update(r.Context(), func(st *store.State) error {
		a := st.Agents[agent.ID]
		if a == nil {
			return store.ErrNotFound
		}
		a.LastSeenAt = &now
		if a.InventoryHash != hash {
			changed = true
			a.Inventory = append([]byte(nil), body...)
			a.InventoryHash = hash
			rec := store.InventoryRecord{Hash: hash, CollectedAt: now, Data: append([]byte(nil), body...)}
			hist := append(st.Inventory[agent.ID], rec)
			if len(hist) > store.MaxInventoryHistory {
				hist = append([]store.InventoryRecord(nil), hist[len(hist)-store.MaxInventoryHistory:]...)
			}
			st.Inventory[agent.ID] = hist
		}
		return nil
	})
	if err != nil {
		s.problem(w, r, http.StatusUnauthorized, "E_AUTH_TOKEN", "API key de agente inválida")
		return
	}
	if changed {
		s.Logger.Debug("inventario actualizado", "agent_id", agent.ID)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAgentMe(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	now := s.Now().UTC()
	var v contracts.AgentView
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		if a := st.Agents[agent.ID]; a != nil {
			v = s.agentView(st, a, now)
		}
		return nil
	})
	writeJSON(w, http.StatusOK, v)
}

// handleAgentPlans devuelve los planes efectivos en formato agente.
func (s *Server) handleAgentPlans(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	now := s.Now().UTC()
	items := []contracts.PlanView{}
	_ = s.Store.View(r.Context(), func(st *store.State) error {
		eff, err := s.effectivePlans(st, agent.ID, now)
		if err != nil {
			return nil
		}
		for _, e := range eff {
			items = append(items, e.Plan)
		}
		return nil
	})
	writeJSON(w, http.StatusOK, contracts.AgentPlansResponse{Items: items})
}

func (s *Server) handleAgentLease(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	var req struct {
		WaitSeconds int `json:"wait_seconds"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "Cuerpo inválido")
		return
	}
	if strings.TrimSpace(string(body)) != "" {
		if err := json.Unmarshal(body, &req); err != nil {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "Cuerpo inválido")
			return
		}
	}
	wait := req.WaitSeconds
	if wait < 0 {
		wait = 0
	}
	if wait > 25 {
		wait = 25
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)

	for {
		// Comprobar con RLock primero si hay algún job pendiente o con lease
		// caducado recuperable para este agente: evita adquirir el lock de
		// escritura cada 500 ms por cada agente inactivo en long-poll.
		var candidate bool
		checkNow := s.Now().UTC()
		_ = s.Store.View(r.Context(), func(st *store.State) error {
			for _, j := range st.Jobs {
				if j.AgentID == agent.ID && j.State == store.JobPending {
					candidate = true
					return nil
				}
				if (j.State == store.JobLeased || j.State == store.JobRunning) &&
					j.LeaseUntil != nil && checkNow.After(*j.LeaseUntil) &&
					!(j.MaxAttempts > 0 && j.Attempts >= j.MaxAttempts) {
					candidate = true
					return nil
				}
			}
			return nil
		})
		if !candidate {
			if wait == 0 || time.Now().After(deadline) {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}

		var out *contracts.JobView
		err := s.Store.Update(r.Context(), func(st *store.State) error {
			now := s.Now().UTC()
			job := st.LeaseJobFor(agent.ID, now, leaseDuration, leaseGrace)
			if job == nil {
				return store.ErrNotFound
			}
			// Candado de versión: los agentes anteriores a 0.16.29 guardan
			// los backups de VM/LXC/imagen sin la estructura
			// backup/<máquina>/<fecha>/ (0.16.31 añadió el nivel de nodo).
			// Fallar el job con un mensaje claro en vez de almacenar en
			// silencio un layout que ya no es el del producto.
			if jobRequiresStructure(job.Type) &&
				selfupdate.CompareVersion(agent.AgentVersion, structureMinVersion) < 0 {
				t := now
				job.State = store.JobFailed
				job.ErrorCode = "E_AGENT_OLD"
				job.ErrorMessage = fmt.Sprintf(
					"el agente (%s) es anterior a %s y guardaría el backup sin la estructura backup/<máquina>/<fecha>/; actualiza el agente (panel → forzar actualización, o reinstálalo en el nodo) y reintenta",
					agent.AgentVersion, structureMinVersion)
				job.LeaseUntil = nil
				job.FinishedAt = &t
				job.UpdatedAt = t
				st.AppendJobEvent(contracts.JobEvent{JobID: job.ID, Kind: "state", State: store.JobFailed, At: t})
				s.alertFailedJob(job, st)
				return nil // job consumido y fallido; se sigue con el siguiente
			}
			v := jobViewForAgent(job)
			out = &v
			st.AppendJobEvent(contracts.JobEvent{JobID: job.ID, Kind: "state", State: job.State, At: now})
			return nil
		})
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.internalError(w, r, err)
			return
		}
		if err == nil && out != nil {
			// Red de seguridad de capacidades: un job VMware nunca debe
			// llegar a un agente sin el proveedor (los antiguos responderían
			// E_JOB_TYPE y el job moriría en reintentos). Se consume y falla
			// con un mensaje claro, como en el candado de estructura.
			if contracts.IsVMwareJob(out.Type) &&
				!contracts.HasCapability(agent.Capabilities, contracts.CapabilityVMware) {
				if err := s.Store.Update(r.Context(), func(st *store.State) error {
					j := st.Jobs[out.ID]
					if j == nil {
						return nil
					}
					t := s.Now().UTC()
					j.State = store.JobFailed
					j.ErrorCode = "E_AGENT_CAPABILITY"
					j.ErrorMessage = "el agente no soporta jobs de VMware (proveedor ausente): actualiza el agente o vincula la instancia a otro agente"
					j.LeaseUntil = nil
					j.FinishedAt = &t
					j.UpdatedAt = t
					st.AppendJobEvent(contracts.JobEvent{JobID: j.ID, Kind: "state", State: store.JobFailed, At: t})
					s.alertFailedJob(j, st)
					return nil
				}); err != nil {
					s.internalError(w, r, err)
					return
				}
				continue // prueba el siguiente job pendiente
			}
			writeJSON(w, http.StatusOK, contracts.JobLeaseResponse{Job: out})
			return
		}
		if wait == 0 || time.Now().After(deadline) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (s *Server) handleAgentJobAction(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost, http.MethodGet) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1/agent/jobs/"), "/")
	parts := strings.Split(rest, "/")
	if len(parts) < 1 || parts[0] == "" {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Ruta no encontrada")
		return
	}
	jobID := parts[0]
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}
	now := s.Now().UTC()

	switch {
	case action == "progress" && r.Method == http.MethodPost:
		var req contracts.JobProgressRequest
		if !decodeJSON(w, r, &req, maxBodyAgent) {
			return
		}
		cancelRequested := false
		err := s.Store.Update(r.Context(), func(st *store.State) error {
			j := st.Jobs[jobID]
			if j == nil || j.AgentID != agent.ID {
				return store.ErrNotFound
			}
			if j.State != store.JobLeased && j.State != store.JobRunning {
				return store.ErrConflict
			}
			if req.Progress < 0 {
				req.Progress = 0
			}
			if req.Progress > 100 {
				req.Progress = 100
			}
			j.State = store.JobRunning
			if j.StartedAt == nil {
				t := now
				j.StartedAt = &t
				j.Attempts++
				st.AppendJobEvent(contracts.JobEvent{JobID: jobID, Kind: "state", State: store.JobRunning, At: now})
			}
			if req.Progress > j.Progress {
				j.Progress = req.Progress
			}
			j.Message = req.Message
			j.BytesDone = req.BytesDone
			j.BytesTotal = req.BytesTotal
			j.UpdatedAt = now
			until := now.Add(leaseDuration)
			j.LeaseUntil = &until
			st.AppendJobEvent(contracts.JobEvent{JobID: jobID, Kind: "progress", Percent: j.Progress, Message: req.Message, At: now})
			cancelRequested = j.CancelRequestedAt != nil
			return nil
		})
		if err != nil {
			s.jobAgentErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, contracts.JobProgressResponse{CancelRequested: cancelRequested})
	case action == "log" && r.Method == http.MethodPost:
		var req contracts.JobLogRequest
		if !decodeJSON(w, r, &req, maxBodyAgent) {
			return
		}
		if len(req.Lines) > 500 {
			req.Lines = req.Lines[:500]
		}
		err := s.Store.UpdateLazy(r.Context(), func(st *store.State) error {
			j := st.Jobs[jobID]
			if j == nil || j.AgentID != agent.ID {
				return store.ErrNotFound
			}
			for _, l := range req.Lines {
				if l.At.IsZero() {
					l.At = now
				}
				st.AppendJobEvent(contracts.JobEvent{
					JobID: jobID, Kind: "log", Level: orDefault(l.Level, "info"),
					Message: truncate(l.Message, 500), At: l.At,
				})
			}
			return nil
		})
		if err != nil {
			s.jobAgentErr(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case action == "cancel" && r.Method == http.MethodGet:
		var status contracts.JobCancelStatus
		err := s.Store.View(r.Context(), func(st *store.State) error {
			j := st.Jobs[jobID]
			if j == nil || j.AgentID != agent.ID {
				return store.ErrNotFound
			}
			status.CancelRequested = j.CancelRequestedAt != nil
			return nil
		})
		if err != nil {
			s.jobAgentErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, status)
	case action == "vmware-credentials" && r.Method == http.MethodGet:
		s.agentVMwareCredentials(w, r, agent, jobID)
	case action == "complete" && r.Method == http.MethodPost:
		var req contracts.JobCompleteRequest
		if !decodeJSON(w, r, &req, maxBodyAgent) {
			return
		}
		if req.State != store.JobSucceeded && req.State != store.JobFailed && req.State != store.JobCanceled {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "state debe ser succeeded, failed o canceled")
			return
		}
		var finished *store.Job
		var sqlCertAlert *notifPayload
		err := s.Store.Update(r.Context(), func(st *store.State) error {
			j := st.Jobs[jobID]
			if j == nil || j.AgentID != agent.ID {
				return store.ErrNotFound
			}
			if j.State == store.JobSucceeded || j.State == store.JobFailed || j.State == store.JobCanceled {
				return store.ErrConflict
			}
			t := now
			j.State = req.State
			j.ErrorCode = req.ErrorCode
			j.ErrorMessage = truncate(req.ErrorMessage, 1000)
			j.Result = append([]byte(nil), req.Result...)
			if len(j.Result) > 512*1024 {
				j.Result = j.Result[:512*1024]
			}
			j.LeaseUntil = nil
			j.FinishedAt = &t
			j.UpdatedAt = t
			if req.State == store.JobSucceeded {
				j.Progress = 100
			}
			st.AppendJobEvent(contracts.JobEvent{JobID: jobID, Kind: "state", State: req.State, At: now})
			if req.State == store.JobFailed {
				s.alertFailedJob(j, st)
			}
			// Restore points de un backup exitoso.
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeBackupFile {
				s.recordRestorePoints(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeBackupImage {
				s.recordImageRestorePoint(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeBackupVM {
				s.recordVMRestorePoint(st, j, now)
			}
			if j.Type == contracts.JobTypeVMwareTest {
				// El test actualiza el estado de la instancia (ok o fallo).
				s.recordVMwareTestResult(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeVMwareInventory {
				// El inventario exitoso se cachea por instancia.
				s.recordVMwareInventory(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeVMwareBackup {
				s.recordVMwareRestorePoint(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeBackupLXC {
				s.recordLXCRestorePoint(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeBackupPVEHost {
				s.recordPVEHostRestorePoint(st, j, now)
			}
			if j.Type == contracts.JobTypeBackupPVEHost && j.PlanID != "" {
				if p := st.PVEHostPlans[j.PlanID]; p != nil {
					p.LastJobState = req.State
					p.UpdatedAt = now
				}
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeSQLBackup {
				sqlCertAlert = s.recordSQLRestorePoint(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeSQLCertBackup {
				s.recordSQLCertCustody(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypeSQLInventory {
				s.recordSQLInventory(st, j, now)
			}
			if req.State == store.JobSucceeded && j.Type == contracts.JobTypePGDump {
				s.recordPGRestorePoint(st, j, now)
			}
			cj := *j
			finished = &cj
			return nil
		})
		if err != nil {
			s.jobAgentErr(w, r, err)
			return
		}
		if sqlCertAlert != nil {
			s.raiseAlert(*sqlCertAlert)
		}
		if finished != nil && finished.Type == contracts.JobTypeRestoreFile && req.State == store.JobSucceeded {
			s.Logger.Info("restauración completada", "job_id", jobID, "agent_id", agent.ID)
		}
		if finished != nil && (req.State == store.JobFailed || req.State == store.JobCanceled) &&
			(finished.Type == contracts.JobTypeMigratePVESend ||
				finished.Type == contracts.JobTypeMigratePVERecv ||
				finished.Type == contracts.JobTypeMigrateVMwareToPVESend ||
				finished.Type == contracts.JobTypeMigratePhysicalToPVESend ||
				finished.Type == contracts.JobTypeMigrateLXCSend ||
				finished.Type == contracts.JobTypeMigrateLXCRecv ||
				finished.Type == contracts.JobTypeMigratePVEHostSend ||
				finished.Type == contracts.JobTypeMigratePVEHostRecv) {
			reason := "el job pareja terminó en estado " + req.State
			if req.ErrorMessage != "" {
				reason += ": " + req.ErrorMessage
			}
			s.cancelMigratePeer(r.Context(), jobID, reason)
		}
		if finished != nil {
			s.onJobCompletedForPVEOperation(r.Context(), finished)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Acción no encontrada")
	}
}

func (s *Server) jobAgentErr(w http.ResponseWriter, r *http.Request, err error) {
	switch err {
	case store.ErrNotFound:
		s.problem(w, r, http.StatusNotFound, "E_JOB_NOT_FOUND", "Job no encontrado para este agente")
	case store.ErrConflict:
		s.problem(w, r, http.StatusConflict, "E_JOB_STATE", "El job no está en un estado válido")
	default:
		s.internalError(w, r, err)
	}
}

// recordRestorePoints crea un punto de recuperación por cada snapshot del resultado.
func (s *Server) recordRestorePoints(st *store.State, j *store.Job, now time.Time) {
	var result contracts.BackupJobResult
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de backup no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	// Destino de almacenamiento del plan (repo Kopia del destino): permite
	// borrar/verificar el snapshot en el repositorio correcto.
	tgID := ""
	if p := st.Plans[j.PlanID]; p != nil {
		tgID = p.StorageTargetID
	}
	for _, sn := range result.Snapshots {
		if sn.ID == "" {
			continue
		}
		id, _ := newID()
		rp := &store.RestorePoint{
			ID: id, AgentID: j.AgentID, PlanID: j.PlanID, JobID: j.ID,
			Kind: "file", SnapshotID: sn.ID, RootObjectID: sn.RootObjectID,
			SourcePath: sn.Path, SourceHost: sn.SourceHost, SourceUser: sn.SourceUser,
			CreatedAt: now, StartTime: sn.StartTime, EndTime: sn.EndTime,
			SizeBytes: sn.SizeBytes, Files: sn.Files, Dirs: sn.Dirs, ErrorCount: sn.ErrorCount,
			VerifyState:      contracts.VerifyNone,
			TargetID:         tgID,
			RootSHA256:       sn.RootSHA256,
			ManifestObjectID: sn.ManifestObjectID,
		}
		st.RestorePoints[id] = rp
		if notif := s.evaluateBackupAnomaly(st, rp, now); notif != nil && s.notify != nil {
			s.notify.Enqueue(alertView(st.Alerts[st.AlertByKey(notif.Key).ID]))
		}
	}
}

// recordImageRestorePoint registra el punto de restauración de un backup de
// imagen completa (BACKUP_IMAGE): SnapshotID = clave del manifiesto en el destino.
func (s *Server) recordImageRestorePoint(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.ImageJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		s.Logger.Warn("payload de BACKUP_IMAGE no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	var result contracts.ImageJobResult
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de BACKUP_IMAGE no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	if result.ManifestKey == "" {
		s.Logger.Warn("BACKUP_IMAGE sin manifest_key", "job_id", j.ID)
		return
	}
	rootSHA := result.ManifestSHA256
	if len(result.Disks) > 0 && result.Disks[0].SHA256 != "" {
		rootSHA = result.Disks[0].SHA256
	}
	id, _ := newID()
	rp := &store.RestorePoint{
		ID: id, AgentID: j.AgentID, PlanID: j.PlanID, JobID: j.ID,
		Kind:       "image",
		SnapshotID: result.ManifestKey, TargetID: payload.StorageTargetID,
		SourcePath: "image/" + orDefault(payload.PlanName, payload.PlanID),
		CreatedAt:  now, StartTime: now, EndTime: now,
		SizeBytes:   result.BytesTotal,
		VerifyState: contracts.VerifyNone,
		RootSHA256:  rootSHA,
	}
	st.RestorePoints[id] = rp
	s.Logger.Info("punto de restauración de imagen registrado", "job_id", j.ID, "manifest", result.ManifestKey)
}

// recordVMRestorePoint registra el punto de restauración de un backup de VM
// de Proxmox: SnapshotID = clave del objeto manifiesto en el destino.
func (s *Server) recordVMRestorePoint(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.BackupVMJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		s.Logger.Warn("payload de BACKUP_VM no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	var result struct {
		ManifestID     string                      `json:"manifest_id"`
		ManifestKey    string                      `json:"manifest_key"`
		ManifestSHA256 string                      `json:"manifest_sha256,omitempty"`
		VMID           int                         `json:"vmid"`
		Name           string                      `json:"name"`
		Disks          []contracts.ImageDiskResult `json:"disks,omitempty"`
		BytesTotal     int64                       `json:"bytes_total"`
	}
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de BACKUP_VM no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	if result.ManifestKey == "" {
		s.Logger.Warn("BACKUP_VM sin manifiesto", "job_id", j.ID)
		return
	}
	rootSHA := result.ManifestSHA256
	if len(result.Disks) > 0 && result.Disks[0].SHA256 != "" {
		rootSHA = result.Disks[0].SHA256
	}
	id, _ := newID()
	rp := &store.RestorePoint{
		ID: id, AgentID: j.AgentID, JobID: j.ID,
		Kind:       "vm",
		SnapshotID: result.ManifestKey, TargetID: payload.StorageTargetID,
		SourcePath: fmt.Sprintf("pve/%s/%d", payload.InstanceID, result.VMID),
		CreatedAt:  now, StartTime: now, EndTime: now,
		SizeBytes:   result.BytesTotal,
		VerifyState: contracts.VerifyNone,
		RootSHA256:  rootSHA,
	}
	st.RestorePoints[id] = rp
	s.Logger.Info("punto de restauración de VM registrado", "job_id", j.ID,
		"vmid", result.VMID, "manifest", result.ManifestKey)
}

// recordLXCRestorePoint registra el punto de restauración de un backup de
// contenedor LXC de Proxmox: SnapshotID = clave del manifiesto en el destino.
func (s *Server) recordLXCRestorePoint(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.BackupLXCJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		s.Logger.Warn("payload de BACKUP_LXC no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	var result struct {
		ManifestID     string `json:"manifest_id"`
		ManifestKey    string `json:"manifest_key"`
		ManifestSHA256 string `json:"manifest_sha256,omitempty"`
		ArchiveSHA256  string `json:"archive_sha256,omitempty"`
		VMID           int    `json:"vmid"`
		Name           string `json:"name"`
		BytesTotal     int64  `json:"bytes_total"`
	}
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de BACKUP_LXC no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	if result.ManifestKey == "" {
		s.Logger.Warn("BACKUP_LXC sin manifiesto", "job_id", j.ID)
		return
	}
	rootSHA := result.ArchiveSHA256
	if rootSHA == "" {
		rootSHA = result.ManifestSHA256
	}
	id, _ := newID()
	rp := &store.RestorePoint{
		ID: id, AgentID: j.AgentID, JobID: j.ID,
		Kind:       "lxc",
		SnapshotID: result.ManifestKey, TargetID: payload.StorageTargetID,
		SourcePath: fmt.Sprintf("pve/%s/%d", payload.InstanceID, result.VMID),
		CreatedAt:  now, StartTime: now, EndTime: now,
		SizeBytes:   result.BytesTotal,
		VerifyState: contracts.VerifyNone,
		RootSHA256:  rootSHA,
	}
	st.RestorePoints[id] = rp
	s.Logger.Info("punto de restauración de LXC registrado", "job_id", j.ID,
		"vmid", result.VMID, "manifest", result.ManifestKey)
}

// recordPVEHostRestorePoint registra el punto de restauración de configuración
// de un nodo Proxmox VE (Kind "pve_host").
func (s *Server) recordPVEHostRestorePoint(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.BackupPVEHostJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		s.Logger.Warn("payload de BACKUP_PVE_HOST no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	var result contracts.PVEHostBackupResult
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de BACKUP_PVE_HOST no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	if result.ManifestKey == "" {
		s.Logger.Warn("BACKUP_PVE_HOST sin manifiesto", "job_id", j.ID)
		return
	}
	rootSHA := result.ArchiveSHA256
	if rootSHA == "" {
		rootSHA = result.ManifestSHA256
	}
	id, _ := newID()
	st.RestorePoints[id] = &store.RestorePoint{
		ID: id, AgentID: j.AgentID, JobID: j.ID,
		Kind:       "pve_host",
		SnapshotID: result.ManifestKey, TargetID: payload.StorageTargetID,
		SourcePath: fmt.Sprintf("pve/%s/host", payload.InstanceID),
		SourceHost: result.Node,
		CreatedAt:  now, StartTime: now, EndTime: now,
		SizeBytes:   result.BytesTotal,
		VerifyState: contracts.VerifyNone,
		RootSHA256:  rootSHA,
	}
	s.Logger.Info("punto de restauración de configuración PVE registrado", "job_id", j.ID,
		"node", result.Node, "manifest", result.ManifestKey)
}

// recordSQLRestorePoint registra el punto de restauración de un backup SQL
// Server (Kind "sql"): SnapshotID = URI del objeto en el destino. Los LSN
// del resultado (texto) permiten reconstruir la cadena para PITR (RF-42).
// Devuelve una alerta si el backup iba cifrado y el certificado no tiene
// custodia registrada (RF-45): el caller la levanta FUERA del Update.
func (s *Server) recordSQLRestorePoint(st *store.State, j *store.Job, now time.Time) *notifPayload {
	var payload contracts.SQLBackupJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		s.Logger.Warn("payload de SQL_BACKUP no interpretable", "job_id", j.ID, "error", err.Error())
		return nil
	}
	var result contracts.SQLBackupJobResult
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de SQL_BACKUP no interpretable", "job_id", j.ID, "error", err.Error())
		return nil
	}
	if result.RepoURI == "" {
		s.Logger.Warn("resultado de SQL_BACKUP sin repo_uri", "job_id", j.ID)
		return nil
	}
	id, _ := newID()
	start, end := now, now
	if t, perr := time.Parse(time.RFC3339, result.BackupStart); perr == nil {
		start = t
	}
	if t, perr := time.Parse(time.RFC3339, result.BackupFinish); perr == nil {
		end = t
	}
	rp := &store.RestorePoint{
		ID: id, AgentID: j.AgentID, PlanID: j.PlanID, JobID: j.ID,
		Kind:       "sql",
		SnapshotID: result.RepoURI, TargetID: payload.StorageTargetID,
		SourcePath: "sql/" + payload.Server + "/" + payload.Database,
		CreatedAt:  now,
		StartTime:  start,
		EndTime:    end,
		SizeBytes:  result.SizeBytes,
		VerifyState: func() string {
			if result.Verified {
				return contracts.VerifyOK
			}
			return contracts.VerifyNone
		}(),
		SQL: &store.SQLBackupMeta{
			Instance:    payload.Server,
			Database:    payload.Database,
			BackupType:  result.Type,
			RepoURI:     result.RepoURI,
			DatabaseLSN: result.DatabaseLSN,
			FirstLSN:    result.FirstLSN,
			LastLSN:     result.LastLSN,
			Checksum:    result.Checksum,
			Compression: result.Compression,
			Verified:    result.Verified,
		},
	}
	st.RestorePoints[id] = rp
	s.Logger.Info("punto de restauración SQL registrado", "job_id", j.ID,
		"database", payload.Database, "type", result.Type, "repo", result.RepoURI)

	// RF-45: medio cifrado sin custodia del certificado = irrecuperable.
	if result.Encrypted {
		custodied := false
		if result.CertName != "" {
			if c := st.SQLCerts[result.CertName]; c != nil && c.CertURI != "" && c.PvkURI != "" {
				custodied = true
			}
		}
		if !custodied {
			name := result.CertName
			if name == "" {
				name = "desconocido"
			}
			return &notifPayload{
				Key:      "sql-cert-custody:" + name,
				Kind:     "sql_cert_missing",
				Severity: contracts.SeverityCritical,
				Title:    "Backup cifrado sin certificado custodiado",
				Detail: "El backup de " + payload.Database + " se cifró con el certificado " + name +
					" pero no hay custodia (.cer/.pvk) registrada: sin ella el medio es irrecuperable. " +
					"Lanza una custodia (SQL_CERTBACKUP) para ese certificado.",
				AgentID: j.AgentID, JobID: j.ID,
			}
		}
	}
	return nil
}

// recordPGRestorePoint registra el punto de restauración de un dump
// PostgreSQL (Kind "pg"): SnapshotID = URI del objeto en el destino.
func (s *Server) recordPGRestorePoint(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.PGDumpJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		s.Logger.Warn("payload de PG_DUMP no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	var result contracts.PGDumpJobResult
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de PG_DUMP no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	if result.RepoURI == "" {
		s.Logger.Warn("resultado de PG_DUMP sin repo_uri", "job_id", j.ID)
		return
	}
	id, _ := newID()
	rp := &store.RestorePoint{
		ID: id, AgentID: j.AgentID, PlanID: j.PlanID, JobID: j.ID,
		Kind:       "pg",
		SnapshotID: result.RepoURI, TargetID: payload.StorageTargetID,
		SourcePath: "pg/" + payload.Host + "/" + payload.Database,
		CreatedAt:  now,
		StartTime:  now.Add(-time.Duration(result.DurationSec * float64(time.Second))),
		EndTime:    now,
		SizeBytes:  result.SizeBytes,
		VerifyState: func() string {
			if result.Verified {
				return contracts.VerifyOK
			}
			return contracts.VerifyNone
		}(),
		PG: &store.PGBackupMeta{
			Host: payload.Host, Port: payload.Port, Database: payload.Database,
			RepoURI: result.RepoURI, Verified: result.Verified, SizeBytes: result.SizeBytes,
		},
	}
	st.RestorePoints[id] = rp
	s.Logger.Info("punto de restauración PG registrado", "job_id", j.ID,
		"database", payload.Database, "repo", result.RepoURI)
}

// sqlInventoryKey es la clave de caché del inventario SQL por
// agente+servidor+instancia.
func sqlInventoryKey(agentID, server, instance string) string {
	return agentID + "|" + server + "|" + instance
}

// recordSQLInventory cachea el inventario de bases de un job
// SQL_INVENTORY exitoso. La consulta el panel al elegir el nodo
// (GET /api/v1/admin/sql/databases).
func (s *Server) recordSQLInventory(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.SQLInventoryJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		s.Logger.Warn("payload de SQL_INVENTORY no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	var result contracts.SQLInventoryJobResult
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de SQL_INVENTORY no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	st.SQLInventories[sqlInventoryKey(j.AgentID, payload.Server, payload.Instance)] = &store.SQLInventorySnapshot{
		AgentID:   j.AgentID,
		Server:    payload.Server,
		Instance:  payload.Instance,
		Items:     result.Items,
		UpdatedAt: now,
	}
	s.Logger.Info("inventario SQL cacheado", "job_id", j.ID,
		"agent_id", j.AgentID, "server", payload.Server, "bases", len(result.Items))
}

// recordSQLCertCustody actualiza el registro de custodia de un certificado
// (RF-45) con las URIs del .cer/.pvk transferidos al destino, y resuelve
// las alertas de custodia pendientes de ese certificado.
func (s *Server) recordSQLCertCustody(st *store.State, j *store.Job, now time.Time) {
	var payload contracts.SQLCertBackupJobPayload
	if err := json.Unmarshal(j.Payload, &payload); err != nil {
		s.Logger.Warn("payload de SQL_CERTBACKUP no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}
	var result contracts.SQLCertBackupJobResult
	if err := json.Unmarshal(j.Result, &result); err != nil {
		s.Logger.Warn("resultado de SQL_CERTBACKUP no interpretable", "job_id", j.ID, "error", err.Error())
		return
	}

	cert := st.SQLCerts[result.CertName]
	if cert == nil {
		cert = &store.SQLCertificate{
			Name: result.CertName, Server: payload.Server, Instance: payload.Instance,
			TargetID: payload.StorageTargetID, CreatedAt: now,
		}
		st.SQLCerts[result.CertName] = cert
	}
	cert.CertURI = result.CertURI
	cert.PvkURI = result.PvkURI
	cert.LastBackupAt = now

	// Resuelve la alerta de custodia pendiente de este certificado, si hay.
	key := "sql-cert-custody:" + result.CertName
	if al := st.AlertByKey(key); al != nil && al.State != contracts.AlertResolved {
		al.State = contracts.AlertResolved
		al.ResolvedBy = "system"
		al.ResolvedAt = &now
	}
	s.Logger.Info("custodia de certificado registrada", "job_id", j.ID,
		"cert", result.CertName, "cert_uri", result.CertURI)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// handleRepoCredentials entrega la credencial Kopia del agente.
// Con ?target=<id> entrega las credenciales del repositorio de ese destino
// de almacenamiento (solo si el agente tiene un plan que lo use).
func (s *Server) handleRepoCredentials(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	agent, ok := s.requireAgent(w, r)
	if !ok {
		return
	}
	targetID := strings.TrimSpace(r.URL.Query().Get("target"))
	if targetID != "" {
		s.handleTargetRepoCredentials(w, r, agent, targetID)
		return
	}
	var repoCfg struct {
		Kind        string
		URL         string
		Fingerprint string
		Path        string
	}
	if s.Kopia != nil {
		repoCfg.Kind = s.Kopia.Kind()
		repoCfg.URL = s.Kopia.ServerURL
		repoCfg.Fingerprint = s.Kopia.ServerFingerprint
		repoCfg.Path = s.Kopia.RepoPath
	}
	if repoCfg.Kind == "" {
		s.problem(w, r, http.StatusNotFound, "E_REPO_UNCONFIGURED", "No hay repositorio configurado")
		return
	}
	ttl := time.Hour
	now := s.Now().UTC()
	var out contracts.RepositoryCredentials
	var rc *store.RepoCredential

	err := s.Store.Update(r.Context(), func(st *store.State) error {
		// Filesystem: todos los agentes comparten la contraseña del repositorio
		// (el aislamiento por agente exige un Kopia Repository Server con ACL).
		if repoCfg.Kind == "filesystem" {
			out = contracts.RepositoryCredentials{
				RepositoryID: "primary", Kind: repoCfg.Kind,
				Path: repoCfg.Path, Password: s.Kopia.Password,
				Version: 1, IssuedAt: now, ExpiresAt: now.Add(ttl),
			}
			return nil
		}
		rc = st.RepoCreds[agent.ID]
		if rc == nil {
			pw, err := auth.NewSecret(24)
			if err != nil {
				return err
			}
			rc = &store.RepoCredential{
				AgentID: agent.ID, Username: "agent-" + agent.ID[:8], Hostname: strings.ToLower(agent.Hostname),
				PasswordEnc: s.Box.MustSeal(pw), Version: 1, CreatedAt: now, RotatedAt: now,
			}
			st.RepoCreds[agent.ID] = rc
		} else if rc.Hostname != strings.ToLower(rc.Hostname) {
			// Auto-curación: usuarios anteriores a 0.5 con hostname en mayúsculas.
			rc.Hostname = strings.ToLower(rc.Hostname)
		}
		return nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if repoCfg.Kind == "server" {
		// El usuario debe existir en el repositorio antes de entregar la
		// credencial. Es idempotente: si hay deriva (rotación fallida,
		// usuario borrado a mano), aquí converge.
		pw, err := s.Box.Open(rc.PasswordEnc)
		if err != nil {
			s.problem(w, r, http.StatusInternalServerError, "E_SECRETS", "No se pudo descifrar la credencial del repositorio")
			return
		}
		if err := s.Kopia.ProvisionRepoUser(r.Context(), rc.Username, rc.Hostname, pw); err != nil {
			s.Logger.Warn("no se pudo aprovisionar el usuario del repositorio", "agent_id", agent.ID, "error", err.Error())
			s.problem(w, r, http.StatusBadGateway, "E_REPO_PROVISION", "El repositorio no aceptó el usuario del agente; reintenta")
			return
		}
		out = contracts.RepositoryCredentials{
			RepositoryID: "primary", Kind: repoCfg.Kind,
			URL: repoCfg.URL, Fingerprint: repoCfg.Fingerprint,
			Username: rc.Username, Hostname: rc.Hostname, Path: repoCfg.Path,
			Password: pw, Version: rc.Version, IssuedAt: now, ExpiresAt: now.Add(ttl),
		}
	}
	_ = ttl
	writeJSON(w, http.StatusOK, out)
}

// handleTargetRepoCredentials entrega las credenciales del repositorio Kopia
// de un destino de almacenamiento: solo a agentes con un plan asignado
// (directo o por grupo) que use ese destino, y aprovisiona el repo si hace
// falta (connect o create sobre el bucket S3 o la ruta física).
func (s *Server) handleTargetRepoCredentials(w http.ResponseWriter, r *http.Request, agent store.Agent, targetID string) {
	now := s.Now().UTC()
	var target *store.StorageTarget
	var pw string
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		target = st.Storage[targetID]
		if target == nil || !target.Enabled {
			return errAbort
		}
		authorized := false
		plans, perr := s.effectivePlans(st, agent.ID, now)
		if perr != nil {
			return perr
		}
		for _, ep := range plans {
			if ep.Plan.StorageTargetID == targetID {
				authorized = true
				break
			}
		}
		// Los jobs ad-hoc de VM/LXC (backup/restore desde Proxmox) y del
		// motor SQL (RF-40) no llevan plan: el agente recibe credenciales
		// mientras tenga un job activo que use ese destino.
		if !authorized {
			for _, j := range st.Jobs {
				if j.AgentID != agent.ID || j.Payload == nil {
					continue
				}
				if j.Type != contracts.JobTypeBackupVM && j.Type != contracts.JobTypeRestoreVM &&
					j.Type != contracts.JobTypeBackupLXC && j.Type != contracts.JobTypeRestoreLXC &&
					j.Type != contracts.JobTypeBackupPVEHost && j.Type != contracts.JobTypeRestorePVEHost &&
					j.Type != contracts.JobTypeSQLBackup && j.Type != contracts.JobTypeSQLRestore &&
					j.Type != contracts.JobTypeSQLVerify && j.Type != contracts.JobTypeSQLCertBackup &&
					j.Type != contracts.JobTypePGDump && j.Type != contracts.JobTypePGRestore &&
					j.Type != contracts.JobTypePGVerify &&
					j.Type != contracts.JobTypeVMwareBackup && j.Type != contracts.JobTypeVMwareRestore {
					continue
				}
				if j.State != store.JobPending && j.State != store.JobLeased && j.State != store.JobRunning {
					continue
				}
				var p struct {
					StorageTargetID string `json:"storage_target_id"`
				}
				if json.Unmarshal(j.Payload, &p) == nil && p.StorageTargetID == targetID {
					authorized = true
					break
				}
			}
		}
		if !authorized {
			return errAbort
		}
		// Destinos SMB: sin repositorio Kopia (kopia no escribe en
		// compartidas sin montar). Las credenciales sirven para el upload
		// directo de imagen/VM/LXC; no se aprovisiona nada.
		if target.IsSMB() {
			if target.RepoPasswordEnc != "" {
				if _, oerr := s.Box.Open(target.RepoPasswordEnc); oerr != nil {
					return fmt.Errorf("contraseña del repo: %w", oerr)
				}
			}
			return nil
		}
		var eerr error
		pw, eerr = s.storageEnsureRepo(r.Context(), target)
		return eerr
	})
	if err == errAbort {
		s.problem(w, r, http.StatusForbidden, "E_FORBIDDEN",
			"El destino no existe o el agente no tiene ningún plan asignado que lo use")
		return
	}
	if err != nil {
		s.problem(w, r, http.StatusBadGateway, "E_REPO_PROVISION", err.Error())
		return
	}
	// Contraseña SMB descifrada para las credenciales del agente.
	smbPass := ""
	if target.IsSMB() && target.SMBPasswordEnc != "" {
		var oerr error
		if smbPass, oerr = s.Box.Open(target.SMBPasswordEnc); oerr != nil {
			s.problem(w, r, http.StatusInternalServerError, "E_SECRETS",
				"No se pudo descifrar la contraseña SMB del destino")
			return
		}
	}
	// Ruta física: credenciales de repo filesystem (sin secretos S3).
	if target.IsFilesystem() {
		credPath := target.RepoPath()
		if target.IsSMB() {
			// La ruta SMB no puede pasar por filepath.Join (destruiría el
			// //servidor/recurso); el prefijo va como subdirectorio del URI.
			credPath = contracts.NormalizeSMBPath(target.Path + "/" + strings.Trim(target.Prefix, "/"))
		}
		writeJSON(w, http.StatusOK, contracts.RepositoryCredentials{
			RepositoryID: targetID, Kind: contracts.RepoKindFilesystem,
			Path:    credPath,
			SMBUser: target.SMBUser, SMBPassword: smbPass, SMBDomain: target.SMBDomain,
			Password: pw, Version: 1,
			IssuedAt: now, ExpiresAt: now.Add(time.Hour),
		})
		return
	}
	sk, err := s.Box.Open(target.SecretKeyEnc)
	if err != nil {
		s.problem(w, r, http.StatusInternalServerError, "E_SECRETS",
			"No se pudo descifrar la clave del destino")
		return
	}
	region := target.Region
	if region == "" {
		region = contracts.DetectS3Region(target.Endpoint)
	}
	writeJSON(w, http.StatusOK, contracts.RepositoryCredentials{
		RepositoryID: targetID, Kind: contracts.RepoKindS3,
		Endpoint: target.Endpoint, Bucket: target.Bucket,
		Prefix: strings.Trim(target.Prefix, "/"), Region: region, NoTLS: target.NoTLS,
		AccessKey: target.AccessKey, SecretKey: sk,
		Password: pw, Version: 1,
		IssuedAt: now, ExpiresAt: now.Add(time.Hour),
	})
}

// keep pki import used when CA nil-checking
var _ = pki.AgentURIPrefix
