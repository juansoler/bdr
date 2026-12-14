// Catálogo de errores del proveedor VMware. Cada fallo se traduce a un
// código del catálogo de la API para que el panel lo muestre con contexto
// útil SIN exponer credenciales (los mensajes se construyen a partir de
// URLs sanitizadas y faults de vSphere, nunca del userinfo de la URL).
package vmware

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"

	"github.com/vmware/govmomi/vim25/soap"
	"github.com/vmware/govmomi/vim25/types"
)

// Códigos del proveedor VMware (§14 de la especificación + extensiones).
const (
	CodeConnection        = "E_VMWARE_CONNECTION"          // no se puede conectar a ESXi/vCenter
	CodeAuth              = "E_VMWARE_AUTH"                // credenciales o permisos incorrectos
	CodeInventory         = "E_VMWARE_INVENTORY"           // error obteniendo inventario
	CodeVMNotFound        = "E_VMWARE_VM_NOT_FOUND"        // VM inexistente
	CodeSnapshot          = "E_VMWARE_SNAPSHOT"            // error creando/gestionando snapshot
	CodeQuiesce           = "E_VMWARE_QUIESCE"             // error de quiescing
	CodeNFC               = "E_VMWARE_NFC"                 // error de transferencia NFC
	CodeCBT               = "E_VMWARE_CBT"                 // error o inconsistencia en CBT
	CodeDisk              = "E_VMWARE_DISK"                // error leyendo o escribiendo discos
	CodeDatastore         = "E_VMWARE_DATASTORE"           // datastore inaccesible o sin espacio
	CodeCreate            = "E_VMWARE_CREATE"              // error creando VM
	CodeRestore           = "E_VMWARE_RESTORE"             // error restaurando VM
	CodeVerify            = "E_VMWARE_VERIFY"              // error de integridad
	CodeUnsupported       = "E_VMWARE_UNSUPPORTED"         // configuración no soportada
	CodeLicenseRestricted = "E_VMWARE_LICENSE_RESTRICTED"  // ESXi gratuito: API de solo lectura
	CodeCredentials       = "E_VMWARE_CREDENTIALS"         // entrega de credenciales fallida (canal mTLS)
	CodeConfig            = "E_VMWARE_CONFIG"              // configuración de instancia inválida
)

// Error asocia un fallo del proveedor VMware a un código del catálogo.
// Implementa error y errorDescarga-style wrapping para permitir errors.Is/As.
type Error struct {
	Code    string
	Message string
	Err     error // causa subyacente (opcional)
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Message, e.Err)
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// Errorf construye un Error con formato.
func Errorf(code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap envuelve err con código y mensaje.
func Wrap(err error, code, format string, args ...any) *Error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Err: err}
}

// CodeOf devuelve el código VMware de un error (o vacío si no es del proveedor).
func CodeOf(err error) string {
	var ve *Error
	if errors.As(err, &ve) && ve.Code != "" {
		return ve.Code
	}
	return ""
}

// SanitizeURL elimina el userinfo (usuario:contraseña) de una URL antes de
// incluirse en mensajes o logs.
func SanitizeURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "<url-inválida>"
	}
	u.User = nil
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u.Redacted()
}

// Classify traduce un error de transporte/SDK de govmomi a un Error del
// catálogo. Reconoce:
//   - RestrictedVersionFault → E_VMWARE_LICENSE_RESTRICTED (ESXi gratuito).
//   - InvalidLogin / NoPermission de vSphere → E_VMWARE_AUTH.
//   - Errores de red/TLS → E_VMWARE_CONNECTION.
func Classify(err error, endpoint string) *Error {
	if err == nil {
		return nil
	}
	if code := CodeOf(err); code != "" {
		var ve *Error
		_ = errors.As(err, &ve)
		return ve
	}
	endpoint = SanitizeURL(endpoint)
	// Fault tipado de vSphere. En esta versión de govmomi el detalle SOAP
	// guarda el fault como VALOR (no puntero), así que el detalle se normaliza
	// con reflect antes de clasificar por tipo (un switch de tipos directo no
	// estrecha la variable y los casos por valor no implementan la interfaz).
	if fault := vimFaultOf(err); fault != nil {
		switch {
		case hasFault[*types.RestrictedVersionFault](fault):
			return Errorf(CodeLicenseRestricted,
				"la licencia de %s restringe la API de vSphere (ESXi gratuito): usa vCenter o una licencia con API habilitada", endpoint)
		case hasFault[*types.InvalidLogin](fault):
			return Errorf(CodeAuth, "autenticación rechazada por %s: usuario o contraseña incorrectos", endpoint)
		case hasFault[*types.NoPermission](fault):
			return Wrap(err, CodeAuth, "permisos insuficientes para %s (revisa el rol del usuario)", endpoint)
		case hasFault[*types.ManagedObjectNotFound](fault):
			// Un moref borrado (VM eliminada entre el inventario y el job) no
			// es un problema de conexión: reintentar no arregla nada.
			obj := ""
			if monf := faultOf[*types.ManagedObjectNotFound](fault); monf != nil {
				obj = monf.Obj.Value
			}
			return Errorf(CodeVMNotFound, "el objeto %s ya no existe en %s (borrado o recreado)", obj, endpoint)
		}
	}
	if soap.IsSoapFault(err) {
		if sf := soap.ToSoapFault(err); sf != nil && sf.String != "" {
			if isAuthFaultText(sf.String) {
				return Errorf(CodeAuth, "autenticación rechazada por %s: %s", endpoint, sf.String)
			}
			if strings.Contains(strings.ToLower(sf.String), "vmware tools") ||
				strings.Contains(strings.ToLower(sf.String), "guestoperations") {
				return Errorf(CodeQuiesce, "%s (VMware Tools no disponible en el guest)", sf.String)
			}
			return Errorf(CodeConnection, "vSphere %s: %s", endpoint, sf.String)
		}
	}
	if soap.IsCertificateUntrusted(err) {
		return Wrap(err, CodeConnection,
			"el certificado TLS de %s no es de confianza (configura la CA del certificado en la instancia o desactiva la verificación TLS conscientemente)", endpoint)
	}
	// Errores de transporte: x509, handshake TLS, DNS, conexión rechazada…
	msg := err.Error()
	if isTLSOrNetwork(msg) {
		return Wrap(err, CodeConnection, "no se pudo conectar a %s", SanitizeURL(endpoint))
	}
	if strings.Contains(strings.ToLower(msg), "permission") ||
		strings.Contains(strings.ToLower(msg), "not authenticated") ||
		strings.Contains(strings.ToLower(msg), "login failed") ||
		strings.Contains(strings.ToLower(msg), "incorrect user name or password") {
		return Wrap(err, CodeAuth, "autenticación rechazada por %s", SanitizeURL(endpoint))
	}
	return Wrap(err, CodeConnection, "error contra %s", SanitizeURL(endpoint))
}

// vimFaultOf extrae el fault tipado de un error vSphere, tanto si el SDK lo
// envuelve como vimFaultError como si llega como soapFaultError con el fault
// en el detalle (posiblemente como VALOR, no puntero, según cómo lo
// serialice el host).
func vimFaultOf(err error) types.BaseMethodFault {
	if err == nil {
		return nil
	}
	if soap.IsVimFault(err) {
		return soap.ToVimFault(err)
	}
	if soap.IsSoapFault(err) {
		sf := soap.ToSoapFault(err)
		if sf == nil || sf.Detail.Fault == nil {
			return nil
		}
		return pointerFault(sf.Detail.Fault)
	}
	return nil
}

// pointerFault normaliza un fault almacenado como valor a puntero (el
// decorador XML de govmomi puede crear el tipo valor, que no implementa
// BaseMethodFault al tener los getters con receptor puntero).
func pointerFault(v any) types.BaseMethodFault {
	if v == nil {
		return nil
	}
	if f, ok := v.(types.BaseMethodFault); ok {
		return f
	}
	val := reflect.ValueOf(v)
	if val.Kind() != reflect.Pointer {
		ptr := reflect.New(val.Type())
		ptr.Elem().Set(val)
		val = ptr
	}
	if f, ok := val.Interface().(types.BaseMethodFault); ok {
		return f
	}
	return nil
}

// hasFault indica si el fault es del tipo T (puntero).
func hasFault[T types.BaseMethodFault](fault types.BaseMethodFault) bool {
	_, ok := fault.(T)
	return ok
}

// faultOf devuelve el fault del tipo T (puntero) o nil.
func faultOf[T types.BaseMethodFault](fault types.BaseMethodFault) T {
	f, _ := fault.(T)
	return f
}

func isTLSOrNetwork(msg string) bool {	l := strings.ToLower(msg)
	for _, marker := range []string{
		"x509", "certificate", "tls", "ssl", "connection refused", "no such host",
		"no route to host", "i/o timeout", "dial tcp", "broken pipe", "eof",
		"handshake", "context deadline", "connect:",
	} {
		if strings.Contains(l, marker) {
			return true
		}
	}
	return false
}

func isAuthFaultText(msg string) bool {
	l := strings.ToLower(msg)
	return strings.Contains(l, "permission to perform") ||
		strings.Contains(l, "not authenticated") ||
		strings.Contains(l, "incorrect user name") ||
		strings.Contains(l, "authentication failed") ||
		strings.Contains(l, "cannot complete login") ||
		strings.Contains(l, "login failure")
}
