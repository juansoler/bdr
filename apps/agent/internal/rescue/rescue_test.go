package rescue

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseKernelCmdline(t *testing.T) {
	line := `BOOT_IMAGE=/boot/vmlinuz-lts modules=loop,squashfs bdr.server=https://bdr.local bdr.code=BDR-2345-6789-ABCD bdr.disk_map=0=/dev/nvme0n1,1=/dev/sda bdr.insecure=1 bdr.yes=1 bdr.netbird_key=A1B2C3D4E5F6G7H8 bdr.ntp=ntp.empresa.local quiet`
	got := ParseKernelCmdline(line)
	if got.ServerURL != "https://bdr.local" {
		t.Fatalf("server: %q", got.ServerURL)
	}
	if got.Code != "BDR-2345-6789-ABCD" {
		t.Fatalf("code: %q", got.Code)
	}
	if got.DiskMap != "0=/dev/nvme0n1,1=/dev/sda" {
		t.Fatalf("disk_map: %q", got.DiskMap)
	}
	if !got.InsecureTLS || !got.AutoConfirm {
		t.Fatalf("flags bool: %+v", got)
	}
	if got.NetBirdKey != "A1B2C3D4E5F6G7H8" {
		t.Fatalf("netbird_key: %q", got.NetBirdKey)
	}
	if got.NTPServer != "ntp.empresa.local" {
		t.Fatalf("ntp: %q", got.NTPServer)
	}
	if ParseKernelCmdline("quiet").NetBirdKey != "" {
		t.Fatal("sin bdr.netbird_key la clave debe quedar vacía")
	}
	if ParseKernelCmdline("quiet").NTPServer != "" {
		t.Fatal("sin bdr.ntp el servidor NTP debe quedar vacío")
	}
}

func TestParseDiskMap(t *testing.T) {
	m, err := ParseDiskMap("0=/dev/nvme0n1, 1=/dev/sda")
	if err != nil {
		t.Fatalf("ParseDiskMap: %v", err)
	}
	if m[0] != "/dev/nvme0n1" || m[1] != "/dev/sda" {
		t.Fatalf("mapa inesperado: %+v", m)
	}

	single, err := ParseDiskMap("/dev/vda")
	if err != nil || single[0] != "/dev/vda" {
		t.Fatalf("atajo de disco único falló: %v %+v", err, single)
	}
}

// TestParseNetBirdStatus interpreta el JSON de `netbird status --json` en los
// estados que distingue el asistente, tolerando líneas de log antes del JSON.
func TestParseNetBirdStatus(t *testing.T) {
	connected := `{"cliVersion":"0.84.1","daemonVersion":"0.84.1","daemonStatus":"Connected",
		"netbirdIp":"100.64.0.33","fqdn":"bdr-rescue-1a2b.netbird.cloud","usesKernelInterface":true,
		"management":{"url":"https://api.netbird.io:443","connected":true},
		"signal":{"url":"https://signal.netbird.io:443","connected":true},"peers":{}}`
	st, err := parseNetBirdStatus([]byte("2026/12/01 20:00:00 warn línea de la CLI\n" + connected))
	if err != nil {
		t.Fatalf("parseNetBirdStatus: %v", err)
	}
	if !st.Connected() || st.IP != "100.64.0.33" || st.FQDN != "bdr-rescue-1a2b.netbird.cloud" {
		t.Fatalf("estado conectado mal interpretado: %+v", st)
	}

	// Sin señal no hay conexión utilizable aunque la gestión responda.
	st, err = parseNetBirdStatus([]byte(`{"daemonStatus":"Connected","netbirdIp":"100.64.0.33",
		"management":{"connected":true},"signal":{"connected":false,"error":"timeout"}}`))
	if err != nil || st.Connected() {
		t.Fatalf("sin signal no debe considerarse Connected: %+v %v", st, err)
	}

	// Daemon en marcha pero sin registrar, y registro rechazado por la clave.
	st, _ = parseNetBirdStatus([]byte(`{"daemonStatus":"Idle","management":{"connected":false},"signal":{"connected":false}}`))
	if st.Connected() || st.loginFailed() {
		t.Fatalf("Idle no es ni Connected ni loginFailed: %+v", st)
	}
	st, _ = parseNetBirdStatus([]byte(`{"daemonStatus":"LoginFailed","management":{"connected":false,"error":"invalid setup key"}}`))
	if !st.loginFailed() {
		t.Fatalf("LoginFailed debe detectarse como fallo de registro: %+v", st)
	}
	if _, err := parseNetBirdStatus([]byte("daemon not running")); err == nil {
		t.Fatal("una salida sin JSON debe dar error, no un estado vacío")
	}
}

func TestNetbirdHintRedactsKey(t *testing.T) {
	hint := netbirdHint([]byte("info: connecting\nError: setup key A1B2C3D4E5F6G7H8 rejected\n\n"), "A1B2C3D4E5F6G7H8")
	if hint != " — Error: setup key *** rejected" {
		t.Fatalf("hint inesperado: %q", hint)
	}
	if netbirdHint(nil, "") != "" {
		t.Fatal("sin salida no debe añadir hint")
	}
}

func TestHostOfURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://bdr.empresa.netbird.cloud":       "bdr.empresa.netbird.cloud",
		"https://bdr.empresa.netbird.cloud:8443/": "bdr.empresa.netbird.cloud",
		"bdr.empresa.netbird.cloud":               "",
	} {
		if got := hostOfURL(raw); got != want {
			t.Fatalf("hostOfURL(%q) = %q, esperaba %q", raw, got, want)
		}
	}
}

// TestNetbirdDaemonUp cubre el camino rápido que evita invocar `netbird
// status` (10 s por consulta) cuando no hay daemon: socket inexistente,
// socket huérfano (fichero que no escucha) y socket vivo.
func TestNetbirdDaemonUp(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "netbird.sock")
	old := netbirdSocket
	netbirdSocket = sock
	t.Cleanup(func() { netbirdSocket = old })

	if netbirdDaemonUp() {
		t.Fatal("sin socket no debe haber daemon")
	}
	if err := os.WriteFile(sock, []byte("resto de un daemon muerto"), 0o644); err != nil {
		t.Fatal(err)
	}
	if netbirdDaemonUp() {
		t.Fatal("un fichero sin listener no debe contar como daemon")
	}
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("el socket huérfano debió eliminarse, stat: %v", err)
	}

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("escuchar socket de prueba: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	if !netbirdDaemonUp() {
		t.Fatal("un socket con listener debe detectarse como daemon activo")
	}
}

// TestJoinNetBirdWithoutClient comprueba el fallo explícito en una ISO sin el
// cliente (o fuera del live) y la clave vacía, sin tocar el sistema.
func TestJoinNetBirdWithoutClient(t *testing.T) {
	if NetBirdAvailable() {
		t.Skip("este equipo tiene /opt/bdr/bin/netbird")
	}
	if _, err := JoinNetBird(context.Background(), "A1B2C3D4E5F6G7H8", io.Discard); !errors.Is(err, errNetBirdUnavailable) {
		t.Fatalf("esperaba errNetBirdUnavailable, got: %v", err)
	}
	if _, err := JoinNetBird(context.Background(), "   ", io.Discard); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("clave vacía debe fallar antes de tocar nada, got: %v", err)
	}
	if _, err := QueryNetBird(context.Background()); !errors.Is(err, errNetBirdUnavailable) {
		t.Fatalf("QueryNetBird sin cliente: %v", err)
	}
}

// TestSkewToAdjust fija el umbral de corrección: por debajo de la tolerancia
// no se toca el reloj y por encima se devuelve el desfase con signo.
func TestSkewToAdjust(t *testing.T) {
	base := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	if got := skewToAdjust(base.Add(30*time.Second), base); got != 0 {
		t.Fatalf("desfase pequeño no debe corregirse: %v", got)
	}
	if got := skewToAdjust(base.Add(-90*time.Second), base); got != 0 {
		t.Fatalf("desfase pequeño no debe corregirse: %v", got)
	}
	if got := skewToAdjust(base.Add(3*time.Hour), base); got != 3*time.Hour {
		t.Fatalf("desfase esperado 3h, got %v", got)
	}
}

// TestSetClockManual valida los formatos aceptados y que el ajuste delegue en
// el setter inyectable (sin tocar el reloj real ni requerir root).
func TestSetClockManual(t *testing.T) {
	old := setSystemClock
	t.Cleanup(func() { setSystemClock = old })
	var fijado time.Time
	setSystemClock = func(f time.Time) error { fijado = f; return nil }

	if err := SetClockManual("2026-12-01 20:30:15"); err != nil {
		t.Fatalf("formato con hora: %v", err)
	}
	if !fijado.Equal(time.Date(2026, 12, 1, 20, 30, 15, 0, time.UTC)) {
		t.Fatalf("hora aplicada: %v", fijado)
	}
	if err := SetClockManual("2026-12-01T08:05"); err != nil {
		t.Fatalf("formato ISO corto: %v", err)
	}
	if err := SetClockManual("@1764620415"); err != nil {
		t.Fatalf("epoch: %v", err)
	}
	if err := SetClockManual("ayer por la tarde"); err == nil {
		t.Fatal("un formato inválido debe fallar")
	}
	if err := SetClockManual("  "); err == nil {
		t.Fatal("una hora vacía debe fallar")
	}
}

// TestSyncClockFromHTTP comprueba que la cabecera Date del servidor BDR
// corrige el reloj y que un desfase tolerable no lo toca.
func TestSyncClockFromHTTP(t *testing.T) {
	old := setSystemClock
	t.Cleanup(func() { setSystemClock = old })

	serverTime := time.Now().UTC().Add(3 * time.Hour).Truncate(time.Second)
	var llamadas int
	setSystemClock = func(f time.Time) error { llamadas++; return nil }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", serverTime.Format(http.TimeFormat))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	skew, err := SyncClockFromHTTP(context.Background(), srv.URL, io.Discard)
	if err != nil {
		t.Fatalf("SyncClockFromHTTP: %v", err)
	}
	if llamadas != 1 {
		t.Fatalf("debía ajustar el reloj una vez, llamadas: %d", llamadas)
	}
	if skew < 2*time.Hour || skew > 4*time.Hour {
		t.Fatalf("desfase inesperado: %v", skew)
	}

	// Cabecera ausente: error explícito, sin tocar el reloj.
	sinFecha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Date"] = nil
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(sinFecha.Close)
	if _, err := SyncClockFromHTTP(context.Background(), sinFecha.URL, io.Discard); err == nil {
		t.Fatal("sin cabecera Date debe devolver error")
	}
	if _, err := SyncClockFromHTTP(context.Background(), "", io.Discard); err == nil {
		t.Fatal("sin URL debe devolver error")
	}
}
