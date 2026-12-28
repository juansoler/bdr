package contracts

import (
	"fmt"
	"strings"
)

// Estrategias de redimensionado de particiones al cambiar el tamaño del disco
// destino durante una restauración.
const (
	DiskResizeModeAuto         = "auto"         // expande la última al agrandar; proporcional al reducir
	DiskResizeModeExpandLast   = "expand-last"  // asigna todo el espacio extra a la última partición redimensionable
	DiskResizeModeProportional = "proportional" // reparte el cambio proporcionalmente respetando mínimos
	DiskResizeModeKeep         = "keep"         // mantiene tamaños de partición (deja espacio sin asignar o falla si no cabe)
)

// DiskResizeSpec solicita un tamaño destino distinto para un disco del
// manifiesto durante una restauración como VM nueva.
type DiskResizeSpec struct {
	DiskIndex int    `json:"disk_index"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	SizeGiB   int64  `json:"size_gib,omitempty"`
	Mode      string `json:"mode,omitempty"`
}

// EffectiveSizeBytes devuelve el tamaño solicitado en bytes (SizeBytes tiene
// prioridad sobre SizeGiB).
func (d DiskResizeSpec) EffectiveSizeBytes() int64 {
	if d.SizeBytes > 0 {
		return d.SizeBytes
	}
	if d.SizeGiB > 0 {
		return d.SizeGiB << 30
	}
	return 0
}

// NormalizeDiskResizeMode normaliza y valida una estrategia de redimensionado.
// Una cadena vacía se interpreta como DiskResizeModeAuto.
func NormalizeDiskResizeMode(mode string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(mode))
	switch m {
	case "", DiskResizeModeAuto:
		return DiskResizeModeAuto, nil
	case DiskResizeModeExpandLast, DiskResizeModeProportional, DiskResizeModeKeep:
		return m, nil
	default:
		return "", fmt.Errorf("disk_resize_mode inválido: %q (usa auto | expand-last | proportional | keep)", mode)
	}
}

// ValidateDiskResizeSpecs valida el modo por defecto y la lista de overrides
// de tamaño de disco (sin índices negativos, duplicados ni tamaños <= 0).
func ValidateDiskResizeSpecs(specs []DiskResizeSpec, defaultMode string) error {
	if _, err := NormalizeDiskResizeMode(defaultMode); err != nil {
		return err
	}
	seen := make(map[int]bool, len(specs))
	for _, s := range specs {
		if s.DiskIndex < 0 {
			return fmt.Errorf("disk_index inválido: %d (debe ser >= 0)", s.DiskIndex)
		}
		if seen[s.DiskIndex] {
			return fmt.Errorf("disk_index duplicado en disk_resizes: %d", s.DiskIndex)
		}
		seen[s.DiskIndex] = true
		if s.EffectiveSizeBytes() <= 0 {
			return fmt.Errorf("el tamaño destino para el disco %d debe ser mayor que 0", s.DiskIndex)
		}
		if _, err := NormalizeDiskResizeMode(s.Mode); err != nil {
			return fmt.Errorf("disco %d: %w", s.DiskIndex, err)
		}
	}
	return nil
}
