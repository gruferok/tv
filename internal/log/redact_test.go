package log

import (
	"log/slog"
	"os"
	"strings"
	"testing"
)

// Секреты не попадают ни в файл, ни в кольцо, включая группы и With-атрибуты
// (ревью 8, S4; подтверждено агентами 1 и 6).
func TestFileDoesNotContainSecrets(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	l.With("password", "PASS777").Info("с атрибутами")
	l.Info("вход", "token", "SECRET123", "видно", "visible-value",
		slog.Group("g", slog.String("apiKey", "KEY999"), slog.String("tag", "ok")))
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(l.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"SECRET123", "KEY999", "PASS777"} {
		if strings.Contains(text, secret) {
			t.Errorf("в файле лога есть секрет %q:\n%s", secret, text)
		}
	}
	if !strings.Contains(text, "visible-value") || !strings.Contains(text, `"tag":"ok"`) {
		t.Errorf("несекретные атрибуты пропали:\n%s", text)
	}
}
