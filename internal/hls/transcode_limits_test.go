package hls

import (
	"strings"
	"testing"

	"orc/internal/playback"
)

// C14: режим transcode без -maxrate не снижает битрейт — CRF подбирает
// качество, а не скорость. Файл 100 Мбит/с «перекодировался» в те же 100 Мбит/с
// и не влезал в бюджет канала ТВ (63 Мбит/с).
func TestTranscodeAppliesBitrateBudget(t *testing.T) {
	p := newTestProxy(t, "ffmpeg", 2, 12)
	s := &playback.Session{ID: "s_bbbb01", Mode: playback.ModeTranscode, SourceType: "file", MaxBitrateKbps: 63_000}
	args := strings.Join(p.ffmpegArgs(s, LocalSource{Path: "movie.mkv"}, "/cache/s_bbbb01"), " ")
	if !strings.Contains(args, "-maxrate 63000k") {
		t.Errorf("нет -maxrate 63000k — бюджет канала не применяется:\n%s", args)
	}
	if !strings.Contains(args, "-bufsize 126000k") {
		t.Errorf("нет -bufsize (VBV-окно) — пики не сглаживаются:\n%s", args)
	}
}

// Без ограничений (direct-файл ушёл в remux, либо бюджет не задан) лишних
// флагов быть не должно: -maxrate при -c:v copy ломает ffmpeg.
func TestTranscodeWithoutBudgetHasNoRateFlags(t *testing.T) {
	p := newTestProxy(t, "ffmpeg", 2, 12)
	s := &playback.Session{ID: "s_bbbb02", Mode: playback.ModeTranscode, SourceType: "file"}
	args := strings.Join(p.ffmpegArgs(s, LocalSource{Path: "movie.mkv"}, "/cache/s_bbbb02"), " ")
	if strings.Contains(args, "-maxrate") || strings.Contains(args, "-bufsize") {
		t.Errorf("ограничение битрейта просочилось без бюджета:\n%s", args)
	}

	remux := &playback.Session{ID: "s_bbbb03", Mode: playback.ModeRemux, SourceType: "file", MaxBitrateKbps: 63_000}
	args = strings.Join(p.ffmpegArgs(remux, LocalSource{Path: "movie.mkv"}, "/cache/s_bbbb03"), " ")
	if strings.Contains(args, "-maxrate") {
		t.Errorf("при -c:v copy нельзя ставить -maxrate:\n%s", args)
	}
}

// C14: HDR10 на неподтверждённом ТВ раньше уходил в транскод без тонемапа —
// ffmpeg отдавал HDR-поток, и на SDR-панели картинка была блёклой.
func TestTranscodeToneMapsHDRToSDR(t *testing.T) {
	p := newTestProxy(t, "ffmpeg", 2, 12)
	s := &playback.Session{ID: "s_bbbb04", Mode: playback.ModeTranscode, SourceType: "file", HDRToSDR: true}
	args := strings.Join(p.ffmpegArgs(s, LocalSource{Path: "movie.mkv"}, "/cache/s_bbbb04"), " ")
	for _, want := range []string{"zscale=t=linear", "tonemap=tonemap=hable", "zscale=t=bt709"} {
		if !strings.Contains(args, want) {
			t.Errorf("нет %q в цепочке тонемапа:\n%s", want, args)
		}
	}
	plain := &playback.Session{ID: "s_bbbb05", Mode: playback.ModeTranscode, SourceType: "file"}
	args = strings.Join(p.ffmpegArgs(plain, LocalSource{Path: "movie.mkv"}, "/cache/s_bbbb05"), " ")
	if strings.Contains(args, "tonemap") {
		t.Errorf("тонемап применяется к SDR-файлу — лишняя нагрузка на CPU:\n%s", args)
	}
}

// Ограничение разрешения: «До 1080p» из настроек должно реально резать 4K,
// и порядок фильтров важен — тонемап идёт до уменьшения.
func TestTranscodeAppliesMaxHeight(t *testing.T) {
	p := newTestProxy(t, "ffmpeg", 2, 12)
	s := &playback.Session{ID: "s_bbbb06", Mode: playback.ModeTranscode, SourceType: "file", MaxHeight: 1080, HDRToSDR: true}
	args := strings.Join(p.ffmpegArgs(s, LocalSource{Path: "movie.mkv"}, "/cache/s_bbbb06"), " ")
	if !strings.Contains(args, "scale=-2:'min(ih,1080)'") {
		t.Errorf("нет ограничения высоты кадра:\n%s", args)
	}
	vf := transcodeFilters(s)
	// Ищем именно масштаб ("scale=-2"), а не "zscale=t=linear" в тонемапе.
	if strings.Index(vf, "tonemap=tonemap") > strings.Index(vf, "scale=-2") {
		t.Errorf("уменьшение идёт до тонемапа (zscale по прореженной хроме): %s", vf)
	}
}

// При h264Encoder=h264_nvenc аргументы обязаны быть NVENC-совместимыми:
// -crf NVENC не понимает и ffmpeg завершается ошибкой, то есть транскод не
// стартовал вовсе (найдено при разборе C14).
func TestQualityArgsPerEncoder(t *testing.T) {
	cases := []struct {
		encoder string
		want    string
		avoid   string
	}{
		{"libx264", "-crf 20", "-cq"},
		{"h264_nvenc", "-cq 20", "-crf"},
		{"h264_qsv", "-global_quality 20", "-crf"},
	}
	for _, c := range cases {
		p := newTestProxy(t, "ffmpeg", 2, 12)
		p.cfg.FFmpeg.H264Encoder = c.encoder
		s := &playback.Session{ID: "s_cccc01", Mode: playback.ModeTranscode, SourceType: "file"}
		args := strings.Join(p.ffmpegArgs(s, LocalSource{Path: "movie.mkv"}, "/cache/s_cccc01"), " ")
		if !strings.Contains(args, c.want) {
			t.Errorf("%s: нет %q в аргументах:\n%s", c.encoder, c.want, args)
		}
		if strings.Contains(args, c.avoid) {
			t.Errorf("%s: лишний %q — энкодер его не понимает:\n%s", c.encoder, c.avoid, args)
		}
	}
}
