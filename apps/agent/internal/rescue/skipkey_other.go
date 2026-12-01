//go:build !linux

package rescue

import "io"

// skipKeyWatcher es el stub para plataformas sin consola live de la ISO: la
// restauración bare-metal solo corre en Linux, pero el paquete compila en
// Windows y macOS (agente y utilidades).
type skipKeyWatcher struct{}

func (w *skipKeyWatcher) Requested() bool { return false }

func startSkipKeyWatcher(io.Reader) (*skipKeyWatcher, func()) {
	return &skipKeyWatcher{}, func() {}
}
