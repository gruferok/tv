package net

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
)

func mockProber() *Prober {
	return &Prober{
		TCPProbe: func(_ context.Context, addr string, _ time.Duration) (time.Duration, error) {
			if strings.Contains(addr, "dead") {
				return 5 * time.Millisecond, errors.New("connection refused")
			}
			return 2 * time.Millisecond, nil
		},
		DNSLookup: func(_ context.Context, _, host string, _ time.Duration) ([]string, time.Duration, error) {
			if host == "orc.local" {
				return []string{"127.0.0.1"}, time.Millisecond, nil
			}
			if host == "example.org" {
				return []string{"93.184.216.34"}, 3 * time.Millisecond, nil
			}
			return nil, time.Millisecond, errors.New("nxdomain")
		},
		HTTPProbe: func(_ context.Context, rawURL string, _ time.Duration) (int, string, time.Duration, error) {
			if strings.Contains(rawURL, "fail") {
				return 502, "", 4 * time.Millisecond, nil
			}
			return 200, "ok", 4 * time.Millisecond, nil
		},
		ReadInterfaceForwarding: func() (string, string) {
			return "disabled", "eth0"
		},
		ListLANInterfaces: func() ([]LANInterface, error) {
			return []LANInterface{
				{Name: "eth0", IP: "192.168.1.60", CIDR: "192.168.1.0/24"},
			}, nil
		},
	}
}

func TestKillSwitchLifecycleAndCallbacks(t *testing.T) {
	var trippedAction, trippedReason string
	resetCount := 0
	ks := NewKillSwitch(true, ActionStopServices)
	ks.SetCallbacks(func(action, reason string) {
		trippedAction = action
		trippedReason = reason
	}, func() {
		resetCount++
	})

	if ks.IsTripped() {
		t.Fatal("новый kill-switch не должен быть в состоянии tripped")
	}
	if !ks.Trip("падение дочернего процесса") {
		t.Fatal("первый Trip должен вернуть true")
	}
	if ks.Trip("повторная причина") {
		t.Fatal("повторный Trip при уже взведённом состоянии должен вернуть false")
	}
	snap := ks.Snapshot()
	if snap.State != KillSwitchTripped || snap.Action != ActionStopServices || snap.TrippedAt == "" {
		t.Fatalf("неожиданный снимок tripped: %+v", snap)
	}
	if trippedAction != ActionStopServices || trippedReason != "падение дочернего процесса" {
		t.Fatalf("колбэк onTrip получил %q / %q", trippedAction, trippedReason)
	}

	if !ks.Reset() || ks.IsTripped() || resetCount != 1 {
		t.Fatalf("Reset отработал некорректно: tripped=%v resetCount=%d", ks.IsTripped(), resetCount)
	}
}

func TestStatusWhoAmIAndCheckWithMockProber(t *testing.T) {
	cfg := config.Default()
	cfg.TV.IP = "192.168.1.60"
	cfg.Delivery.Mode = "pc-proxy"
	cfg.Delivery.ProxyAddr = "127.0.0.1:2080"

	mgr := NewManager(cfg, nil, nil, mockProber())
	st := mgr.Status(context.Background(), "ok")
	if st.Mode != "pc-proxy" || st.Core != "ok" || st.Forwarding.State != "disabled" {
		t.Fatalf("Status вернул неожиданные поля: mode=%q core=%q fwd=%+v", st.Mode, st.Core, st.Forwarding)
	}
	if st.Delivery.Reachable == nil || !*st.Delivery.Reachable || !strings.Contains(st.Delivery.Hint, "docs/13") {
		t.Fatalf("DeliveryStatus заполнен некорректно: %+v", st.Delivery)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/net/whoami", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("Authorization", "Bearer super-secret-token")
	req.Header.Set("User-Agent", "ORC-Test/1.0")
	who := mgr.WhoAmI(req)
	if who.Role != "pc" || who.Headers["Authorization"] != "***" || who.Headers["User-Agent"] != "ORC-Test/1.0" {
		t.Fatalf("WhoAmI не замаскировал заголовки или неверно определил роль: %+v", who)
	}

	chk, err := mgr.Check(context.Background(), "https://example.org/manifest.m3u8")
	if err != nil {
		t.Fatalf("Check вернул ошибку: %v", err)
	}
	if !chk.OK || chk.Route != "pc-proxy" {
		t.Fatalf("Check для внешней цели в pc-proxy: %+v", chk)
	}

	// Сработавший kill-switch блокирует внешние цели, но оставляет LAN прямым.
	mgr.KillSwitch().Trip("авария прокси")
	blocked, err := mgr.Check(context.Background(), "example.org")
	if err != nil {
		t.Fatalf("Check(example.org): %v", err)
	}
	if blocked.OK || blocked.Route != "block" || blocked.MatchedRule != "kill-switch" {
		t.Fatalf("внешняя цель при tripped kill-switch должна блокироваться: %+v", blocked)
	}
	lanOK, err := mgr.Check(context.Background(), "orc.local")
	if err != nil || !lanOK.OK || lanOK.Route != "direct" {
		t.Fatalf("локальное имя orc.local обязано оставаться доступным напрямую: err=%v resp=%+v", err, lanOK)
	}

	if _, err := mgr.Check(context.Background(), "bad target with spaces"); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("ожидалась ошибка ErrInvalidTarget, получено: %v", err)
	}
}

func TestRulesValidationLANInvariantAndBackupRollback(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "config", "orc.config.json")
	if err := os.MkdirAll(filepath.Dir(cfg.Path), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(cfg, nil, nil, mockProber())

	// 1. Удаление lan-direct отклоняется.
	missingLAN := DefaultRulesSet()
	missingLAN.Rules = missingLAN.Rules[1:]
	if _, err := mgr.SaveRules(missingLAN); !errors.Is(err, ErrRulesValidation) {
		t.Fatalf("удаление lan-direct должно отклоняться ErrRulesValidation, получено: %v", err)
	}

	// 2. Выключение lan-direct отклоняется.
	disabledLAN := DefaultRulesSet()
	disabledLAN.Rules[0].Enabled = false
	if _, err := mgr.SaveRules(disabledLAN); !errors.Is(err, ErrRulesValidation) {
		t.Fatalf("выключение lan-direct должно отклоняться ErrRulesValidation, получено: %v", err)
	}

	// 3. Размещение proxy/block выше lan-direct отклоняется.
	reordered := DefaultRulesSet()
	reordered.Rules = []Rule{
		{
			ID:      "proxy-first",
			Enabled: true,
			Group:   "streaming",
			Match:   RuleMatch{Type: "process_name", Value: "chrome.exe"},
		},
		reordered.Rules[0],
	}
	if _, err := mgr.SaveRules(reordered); !errors.Is(err, ErrRulesValidation) {
		t.Fatalf("lan-direct ниже proxy должен отклоняться ErrRulesValidation, получено: %v", err)
	}

	// 4. Валидное сохранение + резервная копия .bak + автооткат при порче rules.json.
	valid := DefaultRulesSet()
	valid.Rules = append(valid.Rules, Rule{
		ID:      "stream-example",
		Enabled: true,
		Group:   "streaming",
		Match:   RuleMatch{Type: "domain_suffix", Value: "video.example"},
	})
	res, err := mgr.SaveRules(valid)
	if err != nil || !res.Applied || res.Export == nil || !strings.Contains(res.Export.SingBox, "video.example") {
		t.Fatalf("первое сохранение правил не удалось: err=%v res=%+v", err, res)
	}

	valid2 := valid
	valid2.Defaults.Unknown = "proxy"
	if _, err := mgr.SaveRules(valid2); err != nil {
		t.Fatalf("второе сохранение правил (создание .bak): %v", err)
	}
	rulesPath := cfg.RulesPath()
	if _, err := os.Stat(rulesPath + ".bak"); err != nil {
		t.Fatalf("ожидался резервный файл .bak: %v", err)
	}

	// Портим основной файл и проверяем автоматическое восстановление из .bak.
	if err := os.WriteFile(rulesPath, []byte("{corrupted json"), 0o644); err != nil {
		t.Fatal(err)
	}
	restored, err := mgr.GetRules()
	if err != nil {
		t.Fatalf("GetRules после порчи основного файла: %v", err)
	}
	if len(restored.Rules) < 4 {
		t.Fatalf("правила не восстановились из резервной копии: %+v", restored)
	}

	// 5. Все встроенные пресеты валидны.
	presets := mgr.Presets()
	if len(presets.Presets) < 3 {
		t.Fatalf("ожидалось минимум 3 пресета, получено %d", len(presets.Presets))
	}
	for _, p := range presets.Presets {
		cp := p.RulesSet
		if _, err := ValidateRulesSet(&cp); err != nil {
			t.Fatalf("встроенный пресет %s не прошёл валидацию: %v", p.ID, err)
		}
	}
}

