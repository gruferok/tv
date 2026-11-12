package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"orc/internal/config"
	"orc/internal/log"
)

func TestHandleLogsFiltersLevelBeforeTail(t *testing.T) {
	logger, err := log.New(log.Options{Level: "debug", Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("создать логгер: %v", err)
	}
	defer func() {
		if err := logger.Close(); err != nil {
			t.Errorf("закрыть логгер: %v", err)
		}
	}()

	// Ошибки редкие: последние пять записей в кольце — info, но в полном
	// кольце есть десять error. Фильтрация после Recent(5) ошибочно даст 0.
	for i := 0; i < 500; i++ {
		if i%50 == 0 {
			logger.Error(fmt.Sprintf("error-%03d", i))
		} else {
			logger.Info(fmt.Sprintf("info-%03d", i))
		}
	}

	srv := New(&Deps{Log: logger})
	request := func(query string) []LogEntryDTO {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/logs?"+query, nil)
		rec := httptest.NewRecorder()
		srv.handleLogs(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/logs?%s: status=%d body=%s", query, rec.Code, rec.Body.String())
		}
		var got struct {
			Entries []LogEntryDTO `json:"entries"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v; body=%s", err, rec.Body.String())
		}
		return got.Entries
	}

	filtered := request("tail=5&level=error")
	if len(filtered) != 5 {
		t.Fatalf("tail=5&level=error вернул %d записей, ожидалось 5", len(filtered))
	}
	for i, want := range []string{"error-250", "error-300", "error-350", "error-400", "error-450"} {
		if !strings.EqualFold(filtered[i].Level, "ERROR") || filtered[i].Msg != want {
			t.Errorf("filtered[%d]=(%q,%q), ожидалось (ERROR,%q)", i, filtered[i].Level, filtered[i].Msg, want)
		}
	}

	// Без level сохраняется прежняя семантика: последние tail записей любого уровня.
	plain := request("tail=5")
	if len(plain) != 5 {
		t.Fatalf("tail=5 вернул %d записей, ожидалось 5", len(plain))
	}
	for i, want := range []string{"info-495", "info-496", "info-497", "info-498", "info-499"} {
		if plain[i].Msg != want {
			t.Errorf("plain[%d].Msg=%q, ожидалось %q", i, plain[i].Msg, want)
		}
	}
}

func TestFavoritesConcurrentSetNoLostUpdates(t *testing.T) {
	st := rootsStore(t)
	cfg := config.Default()
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	srv := New(&Deps{Cfg: cfg, Store: st})

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"mediaId":"m_%02d","on":true}`, i)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/favorites", strings.NewReader(body))
			rec := httptest.NewRecorder()
			srv.mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Errorf("POST favorites %d: status=%d body=%s", i, rec.Code, rec.Body.String())
			}
			// Параллельное чтение не должно гоняться с записью.
			getReq := httptest.NewRequest(http.MethodGet, "/api/v1/favorites", nil)
			getRec := httptest.NewRecorder()
			srv.mux.ServeHTTP(getRec, getReq)
			if getRec.Code != http.StatusOK {
				t.Errorf("GET favorites: status=%d", getRec.Code)
			}
		}(i)
	}
	wg.Wait()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/favorites", nil)
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	var resp struct {
		Items []string `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode favorites: %v", err)
	}
	sort.Strings(resp.Items)
	if len(resp.Items) != n {
		t.Fatalf("ожидалось %d избранных элементов без потерь, получено %d: %v", n, len(resp.Items), resp.Items)
	}
}

type countingZeroReader struct {
	remaining int64
	readBytes int64
}

func (r *countingZeroReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	for i := range p {
		p[i] = 'a'
	}
	r.remaining -= int64(len(p))
	r.readBytes += int64(len(p))
	return len(p), nil
}

func TestTorrentUploadRejectsOversizedBodyEarly(t *testing.T) {
	cfg := config.Default()
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	srv := New(&Deps{Cfg: cfg, Torrent: &playOffsetEngine{}})

	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	_, err := mw.CreateFormFile("file", "huge.torrent")
	if err != nil {
		t.Fatal(err)
	}
	boundaryTail := "\r\n--" + mw.Boundary() + "--\r\n"

	// Подаём поток на 20 МБ: MaxBytesReader обязан оборвать чтение на ~8 МБ + 64 КБ,
	// не вычитывая все 20 МБ во временный файл.
	payload := &countingZeroReader{remaining: 20 << 20}
	body := io.MultiReader(bytes.NewReader(head.Bytes()), payload, strings.NewReader(boundaryTail))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/torrents/upload", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("ожидался 413 RequestEntityTooLarge, получено %d (%s)", rec.Code, rec.Body.String())
	}
	if payload.readBytes > (8<<20)+(256<<10) {
		t.Fatalf("сервер прочитал слишком много до отсечки: %d байт", payload.readBytes)
	}
}

func TestConfigPutUpdatesLiveLogLevel(t *testing.T) {
	dir := t.TempDir()
	logger, err := log.New(log.Options{Level: "info", Dir: filepath.Join(dir, "logs")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logger.Close() }()

	cfg := config.Default()
	cfg.Path = filepath.Join(dir, "orc.config.json")
	cfg.Files.Roots = []string{dir}
	cfg.Auth.Disabled = true
	cfg.Auth.AllowLanOnly = false
	if err := cfg.Save(cfg.Path); err != nil {
		t.Fatal(err)
	}

	srv := New(&Deps{Cfg: cfg, Log: logger})
	logger.Debug("debug-before-put")
	for _, e := range logger.Recent(0) {
		if e.Msg == "debug-before-put" {
			t.Fatal("debug-запись не должна попадать в кольцо при уровне info")
		}
	}

	req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"log":{"level":"debug"}}`))
	rec := httptest.NewRecorder()
	srv.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/config: status=%d body=%s", rec.Code, rec.Body.String())
	}

	logger.Debug("debug-after-put")
	found := false
	for _, e := range logger.Recent(0) {
		if e.Msg == "debug-after-put" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("после PUT /api/v1/config с log.level=debug живой логгер не начал писать debug")
	}
}
