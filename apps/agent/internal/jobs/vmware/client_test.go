// Tests del cliente vSphere contra el simulador govmomi (vcsim): conexión
// ESXi standalone y vCenter, fallos de autenticación, verificación TLS con
// CA privada, semáforo NFC y clasificación de errores.
package vmware

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/vmware/govmomi/simulator"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// startSim arranca un simulador (modelo dado) y devuelve la URL TLS con el
// certificado del servidor en PEM.
func startSim(t *testing.T, m *simulator.Model) (u *url.URL, caPEM string) {
	t.Helper()
	if err := m.Create(); err != nil {
		t.Fatalf("crear simulador: %v", err)
	}
	t.Cleanup(m.Remove)
	// Credenciales comparables: Listen.User con los mismos valores que
	// DefaultLogin pero distinto puntero, para que el simulador valide
	// usuario/contraseña reales (en lugar de aceptar cualquiera).
	user, pass := simLogin()
	// TLS activado (igual que Model.Run sin Service propio).
	m.Service.TLS = new(tls.Config)
	server := m.Service.NewServer()
	t.Cleanup(server.Close)
	m.Service.Listen.User = url.UserPassword(user, pass)

	// El CA raíz que valida el certificado del servidor: se extrae de la
	// cadena presentada en el handshake TLS (el certificado hoja de
	// httptest va firmado por su CA, que no es autofirmada).
	conn, err := tls.Dial("tcp", server.URL.Host, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("TLS dial para extraer CA: %v", err)
	}
	chain := conn.ConnectionState().PeerCertificates
	conn.Close()
	if len(chain) == 0 {
		t.Fatal("sin certificados en el handshake")
	}
	ca := chain[len(chain)-1]
	caPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw}))
	return server.URL, caPEM
}

func configFor(u *url.URL, user, pass string, verifyTLS bool, caPEM string) Config {
	// vcsim sirve en /sdk; soap.ParseURL completa la ruta si falta.
	endpoint := "https://" + u.Host + "/sdk"
	return Config{
		URL: endpoint, Username: user, Password: pass,
		VerifyTLS: verifyTLS, CAPEM: caPEM, Timeout: 30 * time.Second,
	}
}

func simLogin() (string, string) {
	user := simulator.DefaultLogin.Username()
	pass, _ := simulator.DefaultLogin.Password()
	return user, pass
}

func TestTestConnectionESXi(t *testing.T) {
	u, caPEM := startSim(t, simulator.ESX())
	user, pass := simLogin()
	cfg := configFor(u, user, pass, true, caPEM)
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = c.Close(context.Background()) }()

	ctx := context.Background()
	info, err := c.TestConnection(ctx)
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if info.Type != contracts.VMwareTypeESXi {
		t.Fatalf("tipo detectado %q; quería %q", info.Type, contracts.VMwareTypeESXi)
	}
	if info.Version == "" || info.APIVersion == "" || info.Name == "" {
		t.Fatalf("ficha incompleta: %+v", info)
	}

	// Reconnect (sesión activa) y Close: la sesión debe seguir reutilizable.
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("reconexión con sesión activa: %v", err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Segundo Close: idempotente.
	if err := c.Close(ctx); err != nil {
		t.Fatalf("Close duplicado: %v", err)
	}
}

func TestTestConnectionVCenter(t *testing.T) {
	u, caPEM := startSim(t, simulator.VPX())
	user, pass := simLogin()
	cfg := configFor(u, user, pass, true, caPEM)
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = c.Close(context.Background()) }()

	info, err := c.TestConnection(context.Background())
	if err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	if info.Type != contracts.VMwareTypeVCenter {
		t.Fatalf("tipo detectado %q; quería %q", info.Type, contracts.VMwareTypeVCenter)
	}
	if info.InstanceUUID == "" {
		t.Fatalf("vCenter sin instance_uuid: %+v", info)
	}
}

func TestAuthFailure(t *testing.T) {
	u, caPEM := startSim(t, simulator.ESX())
	user, _ := simLogin()
	cfg := configFor(u, user, "contraseña-mala", true, caPEM)
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer func() { _ = c.Close(context.Background()) }()

	_, err = c.TestConnection(context.Background())
	if err == nil {
		t.Fatal("esperaba error de autenticación")
	}
	if got := CodeOf(err); got != CodeAuth {
		t.Fatalf("código %q; quería %q (err: %v)", got, CodeAuth, err)
	}
	if strings.Contains(err.Error(), "contraseña-mala") {
		t.Fatalf("el mensaje no debe contener la contraseña: %v", err)
	}
}

func TestTLSVerification(t *testing.T) {
	u, caPEM := startSim(t, simulator.ESX())
	user, pass := simLogin()

	// Sin CA y con verificación activada: debe fallar (certificado
	// autofirmado del simulador) con E_VMWARE_CONNECTION.
	bad := configFor(u, user, pass, true, "")
	c, err := NewClient(bad)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, terr := c.TestConnection(context.Background())
	if terr == nil {
		t.Fatal("esperaba fallo de verificación TLS sin CA")
	}
	if got := CodeOf(terr); got != CodeConnection {
		t.Fatalf("código %q; quería %q (err: %v)", got, CodeConnection, terr)
	}

	// Con la CA del simulador: debe funcionar.
	good := configFor(u, user, pass, true, caPEM)
	c2, err := NewClient(good)
	if err != nil {
		t.Fatalf("NewClient con CA: %v", err)
	}
	defer func() { _ = c2.Close(context.Background()) }()
	if _, err := c2.TestConnection(context.Background()); err != nil {
		t.Fatalf("TestConnection con CA: %v", err)
	}
}

func TestConfigValidation(t *testing.T) {
	// URL vacía.
	if _, err := NewClient(Config{Username: "u", Password: "p"}); CodeOf(err) != CodeConfig {
		t.Fatalf("URL vacía: esperaba %s, got %v", CodeConfig, err)
	}
	// URL inválida (host con espacio → url.Parse falla).
	if _, err := NewClient(Config{URL: "https:// esxi.invalid/sdk", Username: "u", Password: "p"}); CodeOf(err) != CodeConfig {
		t.Fatalf("URL inválida: esperaba %s, got %v", CodeConfig, err)
	}
	// HTTP fuera de loopback.
	if _, err := NewClient(Config{URL: "http://esxi.example.local/sdk", Username: "u", Password: "p"}); CodeOf(err) != CodeConfig {
		t.Fatalf("HTTP no loopback: esperaba %s, got %v", CodeConfig, err)
	}
	// Usuario vacío.
	if _, err := NewClient(Config{URL: "https://esxi.example.local/sdk", Password: "p"}); CodeOf(err) != CodeConfig {
		t.Fatalf("sin usuario: esperaba %s, got %v", CodeConfig, err)
	}
	// CA PEM inválida con URL válida (falla solo al conectar).
	c, err := NewClient(Config{URL: "https://esxi.example.local/sdk", Username: "u", Password: "p", CAPEM: "no-es-un-pem"})
	if err != nil {
		t.Fatalf("NewClient con CA inválida debía ser válido hasta conectar: %v", err)
	}
	if err := c.Connect(context.Background()); CodeOf(err) != CodeConfig && CodeOf(err) != CodeConnection {
		t.Fatalf("conectar con CA inválida: esperaba E_VMWARE_CONFIG/E_VMWARE_CONNECTION, got %v", err)
	}
}

func TestAcquireNFC(t *testing.T) {
	c := &Client{nfcSem: make(chan struct{}, 2)}
	ctx := context.Background()

	rel1, err := c.AcquireNFC(ctx)
	if err != nil {
		t.Fatalf("adquirir 1: %v", err)
	}
	rel2, err := c.AcquireNFC(ctx)
	if err != nil {
		t.Fatalf("adquirir 2: %v", err)
	}
	if c.MaxNFC() != 2 {
		t.Fatalf("MaxNFC %d; quería 2", c.MaxNFC())
	}

	// La tercera adquisición sin hueco debe bloquearse; con ctx cancelado
	// devuelve error NFC.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.AcquireNFC(cctx); CodeOf(err) != CodeNFC {
		t.Fatalf("tercera adquisición cancelada: esperaba %s, got %v", CodeNFC, err)
	}

	rel1()
	rel2()
	rel3, err := c.AcquireNFC(ctx)
	if err != nil {
		t.Fatalf("adquirir tras liberar: %v", err)
	}
	rel3()
}

func TestClassifyRestrictedVersion(t *testing.T) {
	err := soap.WrapVimFault(&types.RestrictedVersionFault{})
	ve := Classify(err, "https://esxi.example.local/sdk")
	if ve.Code != CodeLicenseRestricted {
		t.Fatalf("código %q; quería %q", ve.Code, CodeLicenseRestricted)
	}
}

func TestClassifyTransport(t *testing.T) {
	ve := Classify(errors.New("Post https://esxi.example.local/sdk: dial tcp: no such host"), "https://esxi.example.local/sdk")
	if ve.Code != CodeConnection {
		t.Fatalf("código %q; quería %q", ve.Code, CodeConnection)
	}
}

func TestSanitizeURL(t *testing.T) {
	got := SanitizeURL("https://usuario:secreto@vcenter.example.local/sdk")
	if strings.Contains(got, "secreto") || strings.Contains(got, "usuario") {
		t.Fatalf("SanitizeURL filtra credenciales: %q", got)
	}
	if !strings.HasPrefix(got, "https://") {
		t.Fatalf("SanitizeURL perdió el host: %q", got)
	}
	if got := SanitizeURL("no es una url"); got != "<url-inválida>" {
		t.Fatalf("SanitizeURL URL inválida: %q", got)
	}
}

func TestIsVMwareJobAndCapabilities(t *testing.T) {
	if !contracts.IsVMwareJob(contracts.JobTypeVMwareTest) {
		t.Fatal("VMWARE_TEST debe ser un job VMware")
	}
	if contracts.IsVMwareJob(contracts.JobTypeBackupVM) {
		t.Fatal("BACKUP_VM (Proxmox) no es un job VMware")
	}
	if !contracts.HasCapability([]string{"vmware:v1"}, contracts.CapabilityVMware) {
		t.Fatal("HasCapability no detecta la capacidad")
	}
}
