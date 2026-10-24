package hls

import (
	"os"
	"path/filepath"
	"testing"
)

// contentTypeFor решает, с каким типом отдаём сегмент ТВ. Не тот тип — и плеер
// откажется играть поток, хотя сегменты на месте.
func TestContentTypeFor(t *testing.T) {
	cases := []struct{ name, want string }{
		{"seg0.ts", "video/mp2t"},
		{"seg123.ts", "video/mp2t"},
		{"init.mp4", "video/mp4"},
		{"chunk1.m4s", "video/mp4"},
		{"subs.vtt", "text/vtt; charset=utf-8"},
		{"master.m3u8", "application/octet-stream"},
		{"unknown.bin", "application/octet-stream"},
		{"", "application/octet-stream"},
	}
	for _, c := range cases {
		if got := contentTypeFor(c.name); got != c.want {
			t.Errorf("contentTypeFor(%q) = %q, ожидалось %q", c.name, got, c.want)
		}
	}
}

// countSegments считает то, по чему ждут старта потока: сколько сегментов ffmpeg
// уже записал. Ошибка здесь — «ТВ показывает чёрный экран, хотя ffmpeg работает».
func TestCountSegments(t *testing.T) {
	dir := t.TempDir()
	if got := countSegments(dir); got != 0 {
		t.Fatalf("пустой каталог: countSegments = %d, ожидалось 0", got)
	}
	for _, name := range []string{"seg0.ts", "seg1.ts", "seg2.m4s", "init.mp4",
		"master.m3u8", "subs.vtt", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("не создать %s: %v", name, err)
		}
	}
	// Считаем только сегменты: .ts и .m4s. Плейлисты и субтитры — не сегменты.
	if got := countSegments(dir); got != 3 {
		t.Fatalf("countSegments = %d, ожидалось 3", got)
	}
}

func TestCountSegmentsMissingDir(t *testing.T) {
	// Несуществующий каталог — не повод падать: это нормальное состояние,
	// пока ffmpeg не создал первый сегмент.
	if got := countSegments(filepath.Join(t.TempDir(), "no-such-dir")); got != 0 {
		t.Fatalf("countSegments(несуществующий) = %d, ожидалось 0", got)
	}
}
