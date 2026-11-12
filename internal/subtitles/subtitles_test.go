package subtitles

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
)

func TestNormalizeLang(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"ru", "ru"},
		{"RUS", "ru"},
		{"Russian", "ru"},
		{"ru-RU", "ru"},
		{"ru.vtt", "ru"},
		{"rus.json", "ru"},
		{"ru.forced.srt", "ru-forced"},
		{"ru-2.vtt", "ru-2"},
		{"eng", "en"},
		{"en-US", "en"},
		{"en-GB.vtt", "en"},
		{"ukr", "uk"},
		{"ger", "de"},
		{"deu", "de"},
		{"fre", "fr"},
		{"spa", "es"},
		{"ita", "it"},
		{"jpn", "ja"},
		{"kor", "ko"},
		{"chi", "zh"},
		{"zh-Hans", "zh"},
		{"", "und"},
		{"unk", "und"},
		{"unknown", "und"},
		{"../ru", "und"},
	}
	for _, tc := range cases {
		if got := NormalizeLang(tc.in); got != tc.want {
			t.Errorf("NormalizeLang(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestToUTF8Encodings(t *testing.T) {
	// 1. UTF-8 с BOM и CRLF.
	utf8BOM := append([]byte{0xEF, 0xBB, 0xBF}, []byte("Привет\r\nМир\r")...)
	if got := ToUTF8(utf8BOM); got != "Привет\nМир\n" {
		t.Fatalf("UTF-8 BOM: got %q", got)
	}

	// 2. UTF-16 LE BOM ("Тест\r\n").
	utf16LE := []byte{
		0xFF, 0xFE,
		0x22, 0x04,
		0x35, 0x04,
		0x41, 0x04,
		0x42, 0x04,
		0x0D, 0x00,
		0x0A, 0x00,
	}
	if got := ToUTF8(utf16LE); got != "Тест\n" {
		t.Fatalf("UTF-16 LE: got %q", got)
	}

	// 3. UTF-16 BE BOM ("Ок").
	utf16BE := []byte{
		0xFE, 0xFF,
		0x04, 0x1E,
		0x04, 0x3A,
	}
	if got := ToUTF8(utf16BE); got != "Ок" {
		t.Fatalf("UTF-16 BE: got %q", got)
	}

	// 4. Windows-1251 ("Привет, ёжик!").
	cp1251 := []byte{
		0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2,
		',', ' ',
		0xB8, 0xE6, 0xE8, 0xEA, '!',
	}
	if got := ToUTF8(cp1251); got != "Привет, ёжик!" {
		t.Fatalf("CP1251: got %q, want %q", got, "Привет, ёжик!")
	}

	// 5. Windows-1252 ("Café déjà vu").
	cp1252 := []byte{'C', 'a', 'f', 0xE9, ' ', 'd', 0xE9, 'j', 0xE0, ' ', 'v', 'u'}
	if got := ToUTF8(cp1252); got != "Café déjà vu" {
		t.Fatalf("CP1252: got %q, want %q", got, "Café déjà vu")
	}
}

func TestSRTToWebVTT(t *testing.T) {
	srt := "\xEF\xBB\xBF1\r\n" +
		"00:00:01,250 --> 00:00:04,500\r\n" +
		"{\\an8}<font color=\"#ffff00\">Первая строка</font>\r\n" +
		"<i>Вторая строка</i>\r\n\r\n" +
		"2\r\n" +
		"01:02,5 --> 01:05,05\r\n" +
		"Короткий таймкод\r\n"

	vtt, cues := ConvertToVTT("srt", []byte(srt))
	if !strings.HasPrefix(vtt, "WEBVTT\n\n") {
		t.Fatalf("missing WEBVTT header: %q", vtt)
	}
	if len(cues) != 2 {
		t.Fatalf("expected 2 cues, got %d: %+v", len(cues), cues)
	}
	if cues[0].StartSec != 1.25 || cues[0].EndSec != 4.5 {
		t.Fatalf("cue[0] timing: %+v", cues[0])
	}
	if cues[0].Text != "Первая строка\n<i>Вторая строка</i>" {
		t.Fatalf("cue[0] text: %q", cues[0].Text)
	}
	if cues[1].StartSec != 62.5 || cues[1].EndSec != 65.05 {
		t.Fatalf("cue[1] timing: %+v", cues[1])
	}
	if !strings.Contains(vtt, "00:00:01.250 --> 00:00:04.500\nПервая строка\n<i>Вторая строка</i>") {
		t.Fatalf("rendered VTT mismatch:\n%s", vtt)
	}
}

func TestASSToWebVTT(t *testing.T) {
	ass := "[Script Info]\n" +
		"Title: Demo\n\n" +
		"[Events]\n" +
		"Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n" +
		"Dialogue: 0,0:00:02.05,0:00:05.90,Default,,0,0,0,,{\\pos(320,50)\\an8}Привет,\\hмир!\\N{\\i1}Курсив{\\i0}\n" +
		"Dialogue: 0,0:00:06.00,0:00:08.00,Signs,,0,0,0,,{\\p1}m 0 0 l 100 0 100 100 0 100{\\p0}\n" +
		"Dialogue: 0,0:00:10.00,0:00:12.50,Default,,0,0,0,,Текст, с запятой, внутри реплики\n"

	vtt, cues := ConvertToVTT("ass", []byte(ass))
	if len(cues) != 2 {
		t.Fatalf("expected 2 non-drawing cues, got %d (%+v)", len(cues), cues)
	}
	if cues[0].StartSec != 2.05 || cues[0].EndSec != 5.9 {
		t.Fatalf("cue[0] timing: %+v", cues[0])
	}
	if cues[0].Text != "Привет, мир!\n<i>Курсив</i>" {
		t.Fatalf("cue[0] text: %q", cues[0].Text)
	}
	if cues[1].Text != "Текст, с запятой, внутри реплики" {
		t.Fatalf("cue[1] text (commas preserved): %q", cues[1].Text)
	}
	if strings.Contains(vtt, "m 0 0 l 100") {
		t.Fatalf("vector drawing leaked into VTT:\n%s", vtt)
	}
}

func TestFilterWindow(t *testing.T) {
	cues := []Cue{
		{StartSec: 10, EndSec: 20, Text: "A"},
		{StartSec: 595, EndSec: 605, Text: "Boundary"},
		{StartSec: 700, EndSec: 710, Text: "Mid"},
		{StartSec: 1800, EndSec: 1805, Text: "Late"},
	}
	win := FilterWindow(cues, 600, 1200)
	if len(win) != 2 || win[0].Text != "Boundary" || win[1].Text != "Mid" {
		t.Fatalf("unexpected window cues: %+v", win)
	}
	empty := FilterWindow(cues, 2000, 2600)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("expected non-nil empty slice, got %#v", empty)
	}
}

func TestDiscoverSidecarsFinalizeAndCacheInvalidation(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(t.TempDir(), "subcache")
	videoPath := filepath.Join(root, "Movie.2026.mkv")
	if err := os.WriteFile(videoPath, []byte("fake-mkv"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Внешний файл в CP1251 без суффикса языка -> эвристика определит "ru".
	cp1251SRT := append([]byte("1\r\n00:00:01,000 --> 00:00:03,000\r\n"),
		[]byte{0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2, '!', '\r', '\n'}...) // "Привет!"
	sidecarAnon := filepath.Join(root, "Movie.2026.srt")
	if err := os.WriteFile(sidecarAnon, cp1251SRT, 0o644); err != nil {
		t.Fatal(err)
	}
	sidecarForced := filepath.Join(root, "Movie.2026.ru.forced.ass")
	assBody := "[Events]\nFormat: Layer, Start, End, Style, Text\nDialogue: 0,0:00:05.00,0:00:07.00,Default,Надпись\n"
	if err := os.WriteFile(sidecarForced, []byte(assBody), 0o644); err != nil {
		t.Fatal(err)
	}
	sidecarEng := filepath.Join(root, "Movie.2026.eng.vtt")
	if err := os.WriteFile(sidecarEng, []byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nHello\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Чужой фильм в том же каталоге — не должен попасть в выдачу.
	if err := os.WriteFile(filepath.Join(root, "Other.ru.srt"), cp1251SRT, 0o644); err != nil {
		t.Fatal(err)
	}

	// Симлинк наружу должен игнорироваться.
	outside := filepath.Join(t.TempDir(), "secret.srt")
	_ = os.WriteFile(outside, cp1251SRT, 0o644)
	_ = os.Symlink(outside, filepath.Join(root, "Movie.2026.de.srt"))

	mgr := NewManager(nil, cacheDir, nil)
	sidecars, err := mgr.DiscoverSidecars(videoPath, func(p string) bool {
		rel, rerr := filepath.Rel(root, p)
		return rerr == nil && !strings.HasPrefix(rel, "..")
	})
	if err != nil {
		t.Fatalf("DiscoverSidecars: %v", err)
	}
	if len(sidecars) != 3 {
		t.Fatalf("expected 3 sidecars (symlink & other movie excluded), got %d: %+v", len(sidecars), sidecars)
	}

	// Добавим встроенную русскую дорожку и проверим приоритет внешней над встроенной (ru vs ru-2).
	all := append(sidecars, Track{
		Lang:        "rus",
		Title:       "Full",
		Format:      "subrip",
		Source:      "embedded",
		Path:        videoPath,
		StreamIndex: 2,
		Default:     true,
	})
	finalized := FinalizeTracks(all, "")
	if len(finalized) != 4 {
		t.Fatalf("expected 4 finalized tracks, got %d", len(finalized))
	}
	var ruDefault Track
	foundRu2 := false
	for _, tr := range finalized {
		if tr.Lang == "ru" {
			ruDefault = tr
		}
		if tr.Lang == "ru-2" && tr.Source == "embedded" {
			foundRu2 = true
		}
	}
	if !ruDefault.Default || ruDefault.Source != "file" {
		t.Fatalf("external ru track must be default and ahead of embedded: %+v", finalized)
	}
	if !foundRu2 {
		t.Fatalf("embedded duplicate ru track should receive code ru-2: %+v", finalized)
	}

	// Материализуем кэш и проверяем инвалидацию при изменении файла.
	ctx := context.Background()
	vttPath1, cues1, err := mgr.ReadCues(ctx, ruDefault)
	if err != nil {
		t.Fatalf("ReadCues #1: %v", err)
	}
	if len(cues1) != 1 || cues1[0].Text != "Привет!" {
		t.Fatalf("unexpected cues #1: %+v", cues1)
	}

	updatedSRT := "1\n00:00:01,000 --> 00:00:04,000\nОбновлённая строка\n"
	if err := os.WriteFile(sidecarAnon, []byte(updatedSRT), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(sidecarAnon, future, future)

	vttPath2, cues2, err := mgr.ReadCues(ctx, ruDefault)
	if err != nil {
		t.Fatalf("ReadCues #2: %v", err)
	}
	if vttPath1 == vttPath2 {
		t.Fatalf("cache hash path did not change after file modification: %s", vttPath1)
	}
	if _, err := os.Stat(vttPath1); !os.IsNotExist(err) {
		t.Fatalf("superseded cached VTT should be removed, stat err=%v", err)
	}
	if len(cues2) != 1 || cues2[0].Text != "Обновлённая строка" {
		t.Fatalf("unexpected cues #2: %+v", cues2)
	}
}

func TestEmbeddedExtractionViaFakeFFmpeg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fake ffmpeg used on unix CI")
	}
	tmp := t.TempDir()
	fakeFFmpeg := filepath.Join(tmp, "fake-ffmpeg.sh")
	script := "#!/bin/sh\n" +
		"for last; do true; done\n" +
		"printf '1\\n00:00:10,000 --> 00:00:12,500\\nИзвлечено из MKV\\n\\n' > \"$last\"\n"
	if err := os.WriteFile(fakeFFmpeg, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(tmp, "config", "orc.config.json")
	cfg.FFmpeg.Path = fakeFFmpeg

	mgr := NewManager(cfg, filepath.Join(tmp, "data", "subtitles"), nil)
	streamURL := "http" + "://127.0.0.1:8090/stream?link=0123456789abcdef0123456789abcdef01234567&index=1&play"
	tr := Track{
		Lang:         "ru",
		Format:       "subrip",
		Source:       "embedded",
		Path:         streamURL,
		StreamIndex:  3,
		SourceHash:   "0123456789abcdef0123456789abcdef01234567",
		FileID:       1,
		FileSize:     1048576,
		InputHeaders: []string{"Authorization: Basic dGVzdDp0ZXN0"},
	}

	vttPath, cues, err := mgr.ReadCues(context.Background(), tr)
	if err != nil {
		t.Fatalf("ReadCues embedded: %v", err)
	}
	if len(cues) != 1 || cues[0].Text != "Извлечено из MKV" {
		t.Fatalf("unexpected extracted cues: %+v", cues)
	}
	if _, err := os.Stat(vttPath); err != nil {
		t.Fatalf("cached vtt missing: %v", err)
	}
}
