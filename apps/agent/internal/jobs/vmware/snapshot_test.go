// Tests de fase 5: lógica pura de consistencia y huérfanos (sin hipervisor;
// el ciclo de vida de snapshots se valida contra el ESXi real en lab_test.go).
package vmware

import (
	"strings"
	"testing"
	"time"
)

func TestConsistencyForMode(t *testing.T) {
	cases := []struct {
		mode        string
		quiesced    bool
		consistency string
	}{
		{"shutdown", false, "cold_shutdown"},
		{"snapshot", false, "crash_consistent"},
		{"quiesce", true, "filesystem_consistent"},
		{"quiesce", false, "crash_consistent"},
		{"", false, "crash_consistent"},
	}
	for _, tc := range cases {
		got := ConsistencyForMode(tc.mode, tc.quiesced)
		if got != tc.consistency {
			t.Errorf("ConsistencyForMode(%q, %v) = %q; quería %q", tc.mode, tc.quiesced, got, tc.consistency)
		}
	}
}

// El tiempo de gracia de huérfanos debe ser conservador (no borrar snapshots
// de jobs potencialmente en curso).
func TestOrphanGracePeriod(t *testing.T) {
	if orphanGracePeriod < 5*time.Minute {
		t.Fatalf("orphanGracePeriod demasiado corto: %v", orphanGracePeriod)
	}
}

// El prefijo BDR debe ser estable: es el contrato para distinguir snapshots
// propios de los ajenos (que NUNCA se tocan).
func TestBDRCustomSnapshotPrefix(t *testing.T) {
	if !strings.HasPrefix(BDRCustomSnapshotPrefix, "bdr-") {
		t.Fatalf("prefijo BDR inesperado: %q", BDRCustomSnapshotPrefix)
	}
}
