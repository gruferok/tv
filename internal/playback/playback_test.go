package playback

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/store"
	"orc/internal/torrent"
)

func TestExtOf(t *testing.T) {
	cases := []struct{ path, want string }{
		{"D:/movies/Дюна.mkv", "mkv"},
		{"D:/movies/Дюна.MKV", "mkv"},
		{"file.mp4", "mp4"},
		{"archive.tar.gz", "gz"},
		{"noext", ""},
		{".hidden", ""},
		{"dir.d/file", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := extOf(c.path); got != c.want {
			t.Errorf("extOf(%q) = %q, ожидалось %q", c.path, got, c.want)
		}
	}
}

// DecideHeartbeat — автопереключение режима по показаниям клиента. Ошибка здесь
// означает либо бесконечную буферизацию на ТВ, либо ненужный транскод 4K.
func TestDecideHeartbeatDirectWithDrops(t *testing.T) {
	s := &Session{Mode: ModeDirect, Generation: 0}
	d := DecideHeartbeat(s, 5, 3)
	if d.Action != "switch_mode" || d.Mode != ModeRemux {
		t.Fatalf("direct + дропы: %+v, ожидалось переключение на remux", d)
	}
}

// Торрент, который ещё качается, буферизует из-за роя: переключение режима
// куски не ускорит, но уведёт рабочий direct на GST-путь (полевой разбор
// 25.10.2026). Дропы кадров при этом по-прежнему переключают: это декодер.
func TestDecideHeartbeatTorrentBufferingStays(t *testing.T) {
	s := &Session{Mode: ModeDirect, SourceType: "torrent", State: "buffering", Generation: 9}
	if d := DecideHeartbeat(s, 0.5, 0); d.Action != "none" {
		t.Fatalf("торрент + буферизация: %+v, ожидалось none (ждём рой в том же режиме)", d)
	}
	if d := DecideHeartbeat(s, 5, 3); d.Action != "switch_mode" || d.Mode != ModeRemux {
		t.Fatalf("торрент + дропы: %+v, ожидалось переключение на remux", d)
	}
}

func TestDecideHeartbeatRemuxSmallBuffer(t *testing.T) {
	s := &Session{Mode: ModeRemux, Generation: 1}
	d := DecideHeartbeat(s, 0.5, 0)
	if d.Action != "switch_mode" {
		t.Fatalf("remux + малый буфер: %+v, ожидалось переключение режима", d)
	}
}

func TestDecideHeartbeatTranscodeAfterThreeGenerations(t *testing.T) {
	s := &Session{Mode: ModeRemux, Generation: 3}
	d := DecideHeartbeat(s, 0.5, 0)
	if d.Mode != ModeTranscode {
		t.Fatalf("remux + буфер после 3 попыток: %+v, ожидался транскод", d)
	}
}

func TestDecideHeartbeatHealthy(t *testing.T) {
	s := &Session{Mode: ModeDirect, Generation: 0}
	d := DecideHeartbeat(s, 12, 0)
	if d.Action != "none" {
		t.Fatalf("здоровый direct: %+v, ожидалось none", d)
	}
	s2 := &Session{Mode: ModeTranscode, Generation: 1}
	d2 := DecideHeartbeat(s2, 12, 0)
	if d2.Action != "none" {
		t.Fatalf("здоровый transcode: %+v, ожидалось none", d2)
	}
}

func TestRegistrySessionLifecycle(t *testing.T) {
	reg := NewRegistry(nil)
	// New сам выставляет состояние «starting» и обнуляет generation — это его
	// работа, поэтому проверяем только то, что сессия появилась и доступна по id.
	s := reg.New(Session{ID: "s_1", Mode: ModeDirect})
	if s == nil || s.ID != "s_1" {
		t.Fatalf("New вернул %+v", s)
	}
	got, ok := reg.Get("s_1")
	if !ok || got.ID != "s_1" {
		t.Fatalf("Get после New: %+v, %v", got, ok)
	}
	reg.Remove("s_1")
	if _, ok := reg.Get("s_1"); ok {
		t.Fatal("после Remove сессия всё ещё находится")
	}
}

// Остановленная сессия не должна переключать режим: клиент сам закрыл плеер.
func TestDecideHeartbeatStopped(t *testing.T) {
	s := &Session{Mode: ModeDirect, State: "stopped"}
	d := DecideHeartbeat(s, 0.1, 5)
	if d.Action != "stop" {
		t.Fatalf("stopped: %+v, ожидалось stop", d)
	}
}

// StarvingSignal — «неизвестно» не равно «голодает». Клиент на AVPlay присылает
// bufferedSec=0 (он не умеет отдавать объём буфера в секундах), и если считать это
// голоданием, сервер советовал switch_mode на каждом heartbeat, а клиент
// перезапускал поток каждые 10 секунд.
func TestStarvingSignal(t *testing.T) {
	cases := []struct {
		buffered float64
		state    string
		want     bool
	}{
		{0, "playing", false},  // данных нет — не голодание
		{0, "paused", false},   // пауза — не голодание
		{0, "buffering", true}, // AVPlay сам сказал, что буферизует
		{12, "playing", false}, // буфер есть
		{0.5, "playing", true}, // клиент реально измерил «меньше 2 с»
		{2, "playing", false},  // ровно два — уже не голодание
	}
	for _, c := range cases {
		if got := StarvingSignal(c.buffered, c.state); got != c.want {
			t.Errorf("StarvingSignal(%.1f, %q) = %v, ожидалось %v", c.buffered, c.state, got, c.want)
		}
	}
}

// TestDecideHeartbeatUnknownBufferNoSwitch — регрессия «карусели режимов»:
// здоровый direct с неизвестным буфером не должен перестраиваться.
func TestDecideHeartbeatUnknownBufferNoSwitch(t *testing.T) {
	s := &Session{Mode: ModeDirect, State: "playing", Generation: 0}
	if d := DecideHeartbeat(s, 0, 0); d.Action != "none" {
		t.Fatalf("direct с неизвестным буфером: %+v, ожидалось none", d)
	}
	s2 := &Session{Mode: ModeRemux, State: "playing"}
	if d := DecideHeartbeat(s2, 0, 0); d.Action != "none" {
		t.Fatalf("remux с неизвестным буфером: %+v, ожидалось none", d)
	}
}

// Пауза и подготовка — не повод перестраивать поток: его остановил человек.
func TestDecideHeartbeatPausedNoSwitch(t *testing.T) {
	s := &Session{Mode: ModeDirect, State: "paused", Generation: 0}
	if d := DecideHeartbeat(s, 0.1, 0); d.Action != "none" {
		t.Fatalf("пауза: %+v, ожидалось none", d)
	}
	s2 := &Session{Mode: ModeDirect, State: "preparing"}
	if d := DecideHeartbeat(s2, 0.1, 0); d.Action != "none" {
		t.Fatalf("подготовка: %+v, ожидалось none", d)
	}
}

// В transcode расти некуда: дальнейшие switch_mode только рвут просмотр.
func TestDecideHeartbeatTranscodeIsTerminal(t *testing.T) {
	s := &Session{Mode: ModeTranscode, State: "buffering", Generation: 9}
	if d := DecideHeartbeat(s, 0.1, 0); d.Action != "none" {
		t.Fatalf("transcode + голодание: %+v, ожидалось none", d)
	}
}

// TestResolverLift — после switch_mode режим источника не откатывается: иначе
// следующий /play снова выбирал direct и клиент перестраивал поток по кругу.
func TestResolverLift(t *testing.T) {
	r := NewResolver(nil, config.TVProfile{}, nil, nil)
	src := store.MediaSource{ID: "src_1"}
	r.Lift("f:src_1", ModeRemux)

	plan := Plan{Mode: ModeDirect}
	r.applyLift(&plan, src)
	if plan.Mode != ModeRemux {
		t.Fatalf("после Lift: режим %q, ожидался remux", plan.Mode)
	}

	// Понизить уже поднятый режим нельзя.
	plan2 := Plan{Mode: ModeTranscode}
	r.applyLift(&plan2, src)
	if plan2.Mode != ModeTranscode {
		t.Fatalf("transcode не должен понижаться, получено %q", plan2.Mode)
	}

	// Чужой источник не задет.
	plan3 := Plan{Mode: ModeDirect}
	r.applyLift(&plan3, store.MediaSource{ID: "src_2"})
	if plan3.Mode != ModeDirect {
		t.Fatalf("другой источник задет: %q", plan3.Mode)
	}

	// Раздача: ключ учитывает файл внутри торрента.
	r.Lift("t:abc:2", ModeTranscode)
	plan4 := Plan{Mode: ModeDirect}
	r.applyLift(&plan4, store.MediaSource{TorrentHash: "abc", FileIndex: 2})
	if plan4.Mode != ModeTranscode {
		t.Fatalf("торрент-источник: %q, ожидался transcode", plan4.Mode)
	}
}

// Просроченное «поднятие» не применяется: причиной могла быть временная просадка сети.
func TestResolverLiftExpires(t *testing.T) {
	r := NewResolver(nil, config.TVProfile{}, nil, nil)
	r.mu.Lock()
	r.lifts["f:src_9"] = liftEntry{mode: ModeTranscode, until: time.Now().Add(-time.Second)}
	r.mu.Unlock()
	plan := Plan{Mode: ModeDirect}
	r.applyLift(&plan, store.MediaSource{ID: "src_9"})
	if plan.Mode != ModeDirect {
		t.Fatalf("просроченный lift применился: %q", plan.Mode)
	}
}

func TestSourceKey(t *testing.T) {
	cases := []struct {
		s    *Session
		want string
	}{
		{&Session{Hash: "abc", FileID: 2}, "t:abc:2"},
		{&Session{SourceID: "src_1"}, "f:src_1"},
		{&Session{}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		if got := SourceKey(c.s); got != c.want {
			t.Errorf("SourceKey(%+v) = %q, ожидалось %q", c.s, got, c.want)
		}
	}
}

// TestSetProfileAffectsPlan — правка бюджета канала в веб-морде обязана менять
// решения resolver'а сразу, а не после перезапуска orc.
func TestSetProfileAffectsPlan(t *testing.T) {
	cfg := config.Default()
	prof := config.DefaultTVProfile(cfg)
	prof.Video.MaxBitrateMbps = 20
	r := NewResolver(cfg, prof, nil, nil)
	src := store.MediaSource{ID: "src_bitrate", Container: ".mp4", VCodec: "h264", ACodec: "aac", BitrateKbps: 200000}
	plan, err := r.PlanFile(context.Background(), src, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile: %v", err)
	}
	if plan.Mode != ModeTranscode {
		t.Fatalf("битрейт 200 Мбит при бюджете 20 Мбит: режим %q, ожидался transcode", plan.Mode)
	}
	raised := prof
	raised.Video.MaxBitrateMbps = 500
	r.SetProfile(raised)
	plan2, err := r.PlanFile(context.Background(), src, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile после SetProfile: %v", err)
	}
	if plan2.Mode != ModeDirect {
		t.Fatalf("после подъёма бюджета: режим %q, ожидался direct (конфиг применился не сразу)", plan2.Mode)
	}
}

// fakeProbeEngine — для PlanTorrent достаточно перекрыть ProbeFile; остальные
// методы в тестах не вызываются (встроенный интерфейс на случай ошибки).
type fakeProbeEngine struct {
	torrent.Engine
}

func (fakeProbeEngine) ProbeFile(context.Context, string, int) (torrent.FileInfo, error) {
	return torrent.FileInfo{}, torrent.ErrNotReady
}

// TestPlanFileUnknownCodecsDoNotGuessDirect — пустые кодеки не получают
// direct (R9-08/аг.6 №13), неподдержанный кодек идёт транскодом вместо
// 409 (R9-09).
func TestPlanFileUnknownCodecsDoNotGuessDirect(t *testing.T) {
	cfg := config.Default()
	prof := config.DefaultTVProfile(cfg)
	r := NewResolver(cfg, prof, nil, nil)

	unknownProfile := store.MediaSource{ID: "u1", Container: ".mkv"}
	plan, err := r.PlanFile(context.Background(), unknownProfile, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile(пустые кодеки, mkv): %v", err)
	}
	if plan.Mode != ModeRemux {
		t.Errorf("пустые кодеки + контейнер профиля: режим %q, ожидался remux (не direct)", plan.Mode)
	}

	unknownForeign := store.MediaSource{ID: "u2", Container: ".avi"}
	plan, err = r.PlanFile(context.Background(), unknownForeign, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile(пустые кодеки, avi): %v", err)
	}
	if plan.Mode != ModeTranscode {
		t.Errorf("пустые кодеки + чужой контейнер: режим %q, ожидался transcode", plan.Mode)
	}

	unsupported := store.MediaSource{ID: "u3", Container: ".avi", VCodec: "xvid", ACodec: "mp3"}
	plan, err = r.PlanFile(context.Background(), unsupported, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile(xvid/avi) не должен отдавать ошибку: %v", err)
	}
	if plan.Mode != ModeTranscode {
		t.Errorf("xvid/avi: режим %q, ожидался transcode (R9-09: не 409)", plan.Mode)
	}

	unknownAudio := store.MediaSource{ID: "u4", Container: ".mkv", VCodec: "h264"}
	plan, err = r.PlanFile(context.Background(), unknownAudio, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile(h264 + пустой звук): %v", err)
	}
	if plan.Mode != ModeRemux {
		t.Errorf("пустой кодек звука: режим %q, ожидался remux (не direct)", plan.Mode)
	}
}

// TestPlanFileHEVCMuxStillChecksBudgetAndHDR — ремукс-ветка HEVC больше не
// возвращается раньше бюджета и HDR (агент10 №11).
func TestPlanFileHEVCMuxStillChecksBudgetAndHDR(t *testing.T) {
	cfg := config.Default()
	prof := config.DefaultTVProfile(cfg)
	prof.Video.MaxBitrateMbps = 20
	r := NewResolver(cfg, prof, nil, nil)

	// HEVC в неподдерживаемом контейнере (remux) + битрейт 50 Мбит > бюджета 20.
	heavy := store.MediaSource{ID: "h1", Container: ".avi", VCodec: "hevc", ACodec: "aac", BitrateKbps: 50000}
	plan, err := r.PlanFile(context.Background(), heavy, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile(hevc/avi): %v", err)
	}
	if plan.Mode != ModeTranscode {
		t.Errorf("hevc/avi выше бюджета: режим %q, ожидался transcode (агент10 №11)", plan.Mode)
	}

	// HEVC в поддержанном контейнере + HDR10 не подтверждён → транскод в SDR.
	hdr := store.MediaSource{ID: "h2", Container: ".mkv", VCodec: "hevc", ACodec: "aac", HDR: "hdr10"}
	plan, err = r.PlanFile(context.Background(), hdr, 0, Source{})
	if err != nil {
		t.Fatalf("PlanFile(hdr): %v", err)
	}
	if plan.Mode != ModeTranscode {
		t.Errorf("HDR10 без подтверждения: режим %q, ожидался transcode (агент10 №11)", plan.Mode)
	}
}

// TestPlanTorrentExplicitFileIDNotFound — явный fileId=999 отклоняется, а
// не молча заменяется крупнейшим файлом (агент10 №21, R7-14); fileID=0 по-прежнему
// выбирает крупнейший.
func TestPlanTorrentExplicitFileIDNotFound(t *testing.T) {
	cfg := config.Default()
	prof := config.DefaultTVProfile(cfg)
	r := NewResolver(cfg, prof, fakeProbeEngine{}, nil)
	info := torrent.Info{
		Hash: "abc123",
		Files: []torrent.FileInfo{
			{ID: 1, Path: "clip.mkv", Size: 10},
			{ID: 2, Path: "film.mkv", Size: 200},
		},
	}

	if _, err := r.PlanTorrent(context.Background(), info, 999, Source{}); !errors.Is(err, torrent.ErrNotFound) {
		t.Errorf("fileId=999: ошибка %v, ожидался ErrNotFound", err)
	}

	plan, err := r.PlanTorrent(context.Background(), info, 0, Source{})
	if err != nil {
		t.Fatalf("PlanTorrent(fileID=0): %v", err)
	}
	if plan.FileID != 2 {
		t.Errorf("fileID=0: выбран файл %d, ожидался крупнейший (2)", plan.FileID)
	}

	plan, err = r.PlanTorrent(context.Background(), info, 1, Source{})
	if err != nil {
		t.Fatalf("PlanTorrent(fileID=1): %v", err)
	}
	if plan.FileID != 1 {
		t.Errorf("fileID=1: выбран файл %d", plan.FileID)
	}
}

// TestPlanFileQualityAndMinMode — качество «Экономия» ставит потолок 20 Мбит
// (агент10 №29), minMode при ручном перестроении поднимает режим этого же
// планирования (агент10 №15).
func TestPlanFileQualityAndMinMode(t *testing.T) {
	cfg := config.Default()
	prof := config.DefaultTVProfile(cfg)
	prof.Video.MaxBitrateMbps = 63
	r := NewResolver(cfg, prof, nil, nil)
	src := store.MediaSource{ID: "q1", Container: ".mkv", VCodec: "h264", ACodec: "aac", BitrateKbps: 30000}

	plan, err := r.PlanFile(context.Background(), src, 0, Source{Quality: "auto"})
	if err != nil {
		t.Fatalf("PlanFile(auto): %v", err)
	}
	if plan.Mode != ModeDirect {
		t.Errorf("30 Мбит при бюджете 63 (auto): режим %q, ожидался direct", plan.Mode)
	}

	plan, err = r.PlanFile(context.Background(), src, 0, Source{Quality: "save"})
	if err != nil {
		t.Fatalf("PlanFile(save): %v", err)
	}
	if plan.Mode != ModeTranscode {
		t.Errorf("30 Мбит при потолке «Экономия» 20: режим %q, ожидался transcode (агент10 №29)", plan.Mode)
	}

	plan, err = r.PlanFile(context.Background(), src, 0, Source{Quality: "auto", MinMode: "transcode"})
	if err != nil {
		t.Fatalf("PlanFile(minMode): %v", err)
	}
	if plan.Mode != ModeTranscode {
		t.Errorf("minMode=transcode: режим %q, ожидался transcode (агент10 №15)", plan.Mode)
	}
}

// TestRegistryConcurrentSnapshot — Get/чтение против Update: раньше Get и
// Update отдавали указатель после снятия лока — DATA RACE из go test -race
// (агент10 №26, аг.5 №22).
func TestRegistryConcurrentSnapshot(t *testing.T) {
	reg := NewRegistry(nil)
	reg.New(Session{ID: "s_r", Mode: ModeDirect})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if s, ok := reg.Get("s_r"); ok {
					_ = s.PositionSec
					_ = s.State
				}
			}
		}()
	}
	for i := 0; i < 200; i++ {
		reg.Update("s_r", func(s *Session) {
			s.PositionSec = float64(i)
			s.State = "playing"
		})
	}
	close(stop)
	wg.Wait()
}
