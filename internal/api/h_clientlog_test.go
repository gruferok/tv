package api

import (
	"strings"
	"testing"
)

func TestSafeClientLogDetailRedactsSecrets(t *testing.T) {
	got := safeClientLogDetail(`{"mode":"direct","auth":{"token":"do-not-store"},"password":"also-secret","stream":"http://stream.example.invalid:8002/file?id=4&token=url-secret"}`)
	if got == "" {
		t.Fatal("валидный JSON не должен отбрасываться")
	}
	if strings.Contains(got, "do-not-store") || strings.Contains(got, "also-secret") || strings.Contains(got, "url-secret") {
		t.Fatalf("секрет остался в диагностическом журнале: %s", got)
	}
	if !strings.Contains(got, `"token":"***"`) {
		t.Fatalf("token не замаскирован: %s", got)
	}
}

func TestSafeDiagnosticTextRemovesURLSecrets(t *testing.T) {
	got := safeDiagnosticText("AVPlay failed at http://user:pass@stream.example.invalid:8002/file?id=4&token=url-secret")
	for _, secret := range []string{"user:pass", "url-secret", "?id=4"} {
		if strings.Contains(got, secret) {
			t.Fatalf("секрет или query остался в тексте диагностики: %s", got)
		}
	}
}

func TestSafeClientLogDetailRejectsFreeText(t *testing.T) {
	if got := safeClientLogDetail("arbitrary console output with a possible secret"); got != "" {
		t.Fatalf("произвольный текст не должен попадать в постоянный лог: %q", got)
	}
}
