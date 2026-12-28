//go:build !linux

package diskresize

import (
	"context"
	"fmt"
)

// AttachNBD requiere Linux (usa el subsistema kernel NBD).
func AttachNBD(ctx context.Context, dev *CoWBlockDevice) (string, func(), error) {
	return "", nil, fmt.Errorf("in-process NBD device attachment requires Linux")
}
