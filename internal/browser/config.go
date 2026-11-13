// Package browser управляет фоновым Chrome/Edge по протоколу CDP на 127.0.0.1
// для извлечения адресов потоков онлайн-источников (docs/12 §4, ADR-16, ADR-17).
//
// Экран ПК не транслируется: окно браузера удерживается за пределами рабочего
// стола или в режиме --headless=new, звук страницы заглушен, а на ТВ уходит
// извлечённый медиапоток через существующий Playback Resolver и HLS-прокси.
package browser

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"

	"orc/internal/config"
)

// Типизированные ошибки пакета для маппинга в HTTP-ответы (docs/08 §13).
var (
	ErrBadInput       = errors.New("browser: некорректный запрос")
	ErrNotFound       = errors.New("browser: вкладка не найдена")
	ErrMaxTabsReached = errors.New("browser: достигнут лимит открытых вкладок")
	ErrTabBusy        = errors.New("browser: вкладка занята")
	ErrDRMProtected   = errors.New("сервис защищён DRM, используйте приложение ТВ")
	ErrSourceNotReady = errors.New("browser: поток со страницы ещё не извлечён")
	ErrNoBrowser      = errors.New("browser: Chrome или Edge не найден на ПК (укажите browser.binary в конфиге, см. docs/12 §7)")
	ErrBrowserDown    = errors.New("browser: фоновый браузер недоступен по CDP на 127.0.0.1")
)

// MaxTargetURLLen — защитный потолок длины открываемого URL.
const MaxTargetURLLen = 2048

// ValidateConfig проверяет поля секции browser до запуска процесса.
// Все ошибки оборачивают ErrBadInput (docs/14 P-09).
func ValidateConfig(b config.Browser) error {
	switch b.LaunchMode {
	case "user-session", "headless":
	default:
		return fmt.Errorf("%w: browser.launchMode должен быть user-session или headless", ErrBadInput)
	}
	if b.RemoteDebugPort < 1024 || b.RemoteDebugPort > 65535 {
		return fmt.Errorf("%w: browser.remoteDebugPort должен быть в диапазоне 1024..65535 (только 127.0.0.1)", ErrBadInput)
	}
	if strings.TrimSpace(b.ProfileDir) == "" {
		return fmt.Errorf("%w: browser.profileDir не может быть пустым", ErrBadInput)
	}
	if strings.TrimSpace(b.ExtensionsDir) == "" {
		return fmt.Errorf("%w: browser.extensionsDir не может быть пустым", ErrBadInput)
	}
	if b.WindowW <= 0 || b.WindowH <= 0 {
		return fmt.Errorf("%w: browser.windowW и browser.windowH должны быть положительными", ErrBadInput)
	}
	if len(b.SniffPatterns) == 0 {
		return fmt.Errorf("%w: browser.sniffPatterns не может быть пустым списком", ErrBadInput)
	}
	for _, pat := range b.SniffPatterns {
		if strings.TrimSpace(pat) == "" {
			return fmt.Errorf("%w: browser.sniffPatterns содержит пустую маску", ErrBadInput)
		}
		if _, err := regexp.Compile(pat); err != nil {
			return fmt.Errorf("%w: некорректная маска %q: %v", ErrBadInput, pat, err)
		}
	}
	if b.MaxTabs < 1 || b.MaxTabs > 8 {
		return fmt.Errorf("%w: browser.maxTabs должен быть в диапазоне 1..8", ErrBadInput)
	}
	if b.IdleStopSec < 30 || b.IdleStopSec > 86400 {
		return fmt.Errorf("%w: browser.idleStopSec должен быть в диапазоне 30..86400", ErrBadInput)
	}
	if b.SniffTimeoutSec != 0 && (b.SniffTimeoutSec < 1 || b.SniffTimeoutSec > 120) {
		return fmt.Errorf("%w: browser.sniffTimeoutSec должен быть в диапазоне 1..120", ErrBadInput)
	}
	return nil
}

// ValidateTargetURL проверяет пользовательский URL страницы перед открытием в Chrome.
// Разрешены только http/https с непустым хостом и без управляющих символов.
func ValidateTargetURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%w: не указан url страницы", ErrBadInput)
	}
	if len(s) > MaxTargetURLLen {
		return "", fmt.Errorf("%w: длина url превышает %d символов", ErrBadInput, MaxTargetURLLen)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: url содержит управляющие символы", ErrBadInput)
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("%w: некорректный url: %v", ErrBadInput, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("%w: поддерживаются только схемы http и https", ErrBadInput)
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return "", fmt.Errorf("%w: в url отсутствует имя хоста", ErrBadInput)
	}
	return u.String(), nil
}

// Recipe описывает эвристику извлечения потока для конкретного домена или семейства сайтов.
type Recipe struct {
	ID       string            `json:"id"`
	Domains  []string          `json:"domains"`
	Patterns []string          `json:"patterns,omitempty"`
	PlayJS   string            `json:"playJs,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	DRM      bool              `json:"drm,omitempty"`
}

type recipesFile struct {
	Recipes []Recipe `json:"recipes"`
}

// BuiltinRecipes возвращает базовый набор универсальных рецептов и список известных DRM-витрин.
func BuiltinRecipes() []Recipe {
	return []Recipe{
		{
			ID:      "drm-platforms",
			Domains: []string{"netflix.com", "www.netflix.com", "ivi.ru", "www.ivi.ru", "okko.tv", "drm.example"},
			DRM:     true,
		},
		{
			ID:       "generic-html5",
			Domains:  []string{"*"},
			Patterns: []string{`\.m3u8`, `\.mpd`, `\.mp4(\?|$)`},
			PlayJS:   `(function(){var v=document.querySelector('video');if(v&&v.paused){try{v.muted=true;v.play();}catch(e){}}return true;})()`,
		},
	}
}

// LoadRecipes читает пользовательские рецепты из JSON-файла, если он существует,
// и дополняет их встроенными правилами.
func LoadRecipes(path string) ([]Recipe, error) {
	base := BuiltinRecipes()
	if strings.TrimSpace(path) == "" {
		return base, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return base, nil
	}
	if err != nil {
		return base, err
	}
	var parsed recipesFile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		var list []Recipe
		if lerr := json.Unmarshal(raw, &list); lerr != nil {
			return base, fmt.Errorf("некорректный файл рецептов %s: %w", path, err)
		}
		parsed.Recipes = list
	}
	out := make([]Recipe, 0, len(parsed.Recipes)+len(base))
	out = append(out, parsed.Recipes...)
	out = append(out, base...)
	return out, nil
}

// MatchRecipe находит первый подходящий рецепт для указанного URL страницы.
func MatchRecipe(rawURL string, recipes []Recipe) *Recipe {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	var wildcard *Recipe
	for i := range recipes {
		rc := &recipes[i]
		for _, dom := range rc.Domains {
			d := strings.ToLower(strings.TrimSpace(dom))
			if d == "*" {
				if wildcard == nil {
					wildcard = rc
				}
				continue
			}
			if host == d || strings.HasSuffix(host, "."+d) {
				return rc
			}
		}
	}
	return wildcard
}
