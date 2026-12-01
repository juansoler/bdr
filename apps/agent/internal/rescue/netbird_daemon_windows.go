//go:build windows

package rescue

import "errors"

// startNetBirdDaemon no aplica en Windows: NetBird solo se incluye en la ISO
// de rescate (Linux live). El stub existe para que el paquete compile en
// todas las plataformas del agente.
func startNetBirdDaemon() (<-chan error, error) {
	return nil, errors.New("NetBird solo está disponible en el entorno live de la ISO (Linux)")
}
