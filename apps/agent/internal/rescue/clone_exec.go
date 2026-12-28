package rescue

import (
	"context"

	"github.com/juansoler/bdr/apps/agent/internal/diskresize"
	"github.com/juansoler/bdr/apps/agent/internal/jobs"
)

// Re-exportaciones desde internal/diskresize para mantener compatibilidad.
type (
	CloneProgress    = diskresize.CloneProgress
	CloneExecOptions = diskresize.CloneExecOptions
)

func InspectDiskLayout(ctx context.Context, devPath string) (DiskLayout, error) {
	return diskresize.InspectDiskLayout(ctx, devPath)
}

func ExecuteClonePlan(ctx context.Context, plan *ClonePlan, opts CloneExecOptions) error {
	if opts.PostBootFix == nil {
		opts.PostBootFix = jobs.FixUEFIBootForDisk
	}
	return diskresize.ExecuteClonePlan(ctx, plan, opts)
}

func parseNTFSResizeMin(out string) (int64, bool) {
	return diskresize.ParseNTFSResizeMin(out)
}

func parseDumpe2fsUsed(out string) (int64, bool) {
	return diskresize.ParseDumpe2fsUsed(out)
}
