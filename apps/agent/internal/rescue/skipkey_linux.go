//go:build linux

// Vigilancia de la tecla ESC durante la restauración: la verificación física
// SHA-256 puede tardar horas en discos grandes y el operador debe poder
// omitirla sin esperar. En modo canónico (el habitual) ESC no llega hasta
// pulsar Intro, así que mientras dura la restauración se pone el terminal en
// modo no canónico y sin eco y se sondea la entrada cada 100 ms.
package rescue

import (
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

type skipKeyWatcher struct {
	pressed atomic.Bool
	done    chan struct{}
	wg      sync.WaitGroup
	file    *os.File
}

// skipKeyDebugf deja trazas solo si el operador exporta BDR_SKIPKEY_DEBUG=1:
// sirve para diagnosticar consolas y terminales exóticos sobre el hardware
// real, donde no hay depurador posible.
func skipKeyDebugf(format string, a ...any) {
	if os.Getenv("BDR_SKIPKEY_DEBUG") != "" {
		fmt.Fprintf(os.Stderr, "[skipkey] "+format+"\n", a...)
	}
}

// startSkipKeyWatcher activa la escucha de ESC sobre el terminal de entrada.
// Devuelve el vigilante y una función de parada idempotente que restaura el
// modo del terminal (hay que llamarla antes de volver a pedir líneas).
// Si `in` no es un terminal (tubería, tests, modo desatendido) no hace nada.
func startSkipKeyWatcher(in io.Reader) (*skipKeyWatcher, func()) {
	w := &skipKeyWatcher{done: make(chan struct{})}
	f, ok := in.(*os.File)
	if !ok {
		skipKeyDebugf("entrada no es *os.File (%T)", in)
		return w, func() {}
	}
	fd := int(f.Fd())
	old, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		skipKeyDebugf("ioctl TCGETS fd=%d: %v", fd, err)
		return w, func() {}
	}
	raw := *old
	raw.Lflag &^= unix.ICANON | unix.ECHO
	raw.Cc[unix.VMIN] = 0
	raw.Cc[unix.VTIME] = 1 // sondeo cada 100 ms
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		skipKeyDebugf("ioctl TCSETS fd=%d: %v", fd, err)
		return w, func() {}
	}
	skipKeyDebugf("activo fd=%d lflag=%#x", fd, raw.Lflag)
	w.file = f
	w.wg.Add(1)
	go w.loop()
	var once sync.Once
	return w, func() {
		once.Do(func() {
			close(w.done)
			w.wg.Wait()
			if err := unix.IoctlSetTermios(fd, unix.TCSETS, old); err != nil {
				// Si el terminal ya no existe, no hay nada que restaurar.
				skipKeyDebugf("ioctl TCSETS restaurar: %v", err)
			}
			skipKeyDebugf("parado")
		})
	}
}

func (w *skipKeyWatcher) loop() {
	defer w.wg.Done()
	fd := int(w.file.Fd())
	buf := make([]byte, 32)
	for {
		select {
		case <-w.done:
			return
		default:
		}
		// No se usa os.File.Read: con VMIN=0 una lectura vacía se traduce en
		// io.EOF y cerraría el vigilante. Select espera como mucho 100 ms (o
		// hasta que haya un byte) y después se lee el descriptor directamente.
		var set unix.FdSet
		set.Set(fd)
		tv := unix.NsecToTimeval(int64(100 * time.Millisecond))
		ready, err := unix.Select(fd+1, &set, nil, nil, &tv)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			skipKeyDebugf("select: %v", err)
			return
		}
		if ready == 0 {
			continue
		}
		n, rerr := unix.Read(fd, buf)
		if n < 0 {
			n = 0
		}
		skipKeyDebugf("read n=%d bytes=% x err=%v", n, buf[:n], rerr)
		for _, b := range buf[:n] {
			if b == 0x1b {
				w.pressed.Store(true)
			}
		}
		if rerr != nil && rerr != unix.EAGAIN && rerr != unix.EINTR {
			return
		}
	}
}

// Requested indica si el operador pulsó ESC desde que se activó el vigilante.
func (w *skipKeyWatcher) Requested() bool { return w.pressed.Load() }
