package config

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestGenerateToken — 64 hex-символа, два вызова не совпадают.
func TestGenerateToken(t *testing.T) {
	a, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	b, err := GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken: %v", err)
	}
	if len(a) != 64 {
		t.Errorf("длина %d, ожидалось 64", len(a))
	}
	if strings.Trim(a, "0123456789abcdef") != "" {
		t.Errorf("токен не hex: %q", a)
	}
	if a == b {
		t.Error("два вызова выдали одинаковый токен")
	}
}

// TestTokenAccessIsRaceFree — токен читают обработчики запросов (middleware, HLS,
// метаданные), а меняет ротация из веб-морды: чтение обязано идти под мьютексом.
// Тест значим только под -race (гонка была настоящей: authMW и hls.AuthQuery
// читали поле структуры напрямую).
func TestTokenAccessIsRaceFree(t *testing.T) {
	cfg := Default()
	cfg.Path = filepath.Join(t.TempDir(), "orc.config.json")
	cfg.SetToken("start")

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			tok, err := GenerateToken()
			if err != nil {
				t.Errorf("GenerateToken: %v", err)
				return
			}
			cfg.SetToken(tok)
		}
		close(stop)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if cfg.Token() == "" {
				t.Error("Token() вернул пустую строку: окно «авторизация выключена»")
				return
			}
			_ = cfg.AuthDisabledEffective()
			cfg.Begin()
			err := cfg.SaveLocked(cfg.Path)
			cfg.End()
			if err != nil {
				t.Errorf("SaveLocked: %v", err)
				return
			}
		}
	}()
	wg.Wait()
}
