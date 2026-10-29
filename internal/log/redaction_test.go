package log

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestTeeHandlerRedactsAllOutputs(t *testing.T) {
	var fileOut, stderrOut bytes.Buffer
	logger := slog.New(&teeHandler{
		a:    slog.NewJSONHandler(&fileOut, nil),
		b:    slog.NewTextHandler(&stderrOut, nil),
		ring: &Logger{ring: make([]Entry, 0, ringSize)},
	})
	logger = logger.With("token", "secret-from-WithAttrs", "group", slog.GroupValue(
		slog.String("password", "nested-secret"),
	))
	logger.Info("credentials", "authorization", "header-secret", "safe", "visible")

	for name, output := range map[string]string{
		"file":   fileOut.String(),
		"stderr": stderrOut.String(),
	} {
		for _, secret := range []string{"secret-from-WithAttrs", "nested-secret", "header-secret"} {
			if strings.Contains(output, secret) {
				t.Errorf("%s output leaked %q: %s", name, secret, output)
			}
		}
		if !strings.Contains(output, "***") || !strings.Contains(output, "visible") {
			t.Errorf("%s output missing redaction or safe attribute: %s", name, output)
		}
	}

	// Also exercise Record attrs and nested group attrs in the in-memory ring.
	ring := &Logger{ring: make([]Entry, 0, ringSize)}
	h := &teeHandler{a: slog.NewJSONHandler(&bytes.Buffer{}, nil), ring: ring}
	record := slog.NewRecord(time.Now(), slog.LevelInfo, "ring", 0)
	record.AddAttrs(slog.String("apiKey", "ring-secret"), slog.Group("auth", slog.String("token", "nested-ring-secret")))
	if err := h.Handle(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	got := ring.Recent(1)
	if len(got) != 1 || got[0].Attrs["apiKey"] != "***" {
		t.Fatalf("ring attrs not redacted: %#v", got)
	}
	group, ok := got[0].Attrs["auth"].([]slog.Attr)
	if !ok || len(group) != 1 || group[0].Value.String() != "***" {
		t.Fatalf("nested ring attrs not redacted: %#v", got[0].Attrs["auth"])
	}
}
