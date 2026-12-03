// Soporte NetBird en la ISO de rescate: une el entorno live a la malla con
// una setup key para alcanzar un servidor BDR publicado solo en NetBird
// (https://<host>.netbird.cloud) o para que el destino de almacenamiento sea
// un peer de la malla.
//
// La ISO incluye el cliente oficial (binario estático) en
// /opt/bdr/bin/netbird junto con openresolv, su única dependencia en runtime.
// La CLI no arranca el daemon: `netbird up` dialoga con él por unix socket,
// así que aquí se lanza `netbird service run` en segundo plano la primera vez
// que hace falta (lo mismo que hace el init de OpenRC de Alpine) y se espera
// a que responda. Sin binario `iptables`, NetBird gestiona el firewall por
// nftables a través de netlink (módulo nf_tables del kernel, sin `nft`).
//
// La setup key nunca va en argv ni en el historial del operador: se pasa al
// proceso `up` por la variable NB_SETUP_KEY (netbird mapea todo flag --x en
// NB_X).
package rescue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const (
	netbirdBin = "/opt/bdr/bin/netbird"
	// netbirdLog recibe la salida del daemon (la CLI escribe sus logs aparte
	// en /var/log/netbird/client.log).
	netbirdLog = "/var/log/netbird/daemon.log"
	// netbirdEnvKey es la variable que netbird lee para --setup-key.
	netbirdEnvKey = "NB_SETUP_KEY"
	// netbirdDefaultHost es el hostname fijo de la ISO (etc/hostname).
	netbirdDefaultHost = "bdr-rescue"

	netbirdProbeTimeout  = 500 * time.Millisecond
	netbirdQueryTimeout  = 10 * time.Second
	netbirdDaemonTimeout = 20 * time.Second
	netbirdUpTimeout     = 90 * time.Second
	netbirdJoinTimeout   = 60 * time.Second
	// netbirdDNSWait es lo que se espera a que el nombre del servidor BDR
	// resuelva por la malla tras conectar (el daemon refresca resolv.conf).
	netbirdDNSWait = 45 * time.Second
)

// netbirdSocket es el socket del daemon (daemon-addr por defecto de la CLI:
// unix:///var/run/netbird.sock). Variable para que los tests lo redirijan.
var netbirdSocket = "/var/run/netbird.sock"

var errNetBirdUnavailable = errors.New("this ISO does not include the NetBird client (download the current ISO from the panel)")

// errNetBirdDaemon indica que la CLI no pudo hablar con el daemon (no está
// arrancado o murió).
var errNetBirdDaemon = errors.New("the NetBird daemon is not responding")

// NetBirdStatus es el resumen de `netbird status --json` que usa el
// asistente (las claves son las del propio NetBird).
type NetBirdStatus struct {
	DaemonStatus string `json:"daemonStatus"`
	IP           string `json:"netbirdIp"`
	FQDN         string `json:"fqdn"`
	Management   struct {
		URL       string `json:"url"`
		Connected bool   `json:"connected"`
		Error     string `json:"error"`
	} `json:"management"`
	Signal struct {
		URL       string `json:"url"`
		Connected bool   `json:"connected"`
		Error     string `json:"error"`
	} `json:"signal"`
}

// Connected indica que el peer tiene IP de malla y sesión abierta con la
// gestión y la señalización: a partir de aquí los nombres *.netbird.cloud
// resuelven y el servidor BDR es alcanzable.
func (s NetBirdStatus) Connected() bool {
	return s.IP != "" && s.Management.Connected && s.Signal.Connected
}

// loginFailed indica que el registro fue rechazado: la setup key es inválida,
// ha expirado, está revocada o agotó sus usos.
func (s NetBirdStatus) loginFailed() bool {
	switch s.DaemonStatus {
	case "LoginFailed", "NeedsLogin", "SessionExpired":
		return true
	}
	return false
}

func (s NetBirdStatus) describe() string {
	return fmt.Sprintf("daemon=%s management=%v signal=%v", s.DaemonStatus, s.Management.Connected, s.Signal.Connected)
}

// NetBirdAvailable informa de si la ISO incluye el cliente NetBird.
func NetBirdAvailable() bool {
	st, err := os.Stat(netbirdBin)
	return err == nil && !st.IsDir()
}

// netbirdDaemonUp informa de si el socket del daemon acepta conexiones. Es
// la comprobación barata: `netbird status` sin daemon reintenta el dial
// durante 10 s antes de rendirse, y el asistente consulta el estado en cada
// banner. Un socket que existe pero no acepta (daemon muerto) se elimina para
// que la siguiente consulta no vuelva a pagar esos 10 s.
func netbirdDaemonUp() bool {
	conn, err := net.DialTimeout("unix", netbirdSocket, netbirdProbeTimeout)
	if err == nil {
		_ = conn.Close()
		return true
	}
	if _, serr := os.Stat(netbirdSocket); serr == nil {
		_ = os.Remove(netbirdSocket)
	}
	return false
}

// QueryNetBird consulta el estado actual del cliente. Devuelve
// errNetBirdUnavailable si la ISO no lo incluye y errNetBirdDaemon si el
// daemon no está arrancado; en ambos casos sin invocar la CLI (instantáneo).
func QueryNetBird(ctx context.Context) (NetBirdStatus, error) {
	if !NetBirdAvailable() {
		return NetBirdStatus{}, errNetBirdUnavailable
	}
	if !netbirdDaemonUp() {
		return NetBirdStatus{}, errNetBirdDaemon
	}
	cctx, cancel := context.WithTimeout(ctx, netbirdQueryTimeout)
	defer cancel()
	out, err := exec.CommandContext(cctx, netbirdBin, "status", "--json").Output()
	if err != nil {
		return NetBirdStatus{}, errNetBirdDaemon
	}
	return parseNetBirdStatus(out)
}

// parseNetBirdStatus interpreta la salida de `netbird status --json`. La CLI
// puede anteponer avisos a stdout: se toma el primer objeto JSON.
func parseNetBirdStatus(raw []byte) (NetBirdStatus, error) {
	var st NetBirdStatus
	start := bytes.IndexByte(raw, '{')
	if start < 0 {
		return st, fmt.Errorf("netbird status response without JSON: %q", strings.TrimSpace(string(raw)))
	}
	if err := json.Unmarshal(raw[start:], &st); err != nil {
		return st, fmt.Errorf("respuesta de netbird status no interpretable: %w", err)
	}
	return st, nil
}

// JoinNetBird une el entorno live a la malla NetBird con una setup key y
// espera a que el peer esté conectado. Es idempotente: si ya está conectado
// no vuelve a registrarse. La clave no aparece en argv ni en la salida.
func JoinNetBird(ctx context.Context, setupKey string, out io.Writer) (NetBirdStatus, error) {
	key := strings.TrimSpace(setupKey)
	if key == "" {
		return NetBirdStatus{}, errors.New("the NetBird setup key is empty")
	}
	if !NetBirdAvailable() {
		return NetBirdStatus{}, errNetBirdUnavailable
	}
	if st, err := QueryNetBird(ctx); err == nil && st.Connected() {
		return st, nil
	}

	if out != nil {
		if !netbirdDaemonUp() {
			fmt.Fprintln(out, "  Starting the NetBird client…")
		} else {
			fmt.Fprintln(out, "  NetBird client already running.")
		}
	}
	if err := ensureNetBirdDaemon(ctx); err != nil {
		return NetBirdStatus{}, err
	}

	if out != nil {
		fmt.Fprintln(out, "  Registering the machine on the mesh with the setup key…")
	}
	upCtx, cancel := context.WithTimeout(ctx, netbirdUpTimeout)
	defer cancel()
	cmd := exec.CommandContext(upCtx, netbirdBin, "up")
	cmd.Env = append(os.Environ(), netbirdEnvKey+"="+key)
	if upOut, err := cmd.CombinedOutput(); err != nil {
		msg := fmt.Errorf("netbird up: %v%s", err, netbirdHint(upOut, key))
		low := strings.ToLower(string(upOut))
		if strings.Contains(low, "setup-key") || strings.Contains(low, "setup key") || strings.Contains(low, "login failed") {
			return NetBirdStatus{}, fmt.Errorf("%w\n         Check that the setup key is valid, has not expired, is not revoked and still has uses left", msg)
		}
		return NetBirdStatus{}, msg
	}

	deadline := time.Now().Add(netbirdJoinTimeout)
	for {
		st, err := QueryNetBird(ctx)
		switch {
		case err == nil && st.Connected():
			return st, nil
		case err == nil && st.loginFailed():
			return st, fmt.Errorf("NetBird rejected the registration (%s): check that the setup key is valid, has not expired, is not revoked and still has uses left", st.DaemonStatus)
		case time.Now().After(deadline):
			if err != nil {
				return NetBirdStatus{}, err
			}
			return st, fmt.Errorf("NetBird did not reach the Connected state within %s (%s); check the output at %s", netbirdJoinTimeout, st.describe(), netbirdLog)
		}
		select {
		case <-ctx.Done():
			return NetBirdStatus{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// netbirdHint extrae de la salida de `netbird up` la última línea
// informativa, redactando la clave por si la CLI la hubiera impreso.
func netbirdHint(upOut []byte, key string) string {
	msg := ""
	for _, line := range strings.Split(string(upOut), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		msg = line
	}
	if msg == "" {
		return ""
	}
	if key != "" {
		msg = strings.ReplaceAll(msg, key, "***")
	}
	return " — " + msg
}

// ensureNetBirdDaemon arranca el daemon si aún no responde y espera a que
// acepte consultas por su socket.
func ensureNetBirdDaemon(ctx context.Context) error {
	if netbirdDaemonUp() {
		return nil
	}
	if !NetBirdAvailable() {
		return errNetBirdUnavailable
	}
	if runtime.GOOS != "linux" {
		return errors.New("NetBird is only available in the ISO live environment (Linux)")
	}
	exited, err := startNetBirdDaemon()
	if err != nil {
		return err
	}
	deadline := time.Now().Add(netbirdDaemonTimeout)
	for {
		// El socket apareciendo no basta: se confirma que la CLI dialoga
		// con él antes de devolver el control.
		if _, qerr := QueryNetBird(ctx); qerr == nil {
			return nil
		} else if !errors.Is(qerr, errNetBirdDaemon) {
			return qerr
		}
		select {
		case derr := <-exited:
			return fmt.Errorf("the NetBird daemon exited on startup: %v (output at %s)", derr, netbirdLog)
		default:
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w tras %s (salida en %s)", errNetBirdDaemon, netbirdDaemonTimeout, netbirdLog)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// netbirdSummary es la línea del banner con el estado de la malla.
func netbirdSummary() string {
	st, err := QueryNetBird(context.Background())
	if err != nil || !st.Connected() {
		return "not connected (option 4)"
	}
	if st.FQDN != "" {
		return st.IP + " · " + st.FQDN
	}
	return st.IP
}

// printNetBirdStatus muestra el resultado de unirse a la malla.
func printNetBirdStatus(out io.Writer, st NetBirdStatus) {
	fmt.Fprintf(out, "  ✓ Conectado a NetBird: %s", st.IP)
	if st.FQDN != "" {
		fmt.Fprintf(out, " (%s)", st.FQDN)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "    Enter the BDR server by its NetBird name, e.g. https://<host>.netbird.cloud")
}

// hostOfURL devuelve el host de una URL (vacío si no se puede interpretar).
func hostOfURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return u.Hostname()
}

// waitResolvable espera a que un nombre resuelva por el resolver del sistema
// (tras unirse a NetBird, los *.netbird.cloud los resuelve la malla y el
// daemon puede tardar unos segundos en refrescar resolv.conf).
func waitResolvable(ctx context.Context, host string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last error
	for {
		if _, err := net.LookupHost(host); err == nil {
			return nil
		} else {
			last = err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s no resuelve tras %s: %w", host, timeout, last)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
