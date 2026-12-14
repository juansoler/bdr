// Helpers de laboratorio compartidos por los tests E2E de los paquetes
// jobs y jobs/vmware.
package jobs

import (
	"crypto/sha1"
	"crypto/x509"
	"encoding/hex"
	"strings"
)

// soapThumbprintSHA1 devuelve la huella del certificado en el formato que
// govmomi usa en SetThumbprint (hex MAYÚSCULAS con dos puntos).
func soapThumbprintSHA1(cert *x509.Certificate) string {
	if cert == nil {
		return ""
	}
	sum := sha1.Sum(cert.Raw)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = strings.ToUpper(hex.EncodeToString([]byte{b}))
	}
	return strings.Join(parts, ":")
}
