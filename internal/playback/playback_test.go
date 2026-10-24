package playback

import "testing"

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
	// New сам выставляет состояние «starting» и генерацию 1 — это его работа,
	// поэтому проверяем только то, что сессия появилась и доступна по id.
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
