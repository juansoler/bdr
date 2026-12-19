//go:build linux

package proxmox

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	proxsaveengine "github.com/juansoler/bdr/third_party/proxsave/engine"
)

type embeddedCollectResult struct {
	Version     string
	ProxmoxType string
	FilesFailed int64
}

func collectEmbeddedProxSave(ctx context.Context, env Env, stagingDir string, opts ProxSaveOptions) (embeddedCollectResult, error) {
	var logBuf bytes.Buffer
	out, err := proxsaveengine.CollectHostConfig(ctx, proxsaveengine.CollectOptions{
		StagingDir:      stagingDir,
		IncludeSecrets:  opts.IncludeSecrets,
		CustomPaths:     opts.CustomPaths,
		ExcludePatterns: opts.ExcludePatterns,
		LogWriter:       &logBuf,
	})
	if logStr := strings.TrimSpace(logBuf.String()); logStr != "" {
		env.Logger.Info("proxsave embedded log", "lines", logStr)
	}
	if err != nil {
		return embeddedCollectResult{}, fmt.Errorf("embedded proxsave collect: %w", err)
	}
	return embeddedCollectResult{
		Version:     out.Version,
		ProxmoxType: out.ProxmoxType,
		FilesFailed: out.FilesFailed,
	}, nil
}
