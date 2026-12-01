package store

import (
	"sort"
	"time"
)

// jobTerminal indica si el job ya no puede cambiar de estado.
func jobTerminal(state string) bool {
	switch state {
	case JobSucceeded, JobFailed, JobCanceled, JobExpired:
		return true
	}
	return false
}

// jobEnd es el instante de referencia para la retención de un job terminado.
func jobEnd(j *Job) time.Time {
	if j.FinishedAt != nil {
		return *j.FinishedAt
	}
	if !j.UpdatedAt.IsZero() {
		return j.UpdatedAt
	}
	return j.CreatedAt
}

// PruneJobs purga el histórico de jobs terminados para acotar el tamaño del
// estado (cada escritura lo serializa entero y heartbeat/scheduler lo
// recorren). Nunca toca jobs activos ni el último job terminado de cada
// combinación agente/plan/tipo (las vistas de «último resultado» lo usan).
// Se elimina un job terminado si es más antiguo que maxAge, o si su agente
// supera maxPerAgent jobs terminados (se conservan los más recientes).
// maxAge <= 0 o maxPerAgent <= 0 desactivan el criterio correspondiente.
// Devuelve el número de jobs eliminados.
func (s *State) PruneJobs(now time.Time, maxAge time.Duration, maxPerAgent int) int {
	type key struct{ agent, plan, typ string }
	latest := map[key]*Job{}
	byAgent := map[string][]*Job{}
	for _, j := range s.Jobs {
		if !jobTerminal(j.State) {
			continue
		}
		k := key{j.AgentID, j.PlanID, j.Type}
		if cur := latest[k]; cur == nil || jobEnd(j).After(jobEnd(cur)) {
			latest[k] = j
		}
		byAgent[j.AgentID] = append(byAgent[j.AgentID], j)
	}
	keep := make(map[string]bool, len(latest))
	for _, j := range latest {
		keep[j.ID] = true
	}
	removed := 0
	drop := func(j *Job) {
		if keep[j.ID] {
			return
		}
		if _, ok := s.Jobs[j.ID]; ok {
			delete(s.Jobs, j.ID)
			delete(s.JobEvents, j.ID)
			removed++
		}
	}
	// Eventos huérfanos (de jobs ya inexistentes) y tokens bare-metal antiguos (>7 días).
	defer func() {
		for id := range s.JobEvents {
			if s.Jobs[id] == nil {
				delete(s.JobEvents, id)
			}
		}
		for id, tok := range s.BareMetalTokens {
			if tok == nil || now.Sub(tok.ExpiresAt) > 7*24*time.Hour {
				delete(s.BareMetalTokens, id)
			}
		}
	}()
	for _, jobs := range byAgent {
		sort.Slice(jobs, func(a, b int) bool { return jobEnd(jobs[a]).After(jobEnd(jobs[b])) })
		for i, j := range jobs {
			if maxPerAgent > 0 && i >= maxPerAgent {
				drop(j)
				continue
			}
			if maxAge > 0 && now.Sub(jobEnd(j)) > maxAge {
				drop(j)
			}
		}
	}
	return removed
}
