package hls

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStopRejectsUntrustedSessionPath(t *testing.T) {
	root := t.TempDir()
	cache := filepath.Join(root, "data", "cache", "hls")
	outside := filepath.Join(root, "data", "important.db")
	if err := os.MkdirAll(filepath.Dir(outside), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	p := &Proxy{cacheDir: cache}
	for _, id := range []string{"../../data", "../../../", "", "s_../x", "s_1234567g"} {
		p.Stop(id)
	}
	got, err := os.ReadFile(outside)
	if err != nil {
		t.Fatalf("outside file was removed: %v", err)
	}
	if string(got) != "keep" {
		t.Fatalf("outside file changed: %q", got)
	}
}

func TestValidSessionID(t *testing.T) {
	for _, id := range []string{"s_0123abcd", "s_1730000000123456789"} {
		if !validSessionID(id) {
			t.Errorf("validSessionID(%q) = false", id)
		}
	}
	for _, id := range []string{"", "s_../data", "../s_0123abcd", "s_1234567g"} {
		if validSessionID(id) {
			t.Errorf("validSessionID(%q) = true", id)
		}
	}
}
