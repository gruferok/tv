package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Дефолты — то, с чем orc поднимется без конфига. Порты канонические
// (8000/8001/8002), kill switch выключен через stop-services, а не через
// параметры маршрутизации Windows — это standing-запрет проекта.
func TestDefaults(t *testing.T) {
	c := Default()
	if c.Version != 1 {
		t.Errorf("Version = %d, ожидалось 1", c.Version)
	}
	if c.HTTP.APIPort != 8000 || c.HTTP.HLSPort != 8001 || c.HTTP.FilesPort != 8002 {
		t.Errorf("порты = %d/%d/%d, ожидалось 8000/8001/8002",
			c.HTTP.APIPort, c.HTTP.HLSPort, c.HTTP.FilesPort)
	}
	if c.Core.KillSwitch.Action != "stop-services" {
		t.Errorf("kill switch = %q — проект не трогает маршрутизацию Windows", c.Core.KillSwitch.Action)
	}
	if !c.Browser.MuteAudio || !c.Browser.Offscreen {
		t.Error("фоновый браузер по умолчанию должен быть без звука и за пределами экранов")
	}
	if err := c.Validate(); err != nil {
		t.Errorf("дефолтный конфиг не проходит Validate: %v", err)
	}
}

func TestTVProfileBudget(t *testing.T) {
	cases := []struct {
		link, percent, want int
	}{
		{100, 70, 70},
		{1000, 70, 700},
		{0, 70, 0},
		{100, 0, 0},
		{-5, 70, 0},
	}
	for _, c := range cases {
		if got := TVProfileBudget(c.link, c.percent); got != c.want {
			t.Errorf("TVProfileBudget(%d, %d) = %d, ожидалось %d", c.link, c.percent, got, c.want)
		}
	}
}

// TestRegenerateTokenLocked — новый токен отличается от старого, виден через
// Token() и не требует записи файла (откат при ошибке записи делает вызывающая).
func TestRegenerateTokenLocked(t *testing.T) {
	c := Default()
	c.Begin()
	first, err := c.EnsureTokenLocked()
	if err != nil || first == "" {
		t.Fatalf("EnsureTokenLocked: %q, %v", first, err)
	}
	second, err := c.RegenerateTokenLocked()
	c.End()
	if err != nil {
		t.Fatalf("RegenerateTokenLocked: %v", err)
	}
	if second == "" || second == first {
		t.Fatalf("токен не перегенерирован: %q -> %q", first, second)
	}
	if got := c.Token(); got != second {
		t.Fatalf("Token() = %q, ожидался %q", got, second)
	}

	off := Default()
	off.Auth.Disabled = true
	off.Begin()
	tok, err := off.RegenerateTokenLocked()
	off.End()
	if err != nil || tok != "" {
		t.Fatalf("при выключенной авторизации ожидался пустой токен: %q, %v", tok, err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, _, err := Load(filepath.Join(t.TempDir(), "no-such.json")); err == nil {
		t.Fatal("Load несуществующего файла должен вернуть ошибку")
	}
}

func TestLoadAppliesDefaultsAndDetectsUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "orc.config.json")
	body := `{"version":1,"tv":{"ip":"192.168.1.60"},"totallyUnknown":{"a":1},"anotherOne":2}`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("запись: %v", err)
	}
	cfg, unknown, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// Частичный конфиг добирает дефолты: иначе orc поднялся бы без портов.
	if cfg.HTTP.APIPort != 8000 {
		t.Errorf("APIPort = %d, ожидалось 8000 из дефолтов", cfg.HTTP.APIPort)
	}
	if cfg.TV.IP != "192.168.1.60" {
		t.Errorf("TV.IP = %q, ожидалось значение из файла", cfg.TV.IP)
	}
	if len(unknown) != 2 {
		t.Fatalf("неизвестные ключи = %v, ожидалось anotherOne и totallyUnknown", unknown)
	}
	// Список отсортирован — иначе предупреждение в морду мелькает между запусками.
	if unknown[0] != "anotherOne" || unknown[1] != "totallyUnknown" {
		t.Errorf("неизвестные ключи не отсортированы: %v", unknown)
	}
}

func TestLoadBrokenJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "broken.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatalf("запись: %v", err)
	}
	if _, _, err := Load(path); err == nil {
		t.Fatal("Load битого JSON должен вернуть ошибку")
	}
}

// Одинаковые порты — тихая поломка: API займёт порт HLS, и ТВ не получит поток.
func TestValidatePortCollision(t *testing.T) {
	c := Default()
	c.HTTP.HLSPort = c.HTTP.APIPort
	if err := c.Validate(); err == nil {
		t.Fatal("Validate должен ругаться на совпадающие порты")
	}
}

func TestNormalizeCodec(t *testing.T) {
	cases := []struct{ in, want string }{
		{"h264", "h264"},
		{"H.264", "h264"},
		{"H 264", "h264"},
		{"HEVC", "hevc"},
		{"h265", "h265"},
		{" ac-3 ", "ac3"},
		{"e-ac3", "eac3"},
		{"", ""},
	}
	for _, c := range cases {
		if got := normalizeCodec(c.in); got != c.want {
			t.Errorf("normalizeCodec(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}
}
