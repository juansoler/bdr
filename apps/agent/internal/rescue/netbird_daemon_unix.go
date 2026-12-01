//go:build !windows

package rescue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// netbirdPath es el PATH del daemon: necesita localizar resolvconf
// (/usr/sbin) y las utilidades del sistema con independencia del entorno
// con el que se haya lanzado el asistente.
const netbirdPath = "/opt/bdr/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// startNetBirdDaemon lanza `netbird service run` en su propia sesión (así
// Ctrl+C en el asistente o salir al shell no lo matan) con la salida a
// netbirdLog, y devuelve un canal que emite cuando el proceso termina.
func startNetBirdDaemon() (<-chan error, error) {
	if err := prepareNetBirdHost(); err != nil {
		return nil, err
	}
	logf, err := os.OpenFile(netbirdLog, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("abrir %s: %w", netbirdLog, err)
	}
	cmd := exec.Command(netbirdBin, "service", "run")
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PATH=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "PATH="+netbirdPath, "HOME=/root")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logf.Close()
		return nil, fmt.Errorf("arrancar el daemon de NetBird: %w", err)
	}
	exited := make(chan error, 1)
	go func() {
		exited <- cmd.Wait()
		_ = logf.Close()
	}()
	return exited, nil
}

// prepareNetBirdHost deja el sistema listo para el daemon: los módulos del
// kernel que necesita (wireguard para el túnel y nf_tables para su firewall
// por netlink; si wireguard no carga, NetBird cae a wireguard-go en espacio
// de usuario), un hostname único (todas las ISO comparten "bdr-rescue" y
// NetBird usa el hostname como nombre del peer y FQDN) y su directorio de log.
func prepareNetBirdHost() error {
	for _, mod := range []string{"wireguard", "nf_tables"} {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = exec.CommandContext(cctx, "modprobe", mod).Run()
		cancel()
	}
	if host, _ := os.Hostname(); host == "" || host == netbirdDefaultHost {
		suffix := make([]byte, 2)
		if _, err := rand.Read(suffix); err != nil {
			return fmt.Errorf("generar hostname de rescate: %w", err)
		}
		name := netbirdDefaultHost + "-" + hex.EncodeToString(suffix)
		if err := exec.Command("hostname", name).Run(); err != nil {
			return fmt.Errorf("fijar hostname %s: %w", name, err)
		}
	}
	if err := os.MkdirAll("/var/log/netbird", 0o755); err != nil {
		return fmt.Errorf("crear /var/log/netbird: %w", err)
	}
	return nil
}
