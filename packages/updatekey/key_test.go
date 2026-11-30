package updatekey

import (
	"crypto/ed25519"
	"encoding/base64"
	"testing"
)

func TestPublicKeyBase64Valid(t *testing.T) {
	if PublicKeyBase64 == "" {
		t.Fatal("PublicKeyBase64 no debe estar vacía")
	}
	raw, err := base64.StdEncoding.DecodeString(PublicKeyBase64)
	if err != nil {
		t.Fatalf("base64 inválido en PublicKeyBase64: %v", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		t.Fatalf("longitud de clave = %d, quiero %d", len(raw), ed25519.PublicKeySize)
	}
}
