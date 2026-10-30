package api

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"orc/internal/config"
)

// Ротация токена не должна:
//   - оставлять сервер с новым токеном в памяти, если запись конфига не удалась;
//   - открывать API на время генерации (пустой токен = «авторизация выключена»).
//
// На исходном коде при ошибке SaveLocked в памяти оставался новый токен, а клиент
// получал 500 и продолжал со старым (ревью 2026-10-29, C04).
func TestRotateTokenRollsBackOnSaveError(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Auth.Token = "old-token"
	// Каталог не существует: saveLocked упадёт на os.WriteFile.
	cfg.Path = filepath.Join(dir, "missing", "orc.config.json")
	srv := New(&Deps{Cfg: cfg})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token/rotate", nil)
	rec := httptest.NewRecorder()
	srv.handleRotateToken(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("код %d, ожидался 500", rec.Code)
	}
	if got := cfg.Token(); got != "old-token" {
		t.Fatalf("после неудачной записи токен = %q, ожидался старый", got)
	}
	// Старый токен обязан продолжать работать, иначе ТВ получит 401 без причины.
	auth := srv.authMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	check := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	check.RemoteAddr = "192.168.1.10:5000"
	check.Header.Set("Authorization", "Bearer old-token")
	rec2 := httptest.NewRecorder()
	auth.ServeHTTP(rec2, check)
	if rec2.Code != http.StatusOK {
		t.Fatalf("старый токен перестал работать: код %d", rec2.Code)
	}
}

func TestRotateTokenSucceedsAndPersists(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Auth.Token = "old-token"
	cfg.Path = filepath.Join(dir, "orc.config.json")
	if err := cfg.Save(cfg.Path); err != nil {
		t.Fatal(err)
	}
	srv := New(&Deps{Cfg: cfg})

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token/rotate", nil)
	rec := httptest.NewRecorder()
	srv.handleRotateToken(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d, ожидался 200 (%s)", rec.Code, rec.Body.String())
	}
	token := cfg.Token()
	if token == "" || token == "old-token" {
		t.Fatalf("токен не сменился: %q", token)
	}
	reloaded, _, err := config.Load(cfg.Path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Token() != token {
		t.Fatalf("на диске %q, в памяти %q", reloaded.Token(), token)
	}
}

// Пустой токен при auth.disabled=false — «не настроено», а не «пускать всех».
func TestEmptyTokenFailsClosed(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Token = ""
	cfg.Auth.Disabled = false
	srv := New(&Deps{Cfg: cfg})
	auth := srv.authMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.RemoteAddr = "192.168.1.10:5000"
	rec := httptest.NewRecorder()
	auth.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("без токена при включённой авторизации код %d, ожидался 401", rec.Code)
	}
	if !cfg.AuthRequired() {
		t.Fatal("AuthRequired() = false при включённой авторизации и пустом токене")
	}
}

// Гонка ротации и проверки токена: под -race не должно быть ни data race,
// ни прохода запроса без валидного токена.
func TestRotateTokenConcurrentAuth(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Auth.Token = "start-token"
	cfg.Path = filepath.Join(dir, "orc.config.json")
	if err := cfg.Save(cfg.Path); err != nil {
		t.Fatal(err)
	}
	srv := New(&Deps{Cfg: cfg})
	auth := srv.authMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	var wg sync.WaitGroup
	stop := make(chan struct{})
	// Читатели: запрос без токена не должен проходить ни в какой момент.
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
				req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
				req.RemoteAddr = "192.168.1.10:5000"
				rec := httptest.NewRecorder()
				auth.ServeHTTP(rec, req)
				if rec.Code != http.StatusUnauthorized {
					t.Errorf("запрос без токена прошёл во время ротации: код %d", rec.Code)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(stop)
		for i := 0; i < 20; i++ {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/token/rotate", nil)
			rec := httptest.NewRecorder()
			srv.handleRotateToken(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("ротация вернула %d", rec.Code)
				return
			}
		}
	}()
	wg.Wait()
}
