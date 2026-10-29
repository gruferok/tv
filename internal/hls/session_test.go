package hls

import (
	"os"
	"path/filepath"
	"testing"
)

// Stop с обходом пути не должен удалять каталоги вне cacheDir (ревью 8, S1).
func TestStopRejectsTraversalSession(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "data", "cache", "hls")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(root, "data", "keep")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(victim, "library.db")
	if err := os.WriteFile(marker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	p := New(nil, nil, nil, nil, nil, cacheDir)
	for _, bad := range []string{"../keep", "../../data", "..", ".", "", "a/b"} {
		p.Stop(bad)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("Stop удалил файл вне cacheDir: %v", err)
	}
}

func TestValidSession(t *testing.T) {
	good := []string{"s_1a2b3c4d", "p-ab_12", "abc"}
	bad := []string{"", "..", "../x", "a/b", `a\b`, "a.b", "a b", "%2e%2e", string(make([]byte, 65))}
	for _, s := range good {
		if !ValidSession(s) {
			t.Errorf("ValidSession(%q) = false, want true", s)
		}
	}
	for _, s := range bad {
		if ValidSession(s) {
			t.Errorf("ValidSession(%q) = true, want false", s)
		}
	}
}
