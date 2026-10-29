package log

import (
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestSecretsRedactedFromFileAndRing(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()

	nested := redactSlogAttr(slog.Group("auth", slog.String("token", "fixture-one")))
	password := redactSlogAttr(slog.String("password", "fixture-two"))
	l.Info("credential-check", nested, password)
	if got := l.Recent(1)[0].Attrs; got["auth.token"] != "***" || got["password"] != "***" {
		t.Fatalf("ring contains unredacted attrs: %#v", got)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(l.FilePath())
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if strings.Contains(text, "fixture-one") || strings.Contains(text, "fixture-two") {
		t.Fatalf("log file contains fixture value: %s", text)
	}
	if !strings.Contains(text, "***") {
		t.Fatalf("redacted values missing from log: %s", text)
	}
}

func TestWithGroupRedactsSecretPath(t *testing.T) {
	l, err := New(Options{Level: "info", Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	l.WithGroup("authorization").Info("grouped", "credential", "fixture-three")
	if got := l.Recent(1)[0].Attrs["credential"]; got != "***" {
		t.Fatalf("WithGroup secret path not redacted, got %#v", got)
	}
}
