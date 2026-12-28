package jobs

import "testing"

func TestNormalizeProxSaveArchivePathSecurity(t *testing.T) {
	bad := []string{
		"../etc/passwd",
		"etc/pve/../../../etc/cron.d/pwn",
		"pve/sdn/../../../../tmp/evil",
		"a\x00b",
		".",
		"..",
	}
	for _, in := range bad {
		if got := normalizeProxSaveArchivePath(in); got != "" {
			t.Fatalf("normalizeProxSaveArchivePath(%q) = %q, want empty", in, got)
		}
	}
	if got := normalizeProxSaveArchivePath("etc/pve/storage.cfg"); got != "pve/storage.cfg" {
		t.Fatalf("got %q, want pve/storage.cfg", got)
	}
}
