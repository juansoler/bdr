//go:build windows

package cli

import (
	"context"
	"time"

	"golang.org/x/term"
)

func watchTTYResize(ctx context.Context, fd int, onResize func(cols, rows uint16)) {
	lastW, lastH, _ := term.GetSize(fd)
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w, h, err := term.GetSize(fd)
			if err == nil && w > 0 && h > 0 && (w != lastW || h != lastH) {
				lastW, lastH = w, h
				onResize(uint16(w), uint16(h))
			}
		}
	}
}
