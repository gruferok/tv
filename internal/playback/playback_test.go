package playback

import (
	"context"
	"errors"
	"strings"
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

// ValidSessionID защищает filepath.Join(cacheDir, session) + os.RemoveAll:
// идентификатор приходит из URL, поэтому подходить должен только формат,
// который генерирует Registry.New (s_ + hex).
func TestValidSessionID(t *testing.T) {
	cases := []struct {
		id   string
		want bool
	}{
		{"s_7f3a", true},
		{"s_9", true},
		{"s_" + strings.Repeat("a", 32), true},
		{"", false},
		{"s_", false},
		{"..", false},
		{"s_..", false},
		{"../../data", false},
		{"s_7f3a/../..", false},
		{"s_7F3A", false},
		{"x_7f3a", false},
		{"s_" + strings.Repeat("a", 63), false},
	}
	for _, c := range cases {
		if got := ValidSessionID(c.id); got != c.want {
			t.Errorf("ValidSessionID(%q) = %v, ожидалось %v", c.id, got, c.want)
		}
	}
}

// TestRegistryGetRace — регресс гонки C24. Get отдаёт снимок, поэтому читатель
// (heartbeat/статус ТВ) не пересекается с писателем (Update из /progress).
// На версии с указателем этот тест краснеет под -race: DATA RACE в Registry.Update.
func TestRegistryGetRace(t *testing.T) {
	reg := NewRegistry(nil)
	s := reg.New(Session{ID: "s_1a2b3c4d"})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			reg.Update(s.ID, func(x *Session) { x.PositionSec = float64(i) })
		}
	}()
	go func() {
		defer wg.Done()
		var sink float64
		for i := 0; i < 2000; i++ {
			if got, ok := reg.Get(s.ID); ok {
				sink += got.PositionSec
			}
		}
		_ = sink
	}()
	wg.Wait()
}

// TestRegistryUpdateReturnsSnapshot — регресс гонки C24 (вторая половина).
// Update возвращал живую запись: обработчик heartbeat читал её поля после снятия
// блокировки, пока следующий /progress писал их же. На версии с указателем тест
// краснеет под -race (DATA RACE в Registry.Update против чтения got.PositionSec).
func TestRegistryUpdateReturnsSnapshot(t *testing.T) {
	reg := NewRegistry(nil)
	s := reg.New(Session{ID: "s_2b3c4d5e"})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			reg.Update(s.ID, func(x *Session) { x.PositionSec = float64(i) })
		}
	}()
	go func() {
		defer wg.Done()
		var sink float64
		for i := 0; i < 2000; i++ {
			if got, ok := reg.Update(s.ID, func(x *Session) { x.BufferedSec = float64(i) }); ok {
				sink += got.PositionSec + got.BufferedSec
			}
		}
		_ = sink
	}()
	wg.Wait()
}

// TestRegistryNewReturnsSnapshot — третья половина той же гонки: New отдавал тот же
// указатель, что лежал в карте, и handlePlay писал в него StreamURL/State без блокировки,
// пока Registry.List/Get читали сессию (GET /api/v1/bundle, диагностика).
func TestRegistryNewReturnsSnapshot(t *testing.T) {
	reg := NewRegistry(nil)
	s := reg.New(Session{ID: "s_3c4d5e6f"})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 2000; i++ {
			reg.Update(s.ID, func(x *Session) { x.StreamURL = "u" })
			s.StreamURL = "не должно влиять на реестр"
		}
	}()
	go func() {
		defer wg.Done()
		var sink int
		for i := 0; i < 2000; i++ {
			for _, item := range reg.List() {
				sink += len(item.StreamURL)
			}
		}
		_ = sink
	}()
	wg.Wait()
	// Контракт: снимок не связан с реестром.
	got, ok := reg.Get(s.ID)
	if !ok || got.StreamURL == "не должно влиять на реестр" {
		t.Fatalf("New вернул не снимок: %+v", got)
	}
}

func TestRegistryReapExpiredPreservesPositionAndDrain(t *testing.T) {
	reg := NewRegistry(nil)
	sOld := reg.New(Session{ID: "s_1111aaaa", PositionSec: 742.5, Dropped: 9})
	sLive := reg.New(Session{ID: "s_2222bbbb", PositionSec: 120.0, Dropped: 1})

	// Состариваем только первую сессию.
	reg.mu.Lock()
	reg.sessions[sOld.ID].LastSeen = time.Now().UTC().Add(-2 * time.Minute)
	reg.mu.Unlock()

	expired := reg.ReapExpired(30 * time.Second)
	if len(expired) != 1 || expired[0].ID != sOld.ID || expired[0].PositionSec != 742.5 || expired[0].Dropped != 9 {
		t.Fatalf("ReapExpired вернул %+v, ожидалась %s с pos=742.5 dropped=9", expired, sOld.ID)
	}
	if _, ok := reg.Get(sOld.ID); ok {
		t.Fatal("вычищенная сессия осталась в реестре")
	}

	drained := reg.Drain()
	if len(drained) != 1 || drained[0].ID != sLive.ID || drained[0].PositionSec != 120.0 {
		t.Fatalf("Drain вернул %+v, ожидалась живая сессия %s", drained, sLive.ID)
	}
	if len(reg.List()) != 0 {
		t.Fatal("после Drain реестр должен быть пуст")
	}
}

func newTestResolver() *Resolver {
	cfg := config.Default()
	return NewResolver(cfg, config.DefaultTVProfile(cfg), nil, nil)
}

func TestQualityPresets(t *testing.T) {
	r := newTestResolver()
	src4K := store.MediaSource{
		ID: "f_4k", Container: "mkv", VCodec: "hevc", ACodec: "aac",
		Width: 3840, Height: 2160, BitrateKbps: 30_000,
	}
	for _, q := range []string{"", QualityAuto, QualityUp4K} {
		plan, err := r.PlanFile(context.Background(), src4K, 100, Source{Quality: q})
		if err != nil {
			t.Fatalf("quality=%q: %v", q, err)
		}
		if plan.Mode != ModeDirect {
			t.Fatalf("quality=%q для 4K 30 Мбит ожидался direct, получен %s (%s)", q, plan.Mode, plan.Reason)
		}
	}
	plan1080, err := r.PlanFile(context.Background(), src4K, 100, Source{Quality: QualityUp1080})
	if err != nil {
		t.Fatalf("quality=up1080: %v", err)
	}
	if plan1080.Mode != ModeTranscode || plan1080.MaxHeight != 1080 {
		t.Fatalf("quality=up1080 для 4K должен давать transcode <=1080p, получено %+v", plan1080)
	}
	planSave4K, err := r.PlanFile(context.Background(), src4K, 100, Source{Quality: QualitySave})
	if err != nil {
		t.Fatalf("quality=save 4K: %v", err)
	}
	if planSave4K.Mode != ModeTranscode || planSave4K.MaxBitrateKbps != 20_000 || planSave4K.MaxHeight != 1080 {
		t.Fatalf("quality=save для 4K должен давать transcode 20 Мбит/1080p, получено %+v", planSave4K)
	}

	src1080Low := store.MediaSource{
		ID: "f_1080_low", Container: "mp4", VCodec: "h264", ACodec: "aac",
		Width: 1920, Height: 1080, BitrateKbps: 12_000,
	}
	planSaveLow, err := r.PlanFile(context.Background(), src1080Low, 100, Source{Quality: QualitySave})
	if err != nil {
		t.Fatalf("quality=save 12M: %v", err)
	}
	if planSaveLow.Mode != ModeDirect {
		t.Fatalf("1080p 12 Мбит при save должен идти direct, получено %s (%s)", planSaveLow.Mode, planSaveLow.Reason)
	}

	src1080High := src1080Low
	src1080High.ID = "f_1080_high"
	src1080High.BitrateKbps = 25_000
	planSaveHigh, err := r.PlanFile(context.Background(), src1080High, 100, Source{Quality: QualitySave})
	if err != nil {
		t.Fatalf("quality=save 25M: %v", err)
	}
	if planSaveHigh.Mode != ModeTranscode || planSaveHigh.MaxBitrateKbps != 20_000 {
		t.Fatalf("1080p 25 Мбит при save должен идти transcode 20 Мбит, получено %+v", planSaveHigh)
	}
}

func TestPlanTorrentExplicitFileIDNotFoundAndZeroAutoPick(t *testing.T) {
	r := newTestResolver()
	info := torrent.Info{
		Hash: "deadbeef",
		Files: []torrent.FileInfo{
			{ID: 1, Path: "Extras/archive.iso", Size: 9_000_000_000},
			{ID: 2, Path: "Movie.1080p.mp4", Size: 4_000_000_000, VCodec: "h264", ACodec: "aac", Width: 1920, Height: 1080, BitrateKbps: 8000},
		},
	}
	if _, err := r.PlanTorrent(context.Background(), info, 99, Source{}); !errors.Is(err, ErrFileNotFound) {
		t.Fatalf("явный несуществующий fileId=99 должен возвращать ErrFileNotFound, получено %v", err)
	}
	plan, err := r.PlanTorrent(context.Background(), info, 0, Source{})
	if err != nil {
		t.Fatalf("fileId=0: %v", err)
	}
	if plan.FileID != 2 {
		t.Fatalf("fileId=0 должен выбирать крупнейший видеофайл (id=2, а не .iso id=1), получено fileId=%d", plan.FileID)
	}
}
