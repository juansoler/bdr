// Cliente vSphere del proveedor VMware: encapsula govmomi (HTTPS + SOAP)
// para ESXi standalone y vCenter. La verificación TLS está activada por
// defecto; las CA privadas se facilitan con CAPEM. Las sesiones se cierran
// al terminar cada job (Logout) y los timeouts/cancelaciones viajan en el
// context.Context.
package vmware

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/juansoler/bdr/packages/contracts"
	"github.com/vmware/govmomi"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/session"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// Timeout por defecto de operaciones puntuales (sin ctx con deadline propio).
const defaultTimeout = 5 * time.Minute

// MaxConcurrentNFCDefecto del semáforo de transferencias NFC por host:
// hostd admite pocas sesiones NFC simultáneas; con 2 evitamos agotarlo.
const MaxConcurrentNFCDefault = 2

// Config describe una conexión a ESXi o vCenter.
type Config struct {
	URL       string // https://host/sdk
	Username  string
	Password  string
	VerifyTLS bool   // true por defecto; CAPEM aporta la CA privada
	CAPEM     string // PEM de CA(s) de confianza (opcional)
	// Thumbprint: huella SHA-1 del certificado del servidor (hex, con o sin
	// dos puntos) para verificación TLS por pinning cuando el certificado
	// es autofirmado y no cubre la IP (los ESXi standalone la emiten al
	// FQDN). Alternativa a CAPEM sin desactivar la verificación.
	Thumbprint string
	// UserAgent: identifica al cliente ante hostd (se fija ANTES del login:
	// hostd registra el UA de la sesión). Vacío = el defecto de govmomi.
	UserAgent string
	Type      string // esxi | vcenter (informativo; se detecta al conectar)
	Timeout   time.Duration
	// MaxNFC: límite de transferencias NFC simultáneas por host (semáforo
	// del cliente). 0 = MaxConcurrentNFCDefault.
	MaxNFC int
}

// Client es un cliente vSphere conectado (sesión SOAP activa).
type Client struct {
	Config

	// soap/govmomi bajo la sesión autenticada.
	gc *govmomi.Client

	// nfcSem acota transferencias NFC simultáneas por host.
	nfcSem chan struct{}
}

// NewClient valida la configuración sin conectar.
func NewClient(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.URL) == "" {
		return nil, Errorf(CodeConfig, "la URL de la instancia VMware es obligatoria (https://host/sdk)")
	}
	u, err := soap.ParseURL(cfg.URL)
	if err != nil || u == nil {
		return nil, Errorf(CodeConfig, "URL de VMware inválida (%s): %v", SanitizeURL(cfg.URL), err)
	}
	// HTTPS obligatorio salvo loopback (desarrollo y tests con vcsim).
	if u.Scheme != "https" && !isLoopbackHost(u.Hostname()) {
		return nil, Errorf(CodeConfig, "la URL de VMware debe ser HTTPS (%s)", SanitizeURL(cfg.URL))
	}
	if cfg.Username == "" {
		return nil, Errorf(CodeConfig, "el usuario de la instancia VMware es obligatorio")
	}
	maxNFC := cfg.MaxNFC
	if maxNFC <= 0 {
		maxNFC = MaxConcurrentNFCDefault
	}
	c := &Client{Config: cfg, nfcSem: make(chan struct{}, maxNFC)}
	return c, nil
}

// Connect abre sesión SOAP (Login). Idempotente: si ya hay sesión activa,
// la reutiliza. NO usa SessionIsActive (devuelve false contra ESXi
// standalone: solo funciona contra vCenter); usa currentSession, que es
// fiable en ambos. Cerrar/reconectar aquí invalidaría cualquier objeto
// govmomi capturado antes (Folder, Finder, VM...) con la sesión anterior.
func (c *Client) Connect(ctx context.Context) error {
	if c.gc != nil {
		sm := session.NewManager(c.gc.Client)
		if session, err := sm.UserSession(ctx); err == nil && session != nil {
			return nil
		}
		// Sesión caducada de verdad: logout silencioso y reconexión.
		_ = c.Close(ctx)
	}
	u, err := soap.ParseURL(c.URL)
	if err != nil || u == nil {
		return Errorf(CodeConfig, "URL de VMware inválida (%s)", SanitizeURL(c.URL))
	}
	u.User = url.UserPassword(c.Username, c.Password)

	sc := soap.NewClient(u, !c.VerifyTLS)
	if ua := c.UserAgent; ua != "" {
		sc.UserAgent = ua
	}
	if t := c.Timeout; t > 0 {
		sc.Timeout = t
	} else {
		sc.Timeout = defaultTimeout
	}
	// TLS: la CA privada va como pool de confianza; InsecureSkipVerify solo
	// si el operador desactivó explícitamente la verificación. Importante:
	// govmomi diala TLS con su transport interno (DefaultTransport), no con
	// el Transport del http.Client embebido: hay que mutar ese mismo puntero.
	if c.Thumbprint != "" {
		// Verificación por huella: govmomi diala, y si el certificado no es
		// de confianza por CA, valida contra esta huella (case-insensitive,
		// con o sin dos puntos).
		sc.SetThumbprint(u.Host, normalizeThumbprint(c.Thumbprint))
	}
	if c.CAPEM != "" || !c.VerifyTLS {
		if tr := sc.DefaultTransport(); tr != nil {
			cfg := &tls.Config{InsecureSkipVerify: !c.VerifyTLS}
			if c.CAPEM != "" {
				pool := x509.NewCertPool()
				if !pool.AppendCertsFromPEM([]byte(c.CAPEM)) {
					return Errorf(CodeConfig, "el PEM de CA de %s no contiene certificados válidos", SanitizeURL(c.URL))
				}
				cfg.RootCAs = pool
			}
			tr.TLSClientConfig = cfg
		}
	}

	vc, err := vim25.NewClient(ctx, sc)
	if err != nil {
		return Classify(err, c.URL)
	}
	gc := &govmomi.Client{Client: vc, SessionManager: session.NewManager(vc)}
	if err := gc.SessionManager.Login(ctx, url.UserPassword(c.Username, c.Password)); err != nil {
		sc.CloseIdleConnections()
		return Classify(err, c.URL)
	}
	c.gc = gc
	return nil
}

// Close cierra la sesión (Logout). Seguro llamarlo varias veces.
func (c *Client) Close(ctx context.Context) error {
	if c.gc == nil {
		return nil
	}
	gc := c.gc
	c.gc = nil
	// Logout con timeout corto: no debe bloquear la limpieza de un job.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := gc.SessionManager.Logout(lctx); err != nil && ctx.Err() == nil {
		return Wrap(err, CodeConnection, "no se pudo cerrar la sesión de %s", SanitizeURL(c.URL))
	}
	return nil
}

// vim25 expone el cliente tipado para el resto del proveedor
// (inventario, snapshots, NFC, CBT).
func (c *Client) vim() *vim25.Client { return c.gc.Client }

// TestInfo resume el resultado de TestConnection.
type TestInfo struct {
	Type         string // esxi | vcenter
	Name         string // sobre.Name (p. ej. "VMware ESXi")
	Version      string // sobre.Version
	APIVersion   string // sobre.APIVersion
	InstanceUUID string // instanceUuid (vCenter) o uuid del host (ESXi standalone)
}

// TestConnection valida que hay sesión activa y devuelve la ficha del
// producto. Distingue ESXi standalone de vCenter por el ApiType.
func (c *Client) TestConnection(ctx context.Context) (*TestInfo, error) {
	if err := c.Connect(ctx); err != nil {
		return nil, err
	}
	about := c.vim().ServiceContent.About
	info := &TestInfo{
		Name:       about.Name,
		Version:    about.Version,
		APIVersion: about.ApiVersion,
	}
	switch {
	case c.gc.IsVC():
		info.Type = contracts.VMwareTypeVCenter
		info.InstanceUUID = about.InstanceUuid
	default:
		info.Type = contracts.VMwareTypeESXi
		// ESXi standalone no expone instanceUuid en AboutInfo; el UUID del
		// host llega por inventario (HostSystem.Hardware.SystemInfo.Uuid).
		info.InstanceUUID = about.InstanceUuid
	}
	return info, nil
}

// ShutdownGuest ejecuta un apagado limpio del guest (VMware Tools) y espera
// a que la VM quede apagada dentro del timeout. Si Tools no responde o no
// apaga a tiempo, FALLA (no se fuerza PowerOff: eso sería crash y la
// consistencia declarada sería mentira).
func (c *Client) ShutdownGuest(ctx context.Context, moref string, timeout time.Duration) error {
	vm := object.NewVirtualMachine(c.vim(), types.ManagedObjectReference{
		Type: "VirtualMachine", Value: moref,
	})
	if err := vm.ShutdownGuest(ctx); err != nil {
		return Classify(err, c.URL)
	}
	// Espera activa hasta poweredOff.
	deadline := time.Now().Add(timeout)
	for {
		state, err := vm.PowerState(ctx)
		if err != nil {
			return Classify(err, c.URL)
		}
		if state == types.VirtualMachinePowerStatePoweredOff {
			return nil
		}
		if time.Now().After(deadline) {
			return Errorf(CodeQuiesce,
				"la VM no se apagó limpiamente en %s (VMware Tools ausente o apagado forzado necesario); usa el modo snapshot o sube shutdown_timeout_sec", timeout)
		}
		select {
		case <-ctx.Done():
			return Wrap(ctx.Err(), CodeQuiesce, "cancelado esperando el apagado de la VM")
		case <-time.After(2 * time.Second):
		}
	}
}

// PowerOff apaga la VM bruscamente (equivale a tirar del cable; la
// consistencia resultante es crash_consistent).
func (c *Client) PowerOff(ctx context.Context, moref string) error {
	vm := object.NewVirtualMachine(c.vim(), types.ManagedObjectReference{
		Type: "VirtualMachine", Value: moref,
	})
	task, err := vm.PowerOff(ctx)
	if err != nil {
		return Classify(err, c.URL)
	}
	return task.Wait(ctx)
}

// PowerOn enciende la VM (restauración o arranque tras un backup shutdown).
func (c *Client) PowerOn(ctx context.Context, moref string) error {
	vm := object.NewVirtualMachine(c.vim(), types.ManagedObjectReference{
		Type: "VirtualMachine", Value: moref,
	})
	task, err := vm.PowerOn(ctx)
	if err != nil {
		return Classify(err, c.URL)
	}
	return task.Wait(ctx)
}

// Type devuelve el tipo de instancia conectada (esxi | vcenter); vacío si
// no hay sesión.
func (c *Client) Type() string {
	if c.gc == nil {
		return ""
	}
	if c.gc.IsVC() {
		return contracts.VMwareTypeVCenter
	}
	return contracts.VMwareTypeESXi
}

// AcquireNFC toma una plaza del semáforo NFC por host (bloquea hasta que
// haya hueco o se cancele ctx). Devuelve la función de liberación.
func (c *Client) AcquireNFC(ctx context.Context) (func(), error) {
	select {
	case c.nfcSem <- struct{}{}:
		return func() { <-c.nfcSem }, nil
	case <-ctx.Done():
		return nil, Wrap(ctx.Err(), CodeNFC, "cancelado esperando plaza NFC en %s", SanitizeURL(c.URL))
	}
}

// MaxNFC devuelve el límite NFC activo del cliente.
func (c *Client) MaxNFC() int { return cap(c.nfcSem) }

// normalizeThumbprint normaliza una huella al formato de govmomi: hex
// MAYÚSCULAS separadas por dos puntos (SHA-1 de 40 dígitos o SHA-256 de 64).
func normalizeThumbprint(tp string) string {
	var hex []rune
	for _, r := range tp {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			hex = append(hex, unicode.ToUpper(r))
		}
	}
	if len(hex) == 0 {
		return ""
	}
	var b strings.Builder
	for i, r := range hex {
		if i > 0 && i%2 == 0 {
			b.WriteByte(':')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	return h == "localhost" || h == "127.0.0.1" || strings.HasSuffix(h, ".localhost") || h == "::1"
}
