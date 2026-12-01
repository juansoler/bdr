//go:build linux

package rescue

import (
	"bytes"
	"testing"
	"time"

	"github.com/creack/pty"
)

// TestSkipKeyWatcher comprueba que ESC llega sin esperar a un salto de línea
// (modo no canónico) y que en una entrada que no es terminal no se activa.
func TestSkipKeyWatcher(t *testing.T) {
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	t.Cleanup(func() { _ = ptmx.Close(); _ = tty.Close() })

	w, stop := startSkipKeyWatcher(tty)
	if w.Requested() {
		t.Fatal("ESC no pulsado todavía")
	}
	if _, err := ptmx.Write([]byte{0x1b}); err != nil {
		t.Fatalf("enviar ESC: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for !w.Requested() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !w.Requested() {
		t.Fatal("ESC no detectado en modo no canónico")
	}
	stop()

	var buf bytes.Buffer
	w2, stop2 := startSkipKeyWatcher(&buf)
	if w2.Requested() {
		t.Fatal("una entrada no-terminal no debe marcar ESC")
	}
	stop2()
}
