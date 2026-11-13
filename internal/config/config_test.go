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

func TestSnapshotDeepCopiesAllSlicesAndSaveTVToken(t *testing.T) {
	dir := t.TempDir()
	c := Default()
	c.Path = filepath.Join(dir, "config", "orc.config.json")
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o755); err != nil {
		t.Fatal(err)
	}
	c.Files.Roots = []string{"/movies"}
	c.Files.ExcludeGlobs = []string{"*.part"}
	c.Search.Torznab = []TorznabIndexer{{Name: "idx1", URL: "http://127.0.0.1:9117", APIKey: "k"}}

	snap := c.Snapshot()
	snap.DNS.AllowCIDR[0] = "10.0.0.0/8"
	snap.DNS.Upstreams[0] = "9.9.9.9"
	snap.DNS.Blocklist[0] = "mutated"
	snap.Files.Roots[0] = "/other"
	snap.Files.ExcludeGlobs[0] = "*.tmp"
	snap.Files.Extensions[0] = ".webm"
	snap.Search.Torznab[0].Name = "mutated"
	snap.Browser.SniffPatterns[0] = "mutated"

	orig := c.Snapshot()
	if orig.DNS.AllowCIDR[0] == "10.0.0.0/8" || orig.DNS.Upstreams[0] == "9.9.9.9" || orig.DNS.Blocklist[0] == "mutated" {
		t.Fatal("Snapshot разделил слайсы DNS с оригиналом")
	}
	if orig.Files.Roots[0] != "/movies" || orig.Files.ExcludeGlobs[0] != "*.part" || orig.Files.Extensions[0] == ".webm" {
		t.Fatal("Snapshot разделил слайсы Files с оригиналом")
	}
	if orig.Search.Torznab[0].Name != "idx1" || orig.Browser.SniffPatterns[0] == "mutated" {
		t.Fatal("Snapshot разделил слайсы Search/Browser с оригиналом")
	}

	if err := c.SaveTVToken("paired-secret"); err != nil {
		t.Fatalf("SaveTVToken: %v", err)
	}
	if got := c.Snapshot().TV.Token; got != "paired-secret" {
		t.Fatalf("TV.Token в памяти = %q, ожидалось paired-secret", got)
	}
	loaded, _, err := Load(c.Path)
	if err != nil {
		t.Fatalf("Load после SaveTVToken: %v", err)
	}
	if loaded.TV.Token != "paired-secret" {
		t.Fatalf("TV.Token на диске = %q, ожидалось paired-secret", loaded.TV.Token)
	}
}

func TestBuildTVProfileOverridesAndValidation(t *testing.T) {
	cfg := Default()
	base := BuildTVProfile(cfg)
	if !base.Video.H264 || !base.Video.HEVC || base.Video.HDR10 != "unknown" || base.Video.MaxBitrateMbps != 63 {
		t.Fatalf("базовый профиль без оверрайдов не совпал с ожидаемым: %+v", base.Video)
	}

	cfg.TV.HDR10 = "supported"
	cfg.TV.DisableHEVC = true
	cfg.TV.MaxBitrateOverrideMbps = 45
	if err := cfg.Validate(); err != nil {
		t.Fatalf("валидные оверрайды TV отклонены: %v", err)
	}
	over := BuildTVProfile(cfg)
	if over.Video.HDR10 != "true" || over.Video.HEVC || !over.Video.H264 || over.Video.MaxBitrateMbps == 63 {
		t.Fatalf("оверрайды BuildTVProfile применены неверно: %+v", over.Video)
	}
	if over.Video.MaxBitrateMbps != 45 {
		t.Fatalf("ожидался оверрайд бюджета 45 Мбит/с, получено %d", over.Video.MaxBitrateMbps)
	}

	cfg.TV.HDR10 = "unsupported"
	cfg.TV.DisableH264 = true
	over2 := BuildTVProfile(cfg)
	if over2.Video.HDR10 != "false" || over2.Video.H264 {
		t.Fatalf("unsupported/DisableH264 применены неверно: %+v", over2.Video)
	}

	bad := Default()
	bad.TV.HDR10 = "maybe"
	if err := bad.Validate(); err == nil {
		t.Fatal("недопустимый tv.hdr10 должен отвергаться Validate()")
	}
}

func TestValidateDeliveryAndKillSwitch(t *testing.T) {
	cfg := Default()
	if cfg.Delivery.Mode != "direct" || cfg.DNS.Enabled {
		t.Fatalf("дефолты delivery/dns не совпали: delivery=%+v dns.enabled=%v", cfg.Delivery, cfg.DNS.Enabled)
	}

	cfg.Delivery.Mode = "pc-proxy"
	cfg.Delivery.ProxyAddr = "127.0.0.1:2080"
	cfg.Core.KillSwitch.Action = "block-all"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("валидные pc-proxy + block-all отклонены: %v", err)
	}

	forbid := Default()
	forbid.Core.KillSwitch.Action = "disable-forwarding"
	if err := forbid.Validate(); err == nil {
		t.Fatal("disable-forwarding обязан отвергаться Validate() по политике docs/13")
	}

	badMode := Default()
	badMode.Delivery.Mode = "gateway-nat"
	if err := badMode.Validate(); err == nil {
		t.Fatal("недопустимый delivery.mode должен отвергаться Validate()")
	}

	badProxy := Default()
	badProxy.Delivery.Mode = "pc-proxy"
	badProxy.Delivery.ProxyAddr = "not-a-host-port"
	if err := badProxy.Validate(); err == nil {
		t.Fatal("некорректный delivery.proxyAddr должен отвергаться Validate()")
	}
}

func TestValidateBrowserSection(t *testing.T) {
	okCfg := Default()
	okCfg.Browser.RemoteDebugPort = 9333
	okCfg.Browser.LaunchMode = "headless"
	okCfg.Browser.MaxTabs = 8
	okCfg.Browser.IdleStopSec = 30
	if err := okCfg.Validate(); err != nil {
		t.Fatalf("допустимый конфиг браузера отклонён: %v", err)
	}

	badPort := Default()
	badPort.Browser.RemoteDebugPort = 80
	if err := badPort.Validate(); err == nil {
		t.Fatal("порт < 1024 должен отвергаться Validate()")
	}

	badTabs := Default()
	badTabs.Browser.MaxTabs = 9
	if err := badTabs.Validate(); err == nil {
		t.Fatal("maxTabs > 8 должен отвергаться Validate()")
	}

	badIdle := Default()
	badIdle.Browser.IdleStopSec = 10
	if err := badIdle.Validate(); err == nil {
		t.Fatal("idleStopSec < 30 должен отвергаться Validate()")
	}

	badPat := Default()
	badPat.Browser.SniffPatterns = []string{"[unclosed"}
	if err := badPat.Validate(); err == nil {
		t.Fatal("битое регулярное выражение в sniffPatterns должно отвергаться Validate()")
	}
}
