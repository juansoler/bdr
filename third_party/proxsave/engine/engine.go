//go:build linux

// Package engine exposes a stable, non-internal entry point over the vendored
// tis24dev/proxsave collectors for bdr-agent on Linux hosts.
package engine

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/juansoler/bdr/third_party/proxsave/internal/backup"
	"github.com/juansoler/bdr/third_party/proxsave/internal/environment"
	"github.com/juansoler/bdr/third_party/proxsave/internal/logging"
	"github.com/juansoler/bdr/third_party/proxsave/internal/types"
)

// CollectOptions configures a ProxSave host configuration collection run.
type CollectOptions struct {
	StagingDir      string
	IncludeSecrets  bool
	CustomPaths     []string
	ExcludePatterns []string
	SystemRoot      string
	DryRun          bool
	LogWriter       io.Writer
}

// CollectOutput summarizes the result of a ProxSave host collection run.
type CollectOutput struct {
	ProxmoxType    string
	Version        string
	ClusteredPVE   bool
	FilesProcessed int64
	FilesFailed    int64
	BytesCollected int64
}

// CollectHostConfig detects the Proxmox environment (PVE, PBS, or Dual) and
// runs ProxSave's native collectors into opts.StagingDir.
func CollectHostConfig(ctx context.Context, opts CollectOptions) (*CollectOutput, error) {
	if strings.TrimSpace(opts.StagingDir) == "" {
		return nil, fmt.Errorf("staging directory is required")
	}

	detectOpts := environment.DetectOptions{
		RootPrefix: strings.TrimSpace(opts.SystemRoot),
	}
	envInfo, err := environment.DetectWith(detectOpts)
	if err != nil && (envInfo == nil || envInfo.Type == types.ProxmoxUnknown) {
		return nil, fmt.Errorf("proxsave detect environment: %w", err)
	}

	proxType := types.ProxmoxVE
	version := ""
	if envInfo != nil {
		if envInfo.Type != types.ProxmoxUnknown {
			proxType = envInfo.Type
		}
		version = strings.TrimSpace(envInfo.Version)
	}

	logger := logging.New(types.LogLevelInfo, false)
	if opts.LogWriter != nil {
		logger.SwapOutput(opts.LogWriter)
	} else {
		logger.SwapOutput(io.Discard)
	}

	cfg := backup.GetDefaultCollectorConfig()
	if detectOpts.RootPrefix != "" {
		cfg.SystemRootPrefix = detectOpts.RootPrefix
	}
	if !opts.IncludeSecrets {
		cfg.BackupSSHKeys = false
		cfg.BackupPBSNotificationsPriv = false
		cfg.BackupRootHome = false
	}
	if len(opts.CustomPaths) > 0 {
		cfg.CustomBackupPaths = append(cfg.CustomBackupPaths, opts.CustomPaths...)
	}
	if len(opts.ExcludePatterns) > 0 {
		cfg.ExcludePatterns = append(cfg.ExcludePatterns, opts.ExcludePatterns...)
	}

	collector := backup.NewCollectorWithDeps(logger, cfg, opts.StagingDir, proxType, opts.DryRun, backup.CollectorDeps{})
	if err := collector.CollectAll(ctx); err != nil {
		return nil, fmt.Errorf("proxsave collect: %w", err)
	}

	stats := collector.GetStats()
	out := &CollectOutput{
		ProxmoxType:  proxType.String(),
		Version:      version,
		ClusteredPVE: collector.IsClusteredPVE(),
	}
	if stats != nil {
		out.FilesProcessed = stats.FilesProcessed
		out.FilesFailed = stats.FilesFailed
		out.BytesCollected = stats.BytesCollected
	}
	return out, nil
}
