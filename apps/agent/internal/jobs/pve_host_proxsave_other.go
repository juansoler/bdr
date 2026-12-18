//go:build !linux

package jobs

import (
	"context"
	"fmt"

	"github.com/juansoler/bdr/packages/contracts"
)

func collectWithProxSave(ctx context.Context, env pveHostEnv, payload contracts.BackupPVEHostJobPayload) ([]byte, pveHostInfo, int, string, []string, error) {
	return nil, pveHostInfo{}, 0, "", nil, fmt.Errorf("proxsave host collection requires a Linux Proxmox node")
}
