//go:build !linux

package proxmox

import (
	"context"
	"fmt"
)

type embeddedCollectResult struct {
	Version     string
	ProxmoxType string
	FilesFailed int64
}

func collectEmbeddedProxSave(_ context.Context, _ Env, _ string, _ ProxSaveOptions) (embeddedCollectResult, error) {
	return embeddedCollectResult{}, fmt.Errorf("embedded proxsave collector requires Linux (pass --proxsave-bin to use an external binary)")
}
