package log

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestSecretsRedactedFromStderr(t *testing.T) {
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	defer func() { os.Stderr = old; _ = r.Close() }()
	l, err := New(Options{Level: "info", Dir: t.TempDir(), ToStderr: true})
	if err != nil {
		_ = w.Close()
		t.Fatal(err)
	}
	attr := slog.String("token", "stderr-fixture")
	l.Info("redaction-check", attr)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stderr = old
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "stderr-fixture") {
		t.Fatalf("stderr contains fixture value: %s", b)
	}
	if !strings.Contains(string(b), "***") {
		t.Fatalf("stderr lacks redacted marker: %s", b)
	}
}
