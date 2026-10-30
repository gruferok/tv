package playback

import (
	"context"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/store"
)

// planFor собирает resolver с профилем UE49MU6100 и заданным бюджетом канала
// (по умолчанию 63 Мбит/с: 90 Мбит/с × 70 %) и планирует один файл.
func planFor(t *testing.T, budgetMbps int, src store.MediaSource, mutate func(*config.TVProfile)) Plan {
	t.Helper()
	cfg := config.Default()
	prof := config.DefaultTVProfile(cfg)
	if budgetMbps > 0 {
		prof.Video.MaxBitrateMbps = budgetMbps
	}
	if mutate != nil {
		mutate(&prof)
	}
	r := NewResolver(cfg, prof, nil, nil)
	plan, err := r.PlanFile(context.Background(), src, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile(%+v): %v", src, err)
	}
	return plan
}

// C14: раньше ветка «HEVC в неподдерживаемом контейнере» возвращала remux
// ДО проверок битрейта и HDR. Файл 100 Мбит/с с HDR10 в AVI уезжал в ремукс,
// то есть без перекодирования: ни битрейт, ни HDR не исправлялись, и ТВ
// буферизовал/показывал блёклую картинку. Ограничения должны собираться все,
// а режим — браться самый строгий.
func TestPlanFileHevcAviHdrHighBitrateTranscodes(t *testing.T) {
	src := store.MediaSource{
		ID: "src_hevc_avi", Path: "/media/x.avi", Container: ".avi",
		VCodec: "hevc", ACodec: "ac3", BitrateKbps: 100_000, HDR: "hdr10",
	}
	plan := planFor(t, 10, src, nil)
	if plan.Mode != ModeTranscode {
		t.Fatalf("HEVC/AVI + HDR10 + 100 Мбит/с при бюджете 10: режим %q, ожидался transcode", plan.Mode)
	}
	if !plan.HDRToSDR {
		t.Fatalf("HDR10 на неподтверждённом ТВ: HDRToSDR=false, ffmpeg отдаст HDR без тонемапа")
	}
	if plan.MaxBitrateKbps != 10_000 {
		t.Fatalf("MaxBitrateKbps=%d, ожидалось 10000 (10 Мбит/с)", plan.MaxBitrateKbps)
	}
	for _, want := range []string{"HDR10", "битрейт", "контейнер"} {
		if !strings.Contains(plan.Reason, want) {
			t.Fatalf("причина %q не упоминает %q — потеряно одно из ограничений", plan.Reason, want)
		}
	}
}

// Обратный случай: HEVC в AVI, но в бюджете и без HDR — достаточно ремукса.
// Никакого -maxrate/-vf тут не нужно: видео копируется как есть.
func TestPlanFileHevcAviWithinBudgetRemuxes(t *testing.T) {
	src := store.MediaSource{
		ID: "src_hevc_ok", Path: "/media/y.avi", Container: ".avi",
		VCodec: "hevc", ACodec: "aac", BitrateKbps: 5_000,
	}
	plan := planFor(t, 63, src, nil)
	if plan.Mode != ModeRemux {
		t.Fatalf("HEVC/AVI в бюджете: режим %q, ожидался remux", plan.Mode)
	}
	if plan.MaxBitrateKbps != 0 || plan.HDRToSDR || plan.MaxHeight != 0 {
		t.Fatalf("ремукс не перекодирует: MaxBitrateKbps=%d HDRToSDR=%v, ожидались нули",
			plan.MaxBitrateKbps, plan.HDRToSDR)
	}
}

// Кодек, которого ТВ не знает вовсе (AV1, VP9, MPEG-4), — это не «формат не
// поддерживается», а повод перекодировать в H.264: раньше /play отвечал 4xx.
func TestPlanFileUnsupportedCodecTranscodes(t *testing.T) {
	src := store.MediaSource{
		ID: "src_av1", Path: "/media/z.mkv", Container: ".mkv",
		VCodec: "av1", ACodec: "opus", BitrateKbps: 8_000,
	}
	plan := planFor(t, 63, src, nil)
	if plan.Mode != ModeTranscode {
		t.Fatalf("AV1/MKV: режим %q, ожидался transcode (раньше — ошибка ErrUnsupported)", plan.Mode)
	}
	if plan.MaxBitrateKbps != 63_000 {
		t.Fatalf("MaxBitrateKbps=%d, ожидалось 63000 — транскод обязан держать бюджет", plan.MaxBitrateKbps)
	}
	if plan.MaxHeight != 1080 {
		t.Fatalf("MaxHeight=%d, ожидалось 1080 — 4K на CPU не перекодируется в реальном времени", plan.MaxHeight)
	}
}

// HDR10 подтверждён на железе (тест T-6 сдан) — тонемап не нужен, direct.
func TestPlanFileHdrConfirmedStaysDirect(t *testing.T) {
	src := store.MediaSource{
		ID: "src_hdr_ok", Path: "/media/hdr.mkv", Container: ".mkv",
		VCodec: "hevc", ACodec: "eac3", BitrateKbps: 40_000, HDR: "hdr10",
	}
	plan := planFor(t, 63, src, func(p *config.TVProfile) { p.Video.HDR10 = "true" })
	if plan.Mode != ModeDirect || plan.HDRToSDR {
		t.Fatalf("подтверждённый HDR10: режим %q HDRToSDR=%v, ожидался direct без тонемапа",
			plan.Mode, plan.HDRToSDR)
	}
}

// Граница: ровно бюджет — ещё влезает. Старая проверка делила на 1000 и
// пропускала 63 999 кбит/с как «63 Мбит/с», то есть direct выше бюджета.
func TestPlanFileBitrateBoundary(t *testing.T) {
	base := store.MediaSource{
		ID: "src_bound", Path: "/media/b.mkv", Container: ".mkv",
		VCodec: "h264", ACodec: "aac",
	}
	// 63 000 кбит/с бюджета делятся на 1.15 (запас из docs/06 §5.2) — 54 782 кбит/с.
	at := base
	at.BitrateKbps = 54_782
	if plan := planFor(t, 63, at, nil); plan.Mode != ModeDirect {
		t.Fatalf("54 782 кбит/с при бюджете 63 Мбит/с: режим %q, ожидался direct", plan.Mode)
	}
	over := base
	over.BitrateKbps = 54_783
	if plan := planFor(t, 63, over, nil); plan.Mode != ModeTranscode {
		t.Fatalf("54 783 кбит/с уже не влезает с запасом 15%%: режим %q, ожидался transcode", plan.Mode)
	}
}

// Подъём режима по heartbeat (switch_mode → transcode) обязан навесить те же
// ограничения, что и обычный транскод: раньше lift менял только Mode, и ffmpeg
// запускался без -maxrate — «транскод» без снижения битрейта (C14).
func TestLiftedTranscodeGetsLimits(t *testing.T) {
	cfg := config.Default()
	prof := config.DefaultTVProfile(cfg)
	r := NewResolver(cfg, prof, nil, nil)
	src := store.MediaSource{ID: "src_lift", Path: "/media/l.mkv", Container: ".mkv", VCodec: "h264", ACodec: "aac", BitrateKbps: 12_000}
	r.Lift("f:src_lift", ModeTranscode)
	plan, err := r.PlanFile(context.Background(), src, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile: %v", err)
	}
	if plan.Mode != ModeTranscode {
		t.Fatalf("режим %q, ожидался поднятый transcode", plan.Mode)
	}
	if plan.MaxBitrateKbps != 63_000 {
		t.Fatalf("MaxBitrateKbps=%d у поднятого транскода — ffmpeg не получит -maxrate", plan.MaxBitrateKbps)
	}
	if plan.MaxHeight != 1080 {
		t.Fatalf("MaxHeight=%d у поднятого транскода, ожидалось 1080", plan.MaxHeight)
	}
}

// Контейнер, которого нет в списке ТВ, но с H.264: ремукс перепакует в MKV.
func TestPlanFileH264InUnknownContainerRemuxes(t *testing.T) {
	src := store.MediaSource{
		ID: "src_mpg", Path: "/media/old.mpg", Container: ".mpg",
		VCodec: "h264", ACodec: "mp3", BitrateKbps: 6_000,
	}
	plan := planFor(t, 63, src, nil)
	if plan.Mode != ModeRemux {
		t.Fatalf("H.264/MPG: режим %q, ожидался remux", plan.Mode)
	}
}
