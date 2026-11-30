package control

import (
	"context"
	"time"

	"github.com/juansoler/bdr/apps/server/internal/store"
)

// Valores por defecto de la retención del histórico de jobs.
const (
	defaultJobRetention = 90 * 24 * time.Hour
	defaultJobsPerAgent = 500
	jobPruneEvery       = time.Hour
)

// maybePruneJobs purga el histórico de jobs terminados como mucho una vez
// por hora (ver store.State.PruneJobs). JobRetention/JobsPerAgent negativos
// desactivan el criterio correspondiente; cero usa el valor por defecto.
func (s *Server) maybePruneJobs(ctx context.Context, now time.Time) {
	s.mu.Lock()
	if !s.lastJobPrune.IsZero() && now.Sub(s.lastJobPrune) < jobPruneEvery {
		s.mu.Unlock()
		return
	}
	s.lastJobPrune = now
	s.mu.Unlock()

	age := s.JobRetention
	if age == 0 {
		age = defaultJobRetention
	}
	per := s.JobsPerAgent
	if per == 0 {
		per = defaultJobsPerAgent
	}
	var removed int
	err := s.Store.Update(ctx, func(st *store.State) error {
		removed = st.PruneJobs(now, age, per)
		return nil
	})
	if err != nil {
		s.Logger.Warn("purga de jobs falló", "error", err.Error())
		return
	}
	if removed > 0 {
		s.Logger.Info("histórico de jobs purgado", "eliminados", removed)
	}
}
