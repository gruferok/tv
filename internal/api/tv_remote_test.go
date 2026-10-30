package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/tvctl"
)

// tvRemoteServer — сервер с клиентом ТВ, указывающим в пустоту (порт 9 на
// loopback). Все проверки ниже обязаны отвергнуть запрос ДО попытки соединения:
// если валидации нет, тест упрётся в таймаут, а не вернёт 200/503.
func tvRemoteServer(t *testing.T) (*Server, *tvctl.Client) {
	t.Helper()
	cfg := config.Default()
	cfg.Auth.Disabled = true
	ctl := tvctl.New(config.TV{IP: "127.0.0.1", Port: 9}, nil, nil)
	srv := New(&Deps{Cfg: cfg, TVCtl: ctl})
	return srv, ctl
}

func postTVRemote(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.RemoteAddr = "192.168.1.10:5000"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	return rec
}

func wantBadRequest(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("%s: код %d, ожидалось 400 (%s)", what, rec.Code, rec.Body.String())
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: ответ не разобран: %v (%s)", what, err, rec.Body.String())
	}
	if body.Error.Code != CodeBadRequest {
		t.Fatalf("%s: код ошибки %q, ожидался %q", what, body.Error.Code, CodeBadRequest)
	}
}

// C19: браузер ТВ не должен получать javascript:/file: — раньше сервер
// подставлял http:// только в адреса без схемы, а «javascript:alert(1)»
// уходил в ms.channel.emit как есть.
func TestTVRemoteBrowserRejectsForeignSchemes(t *testing.T) {
	srv, _ := tvRemoteServer(t)
	for _, payload := range []string{
		`{"url":"javascript:alert(1)"}`,
		`{"url":"file:///etc/passwd"}`,
		`{"url":"data:text/html,<script>alert(1)</script>"}`,
		`{"url":""}`,
	} {
		rec := postTVRemote(t, srv, "/api/v1/tv/remote/browser", payload)
		wantBadRequest(t, rec, "remote/browser "+payload)
	}
}

// C19: appId уходит в путь REST-запроса к ТВ — «..» и «/» отвергаем на входе.
func TestTVRemoteAppRejectsPathInAppID(t *testing.T) {
	srv, _ := tvRemoteServer(t)
	for _, payload := range []string{
		`{"appId":"../../admin"}`,
		`{"appId":"a/b"}`,
		`{"appId":""}`,
	} {
		rec := postTVRemote(t, srv, "/api/v1/tv/remote/app", payload)
		wantBadRequest(t, rec, "remote/app "+payload)
	}
}

// C19: `times` больше предела — явная 400. Раньше клиент молча урезал до 20,
// и панель считала, что нажатий ушло больше, чем было.
func TestTVRemoteKeyRejectsTooManyTimes(t *testing.T) {
	srv, _ := tvRemoteServer(t)
	rec := postTVRemote(t, srv, "/api/v1/tv/remote/key",
		`{"key":"KEY_VOLUP","times":100000}`)
	wantBadRequest(t, rec, "remote/key times=100000")

	rec = postTVRemote(t, srv, "/api/v1/tv/remote/key", `{"key":"KEY_VOLUP","times":-3}`)
	wantBadRequest(t, rec, "remote/key times=-3")

	// Удержания не влезают в 15-секундный контекст: 20 × (700 мс + пауза).
	rec = postTVRemote(t, srv, "/api/v1/tv/remote/key",
		`{"key":"KEY_VOLUP","times":20,"hold":true}`)
	wantBadRequest(t, rec, "remote/key hold×20")
}
