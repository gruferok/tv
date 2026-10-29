package playback

import (
	"context"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/store"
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

// TestValidID — идентификатор сессии приходит из URL и попадает в путь на диске,
// поэтому набор допустимых символов должен быть узким (блокер B-1, ревью 29.10.2026).
func TestValidID(t *testing.T) {
	good := []string{"s_0123abcd", "s_ff", "j_1", "sub_9a8b7c6d", "S-1"}
	bad := []string{"", ".", "..", "../..", "s_1/..", `s_1\..`, "s 1", "s_1.ts", "s_1\x00", strings.Repeat("a", 65)}
	for _, id := range good {
		if !ValidID(id) {
			t.Errorf("ValidID(%q) = false, ожидалось true", id)
		}
	}
	for _, id := range bad {
		if ValidID(id) {
			t.Errorf("ValidID(%q) = true, ожидалось false", id)
		}
	}
}

// TestRegistryReturnsSnapshots — Get/New/Update отдают копию, а не живой объект:
// иначе обработчик /play писал StreamURL параллельно с heartbeat, который правил
// те же поля под блокировкой реестра (гонка из находок 6 агентов, ловится -race).
func TestRegistryReturnsSnapshots(t *testing.T) {
	r := NewRegistry(nil)
	s := r.New(Session{SourceType: "file"})
	if s.ID == "" {
		t.Fatal("New не выдал идентификатор")
	}
	s.StreamURL = "подмена"
	if got, ok := r.Get(s.ID); !ok || got.StreamURL == "подмена" {
		t.Fatalf("запись в снимок изменила живую сессию: %+v", got)
	}

	upd, ok := r.Update(s.ID, func(sess *Session) { sess.PositionSec = 42 })
	if !ok {
		t.Fatal("Update по существующей сессии вернул false")
	}
	if upd.PositionSec != 42 {
		t.Errorf("снимок Update: %.0f, ожидалось 42", upd.PositionSec)
	}
	again, _ := r.Get(s.ID)
	if again.PositionSec != 42 {
		t.Errorf("изменение не сохранилось: %.0f", again.PositionSec)
	}
	// Последующие записи в снимок не влияют на реестр.
	again.PositionSec = 7
	if cur, _ := r.Get(s.ID); cur.PositionSec != 42 {
		t.Errorf("снимок Get связан с живой сессией: %.0f", cur.PositionSec)
	}
}
