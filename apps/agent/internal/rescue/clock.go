// Sincronización del reloj en el entorno live de la ISO de rescate.
//
// La ISO arranca sin cliente de hora: la fecha la pone el RTC del equipo (o
// de la VM), que puede ir en hora local o estar muy desviado. S3 (AWS, MinIO,
// Ceph, Hetzner, Wasabi…) firma cada petición con la hora local y la rechaza
// si se desvía más de 15 min: "The difference between the request time and
// the server's time is too large". Tres mecanismos, en orden de preferencia:
//
//   - al arrancar la ISO, ntpd de busybox contra bdr.ntp= o pool.ntp.org
//     (etc/local.d/11-bdr-clock.start);
//   - antes de canjear el código, la cabecera Date del propio servidor BDR:
//     funciona en redes aisladas sin NTP, porque el servidor ya tiene que
//     ser alcanzable para rescatar;
//   - a mano desde el asistente (NTP, hora del servidor o fecha tecleada).
package rescue

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

const (
	// clockSkewTolerance es el desfase a partir del cual se ajusta el reloj:
	// muy por debajo de los 15 min que tolera S3 y por encima de la latencia.
	clockSkewTolerance = 2 * time.Minute
	// ntpDefaultPool es el servidor NTP cuando no se indica bdr.ntp=.
	ntpDefaultPool = "pool.ntp.org"
	// clockHTTPTimeout acota la consulta de hora: nunca debe retrasar el
	// rescate más que la propia petición que la motiva.
	clockHTTPTimeout = 15 * time.Second
	// clockNTPTimeout acota `ntpd -q` cuando no hay servidor NTP alcanzable.
	clockNTPTimeout = 20 * time.Second
	// clockPlausibleYear: un reloj anterior a esta fecha es un RTC sin poner.
	clockPlausibleYear = 2024
)

// setSystemClock fija la hora del sistema (UTC). Variable para que los tests
// la sustituyan sin permisos; la implementación usa `date -u -s` de busybox
// (presente en la ISO).
var setSystemClock = func(t time.Time) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("ajustar el reloj solo es posible en el entorno live (SO actual: %s)", runtime.GOOS)
	}
	// Formato legible (lo entiende busybox y coreutils); si fallara, se
	// reintenta con @epoch.
	want := t.UTC().Format("2006-01-02 15:04:05")
	if _, err := exec.Command("date", "-u", "-s", want).CombinedOutput(); err != nil {
		altOut, altErr := exec.Command("date", "-u", "-s", "@"+fmt.Sprint(t.Unix())).CombinedOutput()
		if altErr != nil {
			return fmt.Errorf("date -u -s: %v: %s", altErr, strings.TrimSpace(string(altOut)))
		}
	}
	return nil
}

// ClockStatus resume la hora del sistema para el asistente.
type ClockStatus struct {
	Now         time.Time
	Implausible bool // año anterior a clockPlausibleYear: RTC sin poner (p. ej. una VM nueva)
}

// ClockNow lee la hora del sistema.
func ClockNow() ClockStatus {
	now := time.Now()
	return ClockStatus{Now: now, Implausible: now.Year() < clockPlausibleYear}
}

// clockSummary es la línea del banner.
func clockSummary() string {
	st := ClockNow()
	line := st.Now.UTC().Format("2006-01-02 15:04:05") + " UTC"
	if st.Implausible {
		line += "  [!] reloj sin ajustar: S3 rechazará las peticiones (opción 5)"
	}
	return line
}

// skewToAdjust decide si hay que corregir el reloj y devuelve el desfase.
func skewToAdjust(server, local time.Time) time.Duration {
	skew := server.Sub(local)
	if skew < -clockSkewTolerance || skew > clockSkewTolerance {
		return skew
	}
	return 0
}

// SyncClockFromHTTP consulta la cabecera Date de un servidor HTTP y, si se
// desvía más de clockSkewTolerance de la hora local, ajusta el reloj. Solo
// se lee una cabecera pública, así que si el certificado TLS no se reconoce
// se reintenta sin verificarlo (lo mismo que haría el operador en el canje).
// Devuelve el desfase corregido (0 si no hubo que tocar nada).
func SyncClockFromHTTP(ctx context.Context, base string, out io.Writer) (time.Duration, error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if base == "" {
		return 0, fmt.Errorf("falta la URL del servidor para consultar la hora")
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	qctx, cancel := context.WithTimeout(ctx, clockHTTPTimeout)
	defer cancel()

	doHead := func(skipVerify bool) (time.Time, error) {
		tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: skipVerify}}
		client := &http.Client{Transport: tr, Timeout: clockHTTPTimeout}
		req, err := http.NewRequestWithContext(qctx, http.MethodHead, base+"/", nil)
		if err != nil {
			return time.Time{}, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return time.Time{}, err
		}
		defer resp.Body.Close()
		raw := resp.Header.Get("Date")
		if raw == "" {
			return time.Time{}, fmt.Errorf("el servidor no devolvió cabecera Date")
		}
		return http.ParseTime(raw)
	}
	serverTime, err := doHead(false)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "certificate") {
		serverTime, err = doHead(true)
	}
	if err != nil {
		return 0, fmt.Errorf("consultar la hora del servidor: %w", err)
	}

	skew := skewToAdjust(serverTime, time.Now())
	if skew == 0 {
		return 0, nil
	}
	if err := setSystemClock(serverTime); err != nil {
		return skew, err
	}
	if out != nil {
		fmt.Fprintf(out, "  [i] Reloj ajustado con la hora del servidor BDR (desfase de %s).\n", skew.Round(time.Second))
	}
	return skew, nil
}

// SyncClockFromNTP ajusta el reloj con ntpd de busybox (`-q`: una sola vez y
// sale) contra el servidor indicado (vacío = pool.ntp.org).
func SyncClockFromNTP(ctx context.Context, server string, out io.Writer) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("solo es posible en el entorno live (SO actual: %s)", runtime.GOOS)
	}
	server = strings.TrimSpace(server)
	if server == "" {
		server = ntpDefaultPool
	}
	if _, err := exec.LookPath("ntpd"); err != nil {
		return fmt.Errorf("ntpd no disponible en este entorno")
	}
	nctx, cancel := context.WithTimeout(ctx, clockNTPTimeout)
	defer cancel()
	// busybox ntpd: -n no daemoniza (para que el comando bloquee y aplique
	// el timeout), -q ajusta la hora una vez y termina, -p servidor.
	outb, err := exec.CommandContext(nctx, "ntpd", "-n", "-q", "-p", server).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(outb))
		if msg != "" {
			return fmt.Errorf("ntpd contra %s: %v: %s", server, err, msg)
		}
		return fmt.Errorf("ntpd contra %s: %v (¿hay ruta al servidor NTP?)", server, err)
	}
	if out != nil {
		fmt.Fprintf(out, "  [i] Reloj sincronizado por NTP con %s.\n", server)
	}
	return nil
}

// interactiveClockSetup es la opción 5 del asistente. Antes de un rescate
// contra S3 el reloj tiene que ir en hora: ofrece NTP, la hora del propio
// servidor BDR (redes aisladas) y el ajuste manual.
func interactiveClockSetup(ctx context.Context, reader *bufio.Reader, out io.Writer, opts Options) {
	st := ClockNow()
	fmt.Fprintln(out, "\n  ── Sincronizar el reloj (UTC) ──")
	fmt.Fprintf(out, "    Hora actual: %s\n", st.Now.UTC().Format("2006-01-02 15:04:05"))
	if st.Implausible {
		fmt.Fprintln(out, "    [!] El año no es plausible: el RTC no está puesto (VM recién creada o pila agotada).")
	}
	fmt.Fprintln(out, "    S3 rechaza las peticiones si el reloj se desvía más de 15 minutos de su hora.")
	fmt.Fprintln(out, "    [1] NTP (pool.ntp.org o el servidor de bdr.ntp=)")
	if opts.ServerURL != "" {
		fmt.Fprintf(out, "    [2] Hora del servidor BDR (%s)\n", hostOfURL(opts.ServerURL))
	} else {
		fmt.Fprintln(out, "    [2] Hora del servidor BDR (pide la URL)")
	}
	fmt.Fprintln(out, "    [3] Hora manual (UTC: AAAA-MM-DD HH:MM:SS)")

	def := "1"
	if opts.ServerURL != "" {
		def = "2"
	}
	choice := strings.TrimSpace(promptLine(reader, out, "  Opción ["+def+"]: "))
	if choice == "" {
		choice = def
	}
	switch choice {
	case "1":
		srv := strings.TrimSpace(promptLine(reader, out, "  Servidor NTP ["+orStr(opts.NTPServer, ntpDefaultPool)+"]: "))
		if srv == "" {
			srv = opts.NTPServer
		}
		if err := SyncClockFromNTP(ctx, srv, out); err != nil {
			fmt.Fprintf(out, "  [!] %v\n", err)
		}
	case "2":
		base := opts.ServerURL
		if base == "" {
			base = strings.TrimSpace(promptLine(reader, out, "  URL del servidor BDR: "))
		}
		if base == "" {
			fmt.Fprintln(out, "  [!] Sin URL no se puede consultar la hora del servidor.")
			return
		}
		skew, err := SyncClockFromHTTP(ctx, base, out)
		if err != nil {
			fmt.Fprintf(out, "  [!] %v\n", err)
		} else if skew == 0 {
			fmt.Fprintln(out, "  [i] El reloj ya estaba en hora (desfase inferior a 2 minutos).")
		}
	case "3":
		raw := strings.TrimSpace(promptLine(reader, out, "  Fecha y hora UTC (AAAA-MM-DD HH:MM:SS): "))
		if raw == "" {
			return
		}
		if err := SetClockManual(raw); err != nil {
			fmt.Fprintf(out, "  [!] %v\n", err)
		} else {
			fmt.Fprintln(out, "  [i] Reloj ajustado manualmente.")
		}
	default:
		fmt.Fprintln(out, "  Opción no válida.")
		return
	}
	fmt.Fprintf(out, "  Hora del sistema: %s UTC\n", time.Now().UTC().Format("2006-01-02 15:04:05"))
}

// SetClockManual fija el reloj a una hora tecleada por el operador, en UTC.
// Acepta "YYYY-MM-DD HH:MM[:SS]", "YYYY-MM-DDTHH:MM[:SS]" o "@epoch".
func SetClockManual(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("hora vacía")
	}
	var t time.Time
	var err error
	switch {
	case strings.HasPrefix(raw, "@"):
		var secs int64
		if _, err = fmt.Sscanf(raw, "@%d", &secs); err == nil {
			t = time.Unix(secs, 0)
		}
	default:
		layouts := []string{"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02T15:04:05", "2006-01-02T15:04"}
		for _, l := range layouts {
			t, err = time.Parse(l, raw)
			if err == nil {
				break
			}
		}
	}
	if err != nil || t.IsZero() {
		return fmt.Errorf("formato no reconocido %q (usa YYYY-MM-DD HH:MM:SS en hora UTC)", raw)
	}
	return setSystemClock(t)
}
