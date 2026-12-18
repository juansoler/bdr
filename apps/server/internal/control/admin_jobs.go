package control

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/auth"
	"github.com/juansoler/bdr/apps/server/internal/store"
	"github.com/juansoler/bdr/packages/contracts"
	pkgimg "github.com/juansoler/bdr/packages/image"

	"github.com/minio/minio-go/v7"
)

func jobView(j *store.Job) contracts.JobView {
	v := contracts.JobView{
		ID: j.ID, Type: j.Type, State: j.State, AgentID: j.AgentID, PlanID: j.PlanID,
		RestorePointID: j.RestorePointID, Trigger: j.Trigger,
		Progress: j.Progress, Message: j.Message,
		BytesDone: j.BytesDone, BytesTotal: j.BytesTotal,
		ErrorCode: j.ErrorCode, ErrorMessage: j.ErrorMessage,
		Attempts: j.Attempts, MaxAttempts: j.MaxAttempts, RetryOf: j.RetryOf,
		CreatedBy: j.CreatedBy,
		CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt,
		StartedAt: j.StartedAt, FinishedAt: j.FinishedAt,
		LeaseUntil: j.LeaseUntil, CancelRequestedAt: j.CancelRequestedAt,
	}
	if len(j.Payload) > 0 {
		v.Payload = json.RawMessage(redactSensitiveJSON(j.Payload))
	}
	if len(j.Result) > 0 {
		v.Result = json.RawMessage(redactSensitiveJSON(j.Result))
	}
	return v
}

// jobViewForAgent devuelve el JobView íntegro para el agente autenticado por
// mTLS (sin redactar el payload de entrada; p. ej. contraseñas de custodia).
func jobViewForAgent(j *store.Job) contracts.JobView {
	v := jobView(j)
	if len(j.Payload) > 0 {
		v.Payload = append(json.RawMessage(nil), j.Payload...)
	}
	return v
}

// redactSensitiveJSON sustituye los valores de claves sensibles (contraseñas,
// secretos, tokens) antes de exponer el payload/result de un job por la API:
// el listado y el detalle son legibles por el rol viewer y, p. ej., el job de
// custodia de certificados SQL lleva la contraseña de la clave privada.
func redactSensitiveJSON(raw []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return raw
	}
	redacted := false
	for k := range m {
		if _, isBool := m[k].(bool); isBool {
			continue
		}
		lk := strings.ToLower(k)
		if strings.Contains(lk, "password") || strings.Contains(lk, "secret") || strings.Contains(lk, "token") {
			m[k] = "[REDACTED]"
			redacted = true
		}
	}
	if !redacted {
		return raw
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

// --- Lista y detalle ---

func (s *Server) handleAdminJobs(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	r, _, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	q := r.URL.Query()
	agentID := q.Get("agent_id")
	state := q.Get("state")
	planID := q.Get("plan_id")
	limit := atoiDefault(q.Get("limit"), 100)
	if limit > 500 {
		limit = 500
	}
	cursor := q.Get("cursor")
	var before time.Time
	if cursor != "" {
		if t, err := time.Parse(time.RFC3339Nano, cursor); err == nil {
			before = t
		}
	}
	items := []contracts.JobView{}
	var next string
	err := s.Store.View(r.Context(), func(st *store.State) error {
		var jobs []*store.Job
		for _, j := range st.Jobs {
			if agentID != "" && j.AgentID != agentID {
				continue
			}
			if state != "" && j.State != state {
				continue
			}
			if planID != "" && j.PlanID != planID {
				continue
			}
			if !before.IsZero() && !j.CreatedAt.Before(before) {
				continue
			}
			jobs = append(jobs, j)
		}
		sort.Slice(jobs, func(i, j int) bool { return jobs[i].CreatedAt.After(jobs[j].CreatedAt) })
		for i, j := range jobs {
			if i >= limit {
				next = jobs[i].CreatedAt.UTC().Format(time.RFC3339Nano)
				break
			}
			items = append(items, jobView(j))
		}
		return nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, contracts.JobList{Items: items, NextCursor: next})
}

func (s *Server) handleAdminJob(w http.ResponseWriter, r *http.Request) {
	rest := pathID("/api/v1/admin/jobs/", r.URL.Path)
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Job no encontrado")
		return
	}
	id := parts[0]
	switch {
	case len(parts) == 1:
		s.jobDetail(w, r, id)
	case len(parts) == 2 && parts[1] == "events":
		s.jobEvents(w, r, id)
	case len(parts) == 2 && parts[1] == "cancel":
		s.jobCancel(w, r, id)
	case len(parts) == 2 && parts[1] == "retry":
		s.jobRetry(w, r, id)
	case len(parts) == 2 && parts[1] == "cleanup-incomplete":
		s.jobCleanupIncomplete(w, r, id)
	default:
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Ruta no encontrada")
	}
}

func (s *Server) jobDetail(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	r, _, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	var out *contracts.JobView
	err := s.Store.View(r.Context(), func(st *store.State) error {
		j := st.Jobs[id]
		if j == nil {
			return store.ErrNotFound
		}
		v := jobView(j)
		out = &v
		return nil
	})
	if err != nil {
		s.jobAdminErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, *out)
}

func (s *Server) jobAdminErr(w http.ResponseWriter, r *http.Request, err error) {
	if err == store.ErrNotFound {
		s.problem(w, r, http.StatusNotFound, "E_JOB_NOT_FOUND", "Job no encontrado")
		return
	}
	s.internalError(w, r, err)
}

// --- Eventos (JSON paginado y SSE) ---

func (s *Server) jobEvents(w http.ResponseWriter, r *http.Request, id string) {
	wantsSSE := strings.Contains(r.Header.Get("Accept"), "text/event-stream")
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	r, _, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	after := atoiDefault(r.URL.Query().Get("after"), 0)

	if !wantsSSE {
		var all []contracts.JobEvent
		err := s.Store.View(r.Context(), func(st *store.State) error {
			if st.Jobs[id] == nil {
				return store.ErrNotFound
			}
			for _, ev := range st.JobEvents[id] {
				if ev.Seq > after {
					all = append(all, ev)
				}
			}
			return nil
		})
		if err != nil {
			s.jobAdminErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, contracts.JobEventList{Items: all})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	flush := func() { _ = rc.Flush() }
	flush()

	ctx := r.Context()
	lastSeq := after
	deadline := time.Now().Add(15 * time.Second)
	for {
		var events []contracts.JobEvent
		var jobState string
		exists := false
		_ = s.Store.View(ctx, func(st *store.State) error {
			j := st.Jobs[id]
			if j == nil {
				return store.ErrNotFound
			}
			exists = true
			jobState = j.State
			for _, ev := range st.JobEvents[id] {
				if ev.Seq > lastSeq {
					events = append(events, ev)
					lastSeq = ev.Seq
				}
			}
			return nil
		})
		if !exists {
			return
		}
		for _, ev := range events {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Kind, marshalCompact(ev))
		}
		if len(events) > 0 {
			flush()
		}
		if contracts.JobStateFinal(jobState) && len(events) == 0 {
			fmt.Fprintf(w, "event: done\ndata: {\"job_id\":%q,\"state\":%q}\n\n", id, jobState)
			flush()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			fmt.Fprint(w, ": keepalive\n\n")
			flush()
			deadline = time.Now().Add(15 * time.Second)
		}
	}
}

func marshalCompact(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// --- Backup bajo demanda ---

func (s *Server) agentBackupNow(w http.ResponseWriter, r *http.Request, agentID string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	s.withIdempotency(w, r, a, func() (int, any) {
		var req contracts.BackupRequest
		if !decodeJSON(w, r, &req, maxBodyAdmin) {
			return 0, nil
		}
		now := s.Now().UTC()
		var job *store.Job
		status, msg := http.StatusInternalServerError, ""
		err := s.Store.Update(r.Context(), func(st *store.State) error {
			ag := st.Agents[agentID]
			if ag == nil {
				status, msg = http.StatusNotFound, "Agente no encontrado"
				return errAbort
			}
			if ag.RevokedAt != nil {
				status, msg = http.StatusConflict, "El agente está revocado"
				return errAbort
			}
			var plan *store.Plan
			if req.PlanID != "" {
				plan = st.Plans[req.PlanID]
				if plan == nil {
					status, msg = http.StatusNotFound, "Plan no encontrado"
					return errAbort
				}
			} else {
				eff, _ := s.effectivePlans(st, agentID, now)
				for _, e := range eff {
					if e.Plan.Enabled {
						plan = st.Plans[e.Plan.ID]
						break
					}
				}
			}
			if plan == nil || !plan.Enabled {
				status, msg = http.StatusBadRequest, "El agente no tiene un plan habilitado"
				return errAbort
			}
			if planHasPendingJob(st, agentID, plan.ID) {
				status, msg = http.StatusConflict, "Ya hay un job en curso o en cola para este plan"
				return errAbort
			}
			var jtype string
			var payload []byte
			var retentionDays int
			if tg := st.Storage[plan.StorageTargetID]; tg != nil {
				retentionDays = tg.RetentionDays
			}
			if plan.Kind == "image" {
				jtype = contracts.JobTypeBackupImage
				payload, _ = json.Marshal(contracts.ImageJobPayload{
					PlanID: plan.ID, PlanName: plan.Name,
					Disks:           plan.Disks,
					Excludes:        plan.Excludes,
					StorageTargetID: plan.StorageTargetID,
					RetentionDays:   retentionDays,
					ResumePrefix:    latestUnfinishedPlanPrefix(st, agentID, plan.ID, plan.StorageTargetID),
				})
			} else {
				jtype = contracts.JobTypeBackupFile
				payload, _ = json.Marshal(contracts.BackupJobPayload{
					PlanID: plan.ID, PlanName: plan.Name,
					Paths: plan.Paths, Excludes: plan.Excludes,
					Retention:       &plan.Retention,
					StorageTargetID: plan.StorageTargetID,
				})
			}
			id, _ := newID()
			j := &store.Job{
				ID: id, Type: jtype, State: store.JobPending,
				AgentID: agentID, PlanID: plan.ID, Trigger: "manual",
				Payload: payload, MaxAttempts: 3, CreatedBy: a.auditName(),
				CreatedAt: now, UpdatedAt: now,
			}
			st.Jobs[id] = j
			st.AppendJobEvent(contracts.JobEvent{JobID: id, Kind: "state", State: store.JobPending, At: now})
			job = j
			return nil
		})
		if err == errAbort {
			s.problem(w, r, status, codeForStatus(status), msg)
			return 0, nil
		}
		if err != nil {
			return 0, errInternal{err}
		}
		s.audit(r, a, "backup.started", "agent", agentID, "ok", map[string]string{"job": job.ID, "plan": job.PlanID})
		s.Logger.Info("backup job created", "job_id", job.ID, "agent_id", agentID, "plan_id", job.PlanID)
		return http.StatusAccepted, contracts.BackupResponse{JobID: job.ID, State: job.State}
	})
}

var errAbort = &codedError{"abort"}

func planHasPendingJob(st *store.State, agentID, planID string) bool {
	for _, j := range st.Jobs {
		if j.AgentID == agentID && j.PlanID == planID &&
			(j.State == store.JobPending || j.State == store.JobLeased || j.State == store.JobRunning) {
			return true
		}
	}
	return false
}

// --- Cancel y retry ---

func (s *Server) jobCancel(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	now := s.Now().UTC()
	err := s.Store.Update(r.Context(), func(st *store.State) error {
		j := st.Jobs[id]
		if j == nil {
			return store.ErrNotFound
		}
		switch j.State {
		case store.JobPending:
			j.State = store.JobCanceled
			j.ErrorCode = "E_CANCELED"
			j.ErrorMessage = "Cancelado por el usuario"
			t := now
			j.FinishedAt = &t
			j.UpdatedAt = now
			st.AppendJobEvent(contracts.JobEvent{JobID: id, Kind: "state", State: store.JobCanceled, At: now})
		case store.JobLeased, store.JobRunning:
			if j.CancelRequestedAt == nil {
				j.CancelRequestedAt = &now
				st.AppendJobEvent(contracts.JobEvent{JobID: id, Kind: "state", State: "cancel_requested", At: now})
			}
			// Un job leased que el agente nunca ha empezado a ejecutar
			// (sin StartedAt) no puede abortar por sí mismo: se cancela
			// en el servidor al momento. Los en marcha esperan al agente,
			// que los aborta vía el cancel del heartbeat.
			if j.State == store.JobLeased && j.StartedAt == nil {
				j.State = store.JobCanceled
				j.ErrorCode = "E_CANCELED"
				j.ErrorMessage = "Cancelado en cola por el usuario"
				j.FinishedAt = &now
				j.UpdatedAt = now
				if j.LeaseUntil != nil {
					j.LeaseUntil = nil
				}
				st.AppendJobEvent(contracts.JobEvent{JobID: id, Kind: "state", State: store.JobCanceled, At: now})
			}
		default:
			return store.ErrConflict
		}
		return nil
	})
	if err != nil {
		if err == store.ErrNotFound {
			s.problem(w, r, http.StatusNotFound, "E_JOB_NOT_FOUND", "Job no encontrado")
			return
		}
		if err == store.ErrConflict {
			s.problem(w, r, http.StatusConflict, "E_JOB_STATE", "El job ya está terminado")
			return
		}
		s.internalError(w, r, err)
		return
	}
	s.cancelMigratePeer(r.Context(), id, "migración cancelada por el usuario")
	s.audit(r, a, "job.cancel_requested", "job", id, "ok", nil)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) jobRetry(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	s.withIdempotency(w, r, a, func() (int, any) {
		now := s.Now().UTC()
		var newJob *store.Job
		status, msg := http.StatusInternalServerError, ""
		err := s.Store.Update(r.Context(), func(st *store.State) error {
			j := st.Jobs[id]
			if j == nil {
				status, msg = http.StatusNotFound, "Job no encontrado"
				return errAbort
			}
			if j.State != store.JobFailed && j.State != store.JobExpired && j.State != store.JobCanceled {
				status, msg = http.StatusConflict, "Solo se reintentan jobs fallidos, expirados o cancelados"
				return errAbort
			}
			for _, other := range st.Jobs {
				if other.RetryOf == j.ID && (other.State == store.JobPending || other.State == store.JobLeased || other.State == store.JobRunning) {
					status, msg = http.StatusConflict, "Ya existe un reintento en curso"
					return errAbort
				}
			}
			if j.PlanID != "" && planHasPendingJob(st, j.AgentID, j.PlanID) &&
				(j.Type == contracts.JobTypeBackupFile || j.Type == contracts.JobTypeBackupImage) {
				status, msg = http.StatusConflict, "Ya hay un job en curso para este plan"
				return errAbort
			}
			nid, _ := newID()
			nj := &store.Job{
				ID: nid, Type: j.Type, State: store.JobPending,
				AgentID: j.AgentID, PlanID: j.PlanID, RestorePointID: j.RestorePointID,
				Trigger: "retry", Payload: buildRetryPayload(st, j),
				Attempts: j.Attempts, MaxAttempts: j.MaxAttempts, RetryOf: j.ID,
				CreatedBy: a.auditName(), CreatedAt: now, UpdatedAt: now,
			}
			st.Jobs[nid] = nj
			st.AppendJobEvent(contracts.JobEvent{JobID: nid, Kind: "state", State: store.JobPending, At: now})
			newJob = nj
			return nil
		})
		if err == errAbort {
			s.problem(w, r, status, codeForStatus(status), msg)
			return 0, nil
		}
		if err != nil {
			return 0, errInternal{err}
		}
		s.audit(r, a, "job.retried", "job", id, "ok", map[string]string{"new_job": newJob.ID})
		return http.StatusAccepted, contracts.BackupResponse{JobID: newJob.ID, State: newJob.State}
	})
}

// buildRetryPayload clona el payload del job fallido e inyecta resume_prefix
// para backups por segmentos (imagen, VM, LXC) cuando existe una carpeta
// incompleta sin limpiar en la cadena de reintentos. Así un reintento lanzado
// al día siguiente reutiliza los objetos del día anterior en vez de empezar de
// cero en una carpeta con la fecha nueva.
func buildRetryPayload(st *store.State, j *store.Job) []byte {
	raw := append([]byte(nil), j.Payload...)
	if j == nil || !jobRequiresStructure(j.Type) {
		return raw
	}
	resume := resolveRetryResumePrefix(st, j)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return raw
	}
	if resume != "" {
		m["resume_prefix"] = resume
	} else {
		delete(m, "resume_prefix")
	}
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

// resolveRetryResumePrefix recorre j y sus ancestros RetryOf buscando el
// prefijo incompleto más antiguo aún no limpiado ni sellado por un restore
// point, para conservar el mayor volumen posible de segmentos ya subidos.
func resolveRetryResumePrefix(st *store.State, j *store.Job) string {
	targetID := jobTargetID(j)
	hasCompletedManifest := func(prefix string) bool {
		for _, rp := range st.RestorePoints {
			if rp == nil || rp.TargetID != targetID {
				continue
			}
			if strings.HasPrefix(rp.SnapshotID, prefix+"/") {
				return true
			}
		}
		return false
	}

	cleanedPrefixes := map[string]bool{}
	seen := map[string]bool{}
	for cur := j; cur != nil && len(seen) < 16; cur = st.Jobs[cur.RetryOf] {
		if seen[cur.ID] {
			break
		}
		seen[cur.ID] = true
		if p, cleaned, err := incompleteInfo(cur); err == nil && cleaned && p != "" {
			cleanedPrefixes[p] = true
		}
	}

	seen = map[string]bool{}
	chosen := ""
	for cur := j; cur != nil && len(seen) < 16; cur = st.Jobs[cur.RetryOf] {
		if seen[cur.ID] {
			break
		}
		seen[cur.ID] = true
		if p, cleaned, err := incompleteInfo(cur); err == nil && !cleaned && p != "" && !cleanedPrefixes[p] && !hasCompletedManifest(p) {
			chosen = p + "/"
			continue
		}
		var pl struct {
			ResumePrefix string `json:"resume_prefix"`
		}
		if json.Unmarshal(cur.Payload, &pl) == nil {
			p := strings.Trim(pl.ResumePrefix, "/")
			if p != "" && validObjectKey(p) && !cleanedPrefixes[p] && !hasCompletedManifest(p) {
				chosen = p + "/"
			}
		}
	}
	return chosen
}

// latestUnfinishedPlanPrefix devuelve el prefijo incompleto sin limpiar del
// último intento fallido/cancelado del plan (si ningún backup posterior llegó a
// completarse), de modo que lanzar de nuevo el plan también reanude los
// segmentos ya subidos aunque haya cambiado el día UTC.
func latestUnfinishedPlanPrefix(st *store.State, agentID, planID, targetID string) string {
	var latest *store.Job
	for _, j := range st.Jobs {
		if j == nil || j.AgentID != agentID || j.PlanID != planID || j.Type != contracts.JobTypeBackupImage {
			continue
		}
		if latest == nil || j.CreatedAt.After(latest.CreatedAt) {
			latest = j
		}
	}
	if latest == nil || (latest.State != store.JobFailed && latest.State != store.JobCanceled && latest.State != store.JobExpired) {
		return ""
	}
	if jobTargetID(latest) != targetID {
		return ""
	}
	return resolveRetryResumePrefix(st, latest)
}

// --- Restore points ---

func (s *Server) restorePointView(st *store.State, rp *store.RestorePoint) contracts.RestorePointView {
	v := contracts.RestorePointView{
		ID: rp.ID, AgentID: rp.AgentID, PlanID: rp.PlanID, JobID: rp.JobID,
		Kind: rp.Kind, SnapshotID: rp.SnapshotID, TargetID: rp.TargetID, RootObjectID: rp.RootObjectID,
		SourcePath: rp.SourcePath, SourceHost: rp.SourceHost, SourceUser: rp.SourceUser,
		CreatedAt: rp.CreatedAt, StartTime: rp.StartTime, EndTime: rp.EndTime,
		SizeBytes: rp.SizeBytes, Files: rp.Files, Dirs: rp.Dirs, ErrorCount: rp.ErrorCount,
		Consistency: "crash", Encrypted: true,
		VerifyState: rp.VerifyState, VerifiedAt: rp.VerifiedAt, VerifyDetail: rp.VerifyDetail,
		ExpiredAt: rp.ExpiredAt,
	}
	if p := st.Plans[rp.PlanID]; p != nil {
		v.PlanName = p.Name
	}
	if rp.SQL != nil {
		v.SQL = &contracts.RestorePointSQLView{
			Instance:    rp.SQL.Instance,
			Database:    rp.SQL.Database,
			BackupType:  rp.SQL.BackupType,
			DatabaseLSN: rp.SQL.DatabaseLSN,
			FirstLSN:    rp.SQL.FirstLSN,
			LastLSN:     rp.SQL.LastLSN,
			Checksum:    rp.SQL.Checksum,
			Compression: rp.SQL.Compression,
			Verified:    rp.SQL.Verified,
		}
	}
	if rp.PG != nil {
		v.PG = &contracts.RestorePointPGView{
			Host:      rp.PG.Host,
			Port:      rp.PG.Port,
			Database:  rp.PG.Database,
			RepoURI:   rp.PG.RepoURI,
			Verified:  rp.PG.Verified,
			SizeBytes: rp.PG.SizeBytes,
		}
	}
	if rp.VMware != nil {
		v.VMware = &contracts.RestorePointVMwareView{
			InstanceID:       rp.VMware.InstanceID,
			VMMoRef:          rp.VMware.VMMoRef,
			VMInstanceUUID:   rp.VMware.VMInstanceUUID,
			Name:             rp.VMware.Name,
			BackupType:       rp.VMware.BackupType,
			Consistency:      rp.VMware.Consistency,
			ManifestID:       rp.VMware.ManifestID,
			Sequence:         rp.VMware.Sequence,
			BaseManifestID:   rp.VMware.BaseManifestID,
			ParentManifestID: rp.VMware.ParentManifestID,
		}
		if rp.VMware.Consistency != "" {
			v.Consistency = rp.VMware.Consistency
		}
	}
	if a := st.Agents[rp.AgentID]; a != nil {
		v.Hostname = a.Hostname
	}
	v.Destination = "NAS"
	v.Browsable = s.Kopia != nil && s.Kopia.ServerSide() && rp.Kind == "file"
	v.RootSHA256 = rp.RootSHA256
	v.ManifestObjectID = rp.ManifestObjectID
	switch rp.Kind {
	case "file":
		if rp.TargetID == "" {
			v.Verifiable = s.Kopia != nil && s.Kopia.ServerSide()
		} else if tg := st.Storage[rp.TargetID]; tg != nil && !tg.IsSMB() {
			v.Verifiable = s.Kopia != nil && s.Kopia.ServerSide()
		}
	case "image", "vm", "lxc", "vmware":
		v.Verifiable = rp.TargetID != "" && st.Storage[rp.TargetID] != nil
	}
	if v.VerifyState == "" {
		v.VerifyState = contracts.VerifyNone
	}
	return v
}

func (s *Server) handleRestorePoints(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	r, _, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	q := r.URL.Query()
	agentID, planID := q.Get("agent_id"), q.Get("plan_id")
	limit := atoiDefault(q.Get("limit"), 50)
	if limit > 200 {
		limit = 200
	}
	var before time.Time
	if c := q.Get("cursor"); c != "" {
		t, _ := time.Parse(time.RFC3339Nano, c)
		before = t
	}
	items := []contracts.RestorePointView{}
	var next string
	err := s.Store.View(r.Context(), func(st *store.State) error {
		var rps []*store.RestorePoint
		for _, rp := range st.RestorePoints {
			if rp.ExpiredAt != nil {
				continue
			}
			if agentID != "" && rp.AgentID != agentID {
				continue
			}
			if planID != "" && rp.PlanID != planID {
				continue
			}
			if !before.IsZero() && !rp.CreatedAt.Before(before) {
				continue
			}
			rps = append(rps, rp)
		}
		sort.Slice(rps, func(i, j int) bool { return rps[i].CreatedAt.After(rps[j].CreatedAt) })
		for i, rp := range rps {
			if i >= limit {
				next = rp.CreatedAt.UTC().Format(time.RFC3339Nano)
				break
			}
			items = append(items, s.restorePointView(st, rp))
		}
		return nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, contracts.RestorePointList{Items: items, NextCursor: next})
}

func (s *Server) handleRestorePointAction(w http.ResponseWriter, r *http.Request) {
	rest := pathID("/api/v1/admin/restore-points/", r.URL.Path)
	parts := strings.Split(rest, "/")
	if len(parts) == 0 || parts[0] == "" {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Ruta no encontrada")
		return
	}
	id := parts[0]
	switch {
	case len(parts) == 1:
		if r.Method == http.MethodDelete {
			s.restorePointDelete(w, r, id)
		} else {
			s.restorePointDetail(w, r, id)
		}
	case len(parts) == 2 && parts[1] == "verify":
		s.restorePointVerify(w, r, id)
	case len(parts) == 2 && parts[1] == "sha256sums":
		s.restorePointSHA256Sums(w, r, id)
	case len(parts) == 3 && parts[1] == "files" && parts[2] == "content":
		s.restorePointFiles(w, r, id, "content")
	case len(parts) == 3 && parts[1] == "files" && parts[2] == "search":
		s.restorePointFilesSearch(w, r, id)
	case len(parts) == 3 && parts[1] == "files" && parts[2] == "download":
		s.restorePointFilesDownloadZip(w, r, id)
	case len(parts) == 2 && parts[1] == "files":
		s.restorePointFiles(w, r, id, "list")
	default:
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Ruta no encontrada")
	}
}

func (s *Server) restorePointDetail(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	r, _, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	var out *contracts.RestorePointView
	err := s.Store.View(r.Context(), func(st *store.State) error {
		rp := st.RestorePoints[id]
		if rp == nil {
			return store.ErrNotFound
		}
		v := s.restorePointView(st, rp)
		out = &v
		return nil
	})
	if err != nil {
		s.jobAdminErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, *out)
}

// Eliminamos restorePointVerify y verifyRestorePoint de admin_jobs.go; ahora viven en admin_verify.go.

// restorePointFiles navega un directorio del snapshot (streaming desde Kopia).
func (s *Server) restorePointFiles(w http.ResponseWriter, r *http.Request, id, action string) {
	if !allowMethod(w, r, http.MethodGet) {
		return
	}
	r, a, ok := s.authorize(w, r, "read")
	if !ok {
		return
	}
	if s.Kopia == nil || !s.Kopia.ServerSide() {
		s.problem(w, r, http.StatusConflict, "E_REPO_UNCONFIGURED",
			"El plano de control no tiene acceso directo al repositorio; la navegación no está disponible")
		return
	}
	q := r.URL.Query()
	rawPath := strings.Trim(q.Get("path"), "/")
	var rp *store.RestorePoint
	err := s.Store.View(r.Context(), func(st *store.State) error {
		if x := st.RestorePoints[id]; x != nil {
			c := *x
			rp = &c
		}
		return nil
	})
	if err != nil || rp == nil {
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "Punto de recuperación no encontrado")
		return
	}
	objPath := rp.RootObjectID
	if objPath == "" {
		objPath = rp.SnapshotID
	}
	if rawPath != "" {
		if !validRelPath(rawPath) {
			s.problem(w, r, http.StatusBadRequest, "E_VALIDATION", "Ruta no válida")
			return
		}
		objPath += "/" + rawPath
	}

	if action == "content" {
		s.audit(r, a, "restore_point.file_downloaded", "restore_point", id, "ok", map[string]string{"path": rawPath})
		s.Kopia.StreamObject(w, r, objPath)
		return
	}
	s.audit(r, a, "restore_point.browsed", "restore_point", id, "ok", map[string]string{"path": rawPath})
	entries, err := s.Kopia.ListDir(r.Context(), objPath)
	if err != nil {
		s.Logger.Warn("navegación fallida", "rp", id, "path", rawPath, "error", err.Error())
		s.problem(w, r, http.StatusNotFound, "E_NOT_FOUND", "No se pudo leer el directorio del snapshot")
		return
	}
	// La ruta completa de cada entrada la completa el plano de control: el
	// explorador del panel la usa para navegar y descargar.
	for i := range entries {
		entries[i].Path = joinRel(rawPath, entries[i].Name)
	}
	writeJSON(w, http.StatusOK, contracts.FileListing{RestorePointID: id, Path: rawPath, Entries: entries})
}

func validRelPath(p string) bool {
	if p == "" {
		return true
	}
	if strings.Contains(p, "\x00") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// --- Restauración de archivos ---

func (s *Server) handleRestoreFiles(w http.ResponseWriter, r *http.Request) {
	if !allowMethod(w, r, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	s.withIdempotency(w, r, a, func() (int, any) {
		var req contracts.FileRestoreRequest
		if !decodeJSON(w, r, &req, maxBodyAdmin) {
			return 0, nil
		}
		for _, it := range req.Items {
			if !validRelPath(it) {
				return 0, errProblem{Status: http.StatusBadRequest, Code: "E_VALIDATION", Detail: "Ruta de item no válida: " + it}
			}
		}
		if !req.InPlace && req.Destination == "" && req.TargetAgentID == "" {
			return 0, errProblem{Status: http.StatusBadRequest, Code: "E_VALIDATION",
				Detail: "Indica destination (ruta absoluta en el equipo destino) o in_place=true"}
		}
		if !req.InPlace && req.Destination != "" && !isAbsPath(req.Destination) {
			return 0, errProblem{Status: http.StatusBadRequest, Code: "E_VALIDATION",
				Detail: "destination debe ser una ruta absoluta del equipo destino"}
		}
		now := s.Now().UTC()
		var job *store.Job
		status, msg := http.StatusInternalServerError, ""
		err := s.Store.Update(r.Context(), func(st *store.State) error {
			rp := st.RestorePoints[req.RestorePointID]
			if rp == nil || rp.ExpiredAt != nil {
				status, msg = http.StatusNotFound, "Punto de recuperación no encontrado"
				return errAbort
			}
			ag := st.Agents[rp.AgentID]
			if ag == nil {
				status, msg = http.StatusNotFound, "El equipo de origen ya no existe"
				return errAbort
			}
			if ag.RevokedAt != nil {
				status, msg = http.StatusConflict, "El equipo de origen está revocado"
				return errAbort
			}
			target := rp.AgentID
			if req.TargetAgentID != "" {
				t := st.Agents[req.TargetAgentID]
				if t == nil {
					status, msg = http.StatusNotFound, "Equipo destino no encontrado"
					return errAbort
				}
				if t.RevokedAt != nil {
					status, msg = http.StatusConflict, "El equipo destino está revocado"
					return errAbort
				}
				if t.OSFamily != ag.OSFamily {
					status, msg = http.StatusBadRequest, "El destino debe ser el mismo sistema operativo que el origen"
					return errAbort
				}
				target = req.TargetAgentID
			}
			if planHasPendingJobType(st, target, contracts.JobTypeRestoreFile) {
				status, msg = http.StatusConflict, "Ya hay una restauración en curso en ese equipo"
				return errAbort
			}
			payload, _ := json.Marshal(contracts.RestoreJobPayload{
				RestorePointID: rp.ID, SnapshotID: rp.SnapshotID, RootObjectID: rp.RootObjectID,
				ManifestObjectID: rp.ManifestObjectID,
				SourcePath:       rp.SourcePath, Items: req.Items,
				Destination: req.Destination, InPlace: req.InPlace, Overwrite: req.Overwrite,
				Verify: req.Verify, StorageTargetID: rp.TargetID,
			})
			id, _ := newID()
			j := &store.Job{
				ID: id, Type: contracts.JobTypeRestoreFile, State: store.JobPending,
				AgentID: target, RestorePointID: rp.ID, Trigger: "manual",
				Payload: payload, MaxAttempts: 1, CreatedBy: a.auditName(),
				CreatedAt: now, UpdatedAt: now,
			}
			st.Jobs[id] = j
			st.AppendJobEvent(contracts.JobEvent{JobID: id, Kind: "state", State: store.JobPending, At: now})
			job = j
			return nil
		})
		if err == errAbort {
			s.problem(w, r, status, codeForStatus(status), msg)
			return 0, nil
		}
		if err != nil {
			return 0, errInternal{err}
		}
		s.audit(r, a, "restore.files_started", "restore_point", req.RestorePointID, "ok",
			map[string]string{"job": job.ID, "agent": job.AgentID})
		return http.StatusAccepted, contracts.RestoreResponse{RestoreID: job.ID, JobID: job.ID, State: job.State}
	})
}

func isAbsPath(p string) bool {
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, "/") {
		return true
	}
	// Windows: C:\ o \\servidor\recurso
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		return true
	}
	return strings.HasPrefix(p, `\\`)
}

func planHasPendingJobType(st *store.State, agentID, jobType string) bool {
	for _, j := range st.Jobs {
		if j.AgentID == agentID && j.Type == jobType &&
			(j.State == store.JobPending || j.State == store.JobLeased || j.State == store.JobRunning) {
			return true
		}
	}
	return false
}

func atoiDefault(s string, def int) int {
	if s == "" {
		return def
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
		if n > 1<<30 {
			return def
		}
	}
	return n
}

// keep: referencia para futuras ampliaciones (hash de cuerpo).
var _ = auth.Hash

// --- Limpieza de backups incompletos ---

// incompleteInfo extrae del resultado de un job fallido de backup el
// prefijo de destino donde quedaron objetos a medias (el agente lo reporta
// desde 0.16.33) y si ya se limpió. El prefijo llega con barra final
// (dest.Prefix()); se normaliza para que sea una clave válida.
func incompleteInfo(j *store.Job) (prefix string, cleaned bool, err error) {
	if j.State != store.JobFailed && j.State != store.JobCanceled {
		return "", false, fmt.Errorf("solo se limpian jobs fallidos o cancelados")
	}
	if len(j.Result) == 0 {
		return "", false, fmt.Errorf("el job no reportó objetos incompletos (agente anterior a 0.16.33)")
	}
	var res struct {
		DestPrefix string `json:"dest_prefix"`
		Cleaned    bool   `json:"cleaned"`
	}
	if err := json.Unmarshal(j.Result, &res); err != nil {
		return "", false, fmt.Errorf("resultado del job ilegible")
	}
	if res.DestPrefix == "" {
		return "", false, fmt.Errorf("el job no reportó objetos incompletos (agente anterior a 0.16.33)")
	}
	prefix = strings.Trim(res.DestPrefix, "/")
	if !validObjectKey(prefix) {
		return "", false, fmt.Errorf("prefijo del destino inválido")
	}
	return prefix, res.Cleaned, nil
}

// jobTargetID extrae el destino de almacenamiento del payload del job
// (los tres payloads de backup lo llevan).
func jobTargetID(j *store.Job) string {
	var p struct {
		StorageTargetID string `json:"storage_target_id"`
	}
	_ = json.Unmarshal(j.Payload, &p)
	return p.StorageTargetID
}

// listTargetPrefix lista los objetos de un destino bajo un prefijo y
// devuelve (claves, bytes por clave).
func (s *Server) listTargetPrefix(ctx context.Context, t *store.StorageTarget, prefix string) ([]string, map[string]int64, error) {
	switch {
	case t.IsSMB():
		sm, err := s.smbConnect(ctx, t)
		if err != nil {
			return nil, nil, err
		}
		defer sm.close()
		return smbListUnder(sm.share, t, prefix+"/")
	case t.IsFilesystem():
		root := filepath.Join(t.RepoPath(), filepath.FromSlash(prefix))
		var keys []string
		sizes := map[string]int64{}
		walkErr := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(t.RepoPath(), p)
			if rerr != nil {
				return rerr
			}
			key := filepath.ToSlash(rel)
			if validObjectKey(key) {
				if fi, serr := d.Info(); serr == nil {
					sizes[key] = fi.Size()
				}
				keys = append(keys, key)
			}
			return nil
		})
		return keys, sizes, walkErr
	default:
		sk, err := s.Box.Open(t.SecretKeyEnc)
		if err != nil {
			return nil, nil, fmt.Errorf("no se pudo descifrar el secreto del destino")
		}
		mc, err := minioClientFor(ctx, t, sk)
		if err != nil {
			return nil, nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		var keys []string
		sizes := map[string]int64{}
		for obj := range mc.ListObjects(cctx, t.Bucket, minio.ListObjectsOptions{
			Prefix: prefix + "/", Recursive: true,
		}) {
			if obj.Err != nil {
				return nil, nil, obj.Err
			}
			if validObjectKey(obj.Key) {
				sizes[obj.Key] = obj.Size
				keys = append(keys, obj.Key)
			}
		}
		return keys, sizes, nil
	}
}

// deleteTargetObjects borra los objetos indicados del destino y devuelve
// (borrados, fallos). Con Object Lock GOVERNANCE usa bypass si las
// credenciales lo permiten.
func (s *Server) deleteTargetObjects(ctx context.Context, t *store.StorageTarget, keys []string) (int, []string) {
	if len(keys) == 0 {
		return 0, nil
	}
	switch {
	case t.IsSMB():
		deleted, failures := s.smbDeleteObjects(ctx, t, keys)
		return deleted, failures
	case t.IsFilesystem():
		root := t.RepoPath()
		var failures []string
		deleted := 0
		for _, k := range keys {
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(k))); err != nil && !os.IsNotExist(err) {
				failures = append(failures, k+": "+err.Error())
				continue
			}
			deleted++
		}
		return deleted, failures
	default:
		sk, err := s.Box.Open(t.SecretKeyEnc)
		if err != nil {
			return 0, []string{"no se pudo descifrar el secreto del destino"}
		}
		mc, err := minioClientFor(ctx, t, sk)
		if err != nil {
			return 0, []string{err.Error()}
		}
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		var failures []string
		deleted := 0
		for _, k := range keys {
			if err := mc.RemoveObject(cctx, t.Bucket, k, minio.RemoveObjectOptions{
				GovernanceBypass: t.ObjectLock,
			}); err != nil {
				failures = append(failures, k+": "+firstLines(err.Error(), 1))
				continue
			}
			deleted++
		}
		return deleted, failures
	}
}

// jobCleanupIncomplete lista (GET) o borra (POST) los objetos que quedaron
// a medias de un backup fallido/cancelado en el destino. El agente reporta
// el prefijo (dest_prefix) en el resultado del fallo desde 0.16.33.
//
// Protecciones: no borra los objetos referenciados por manifiestos ya
// registrados (un reintento exitoso el mismo día comparte carpeta con el
// intento fallido) y no se ejecuta si hay un backup hacia el mismo destino
// en curso.
func (s *Server) jobCleanupIncomplete(w http.ResponseWriter, r *http.Request, id string) {
	if !allowMethod(w, r, http.MethodGet, http.MethodPost) {
		return
	}
	r, a, ok := s.authorize(w, r, "operate")
	if !ok {
		return
	}
	execute := r.Method == http.MethodPost
	status, msg := http.StatusInternalServerError, ""

	// 1) Fuera de red: valida el job y el destino y localiza los
	//    manifiestos que comparten la carpeta (para no borrarlos).
	var prefix, targetID string
	var cleaned bool
	var protectedManifests []string
	err := s.Store.View(r.Context(), func(st *store.State) error {
		j := st.Jobs[id]
		if j == nil {
			status, msg = http.StatusNotFound, "Job no encontrado"
			return errAbort
		}
		p, c, ierr := incompleteInfo(j)
		if ierr != nil {
			status, msg = http.StatusConflict, ierr.Error()
			return errAbort
		}
		prefix, cleaned = p, c
		targetID = jobTargetID(j)
		if st.Storage[targetID] == nil {
			status, msg = http.StatusConflict, "el destino del job ya no existe; borra los objetos a mano o registra el destino con el mismo nombre"
			return errAbort
		}
		if execute {
			// Un backup hacia el mismo destino en curso sube segmentos que
			// aún no referencia ningún manifiesto: esperar.
			for _, other := range st.Jobs {
				if other == nil || other.ID == j.ID {
					continue
				}
				if other.State != store.JobPending && other.State != store.JobLeased && other.State != store.JobRunning {
					continue
				}
				if !jobRequiresStructure(other.Type) || jobTargetID(other) != targetID {
					continue
				}
				status, msg = http.StatusConflict, "hay un backup hacia el mismo destino en curso ("+other.ID+"); espera a que termine antes de limpiar"
				return errAbort
			}
		}
		for _, rp := range st.RestorePoints {
			if rp == nil || rp.TargetID != targetID {
				continue
			}
			if rp.Kind != "vm" && rp.Kind != "lxc" && rp.Kind != "image" {
				continue
			}
			// El manifiesto vive en la misma carpeta que sus segmentos.
			if strings.HasPrefix(rp.SnapshotID, prefix+"/") {
				protectedManifests = append(protectedManifests, rp.SnapshotID)
			}
		}
		return nil
	})
	if err != nil {
		if err == errAbort {
			s.problem(w, r, status, codeForStatus(status), msg)
			return
		}
		s.internalError(w, r, err)
		return
	}

	target := s.loadTarget(targetID)
	if target == nil {
		s.problem(w, r, http.StatusConflict, "E_CLEANUP", "el destino del job ya no existe")
		return
	}

	// 2) Listado del destino bajo el prefijo.
	keys, sizes, lerr := s.listTargetPrefix(r.Context(), target, prefix)
	if lerr != nil {
		s.problem(w, r, http.StatusBadGateway, "E_CLEANUP", "listar el destino: "+lerr.Error())
		return
	}

	// Referenciados: la clave del manifiesto y los blobs de sus streams.
	referenced := map[string]bool{}
	for _, mk := range protectedManifests {
		referenced[mk] = true
		if data, rerr := s.readTargetObject(r.Context(), target, mk); rerr == nil {
			var m pkgimg.Manifest
			if json.Unmarshal(data, &m) == nil {
				for _, st := range m.Streams {
					if st.Blob != "" {
						referenced[st.Blob] = true
					}
				}
			}
		}
	}
	var deletable []string
	var total int64
	for _, k := range keys {
		if referenced[k] {
			continue
		}
		deletable = append(deletable, k)
		total += sizes[k]
	}
	if cleaned && !execute {
		s.problem(w, r, http.StatusConflict, "E_CLEANUP", "estos objetos ya fueron limpiados")
		return
	}

	// 3) GET: solo la vista previa.
	if !execute {
		writeJSON(w, http.StatusOK, map[string]any{
			"dest_prefix": prefix + "/",
			"objects":     len(deletable),
			"bytes":       total,
		})
		return
	}

	// 4) POST: borrar y marcar el resultado del job como limpiado.
	deleted, failures := s.deleteTargetObjects(r.Context(), target, deletable)
	if len(failures) > 0 {
		s.problem(w, r, http.StatusBadGateway, "E_CLEANUP",
			fmt.Sprintf("no se pudieron borrar %d de %d objetos%s", len(failures), len(deletable), lockHint(failures)))
		return
	}
	detail := fmt.Sprintf("%d objetos borrados (%s)", deleted, humanBytesCtrl(total))
	_ = s.Store.Update(r.Context(), func(st *store.State) error {
		j := st.Jobs[id]
		if j == nil {
			return nil
		}
		var res map[string]any
		_ = json.Unmarshal(j.Result, &res)
		if res == nil {
			res = map[string]any{}
		}
		res["cleaned"] = true
		if out, merr := json.Marshal(res); merr == nil {
			j.Result = out
			j.UpdatedAt = s.Now().UTC()
		}
		return nil
	})
	s.audit(r, a, "job.incomplete_cleaned", "job", id, "ok",
		map[string]string{"dest_prefix": prefix + "/", "deleted": strconv.Itoa(deleted)})
	writeJSON(w, http.StatusOK, map[string]any{"detail": detail, "executed": true})
}

// loadTarget devuelve el destino de almacenamiento o nil si no existe.
func (s *Server) loadTarget(id string) *store.StorageTarget {
	var out *store.StorageTarget
	_ = s.Store.View(context.Background(), func(st *store.State) error {
		out = st.Storage[id]
		return nil
	})
	return out
}

// humanBytesCtrl formatea bytes para los mensajes del panel.
func humanBytesCtrl(n int64) string {
	switch {
	case n >= 1<<40:
		return strconv.FormatFloat(float64(n)/(1<<40), 'f', 2, 64) + " TiB"
	case n >= 1<<30:
		return strconv.FormatFloat(float64(n)/(1<<30), 'f', 2, 64) + " GiB"
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MiB"
	case n >= 1<<10:
		return strconv.FormatInt(n/(1<<10), 10) + " KiB"
	default:
		return strconv.FormatInt(n, 10) + " B"
	}
}
