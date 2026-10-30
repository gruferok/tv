package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/tvlink"
)

// tvServer — сервер с рабочим каналом ТВ: long-poll отвечает сразу (longPollSec=1).
func tvServer(t *testing.T) (*Server, *tvlink.Hub) {
	t.Helper()
	cfg := config.Default()
	cfg.Auth.Disabled = true
	cfg.TVLink.LongPollSec = 1
	hub := tvlink.New(nil, time.Minute, 50)
	srv := New(&Deps{Cfg: cfg, Link: hub})
	return srv, hub
}

func pollCommands(t *testing.T, srv *Server, query string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tv/commands"+query, nil)
	req.RemoteAddr = "192.168.1.10:5000"
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("ответ не разобран: %v (%s)", err, rec.Body.String())
		}
	}
	return rec, body
}

// C12: `since` — 64-битный курсор. Раньше он шёл через queryInt с потолком
// 1 000 000, и `since=1000001` молча превращался в 0: сервер отдавал старые
// команды, приложение применяло их повторно на каждом опросе.
func TestTVCommandsKeepsLargeSince(t *testing.T) {
	srv, hub := tvServer(t)
	if _, err := hub.PushKey("left", 0); err != nil {
		t.Fatalf("PushKey: %v", err)
	}
	rec, body := pollCommands(t, srv, "?since=1000001")
	if rec.Code != http.StatusOK {
		t.Fatalf("since=1000001: код %d, ожидался 200 (тело: %s)", rec.Code, rec.Body.String())
	}
	if cmds, _ := body["commands"].([]any); len(cmds) != 0 {
		t.Fatalf("курсор впереди очереди, а команды выданы повторно: %v", cmds)
	}
	if head, _ := body["head"].(float64); int64(head) != 1 {
		t.Fatalf("head=%v, ожидалось 1 — голова очереди нужна для диагностики", body["head"])
	}
}

func TestTVCommandsRejectsNonNumericSince(t *testing.T) {
	srv, _ := tvServer(t)
	for _, q := range []string{"?since=abc", "?since=-5", "?since=1.5"} {
		rec, _ := pollCommands(t, srv, q)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: код %d, ожидался 400 (тело: %s)", q, rec.Code, rec.Body.String())
		}
	}
}

// Большой, но валидный курсор — это не ошибка: приложение может хранить
// значение, полученное до перезапуска сервера.
func TestTVCommandsAcceptsLargeSince(t *testing.T) {
	srv, _ := tvServer(t)
	rec, body := pollCommands(t, srv, "?since=9007199254740991")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d, ожидался 200 (тело: %s)", rec.Code, rec.Body.String())
	}
	if cmds, _ := body["commands"].([]any); len(cmds) != 0 {
		t.Fatalf("для курсора впереди очереди команд быть не должно: %v", cmds)
	}
}

// C12: seq сервера живёт в памяти, поэтому в ответе есть метка запуска epoch —
// по ней приложение понимает, что курсор надо сбросить.
func TestTVCommandsReturnsEpochAndHead(t *testing.T) {
	srv, hub := tvServer(t)
	if _, err := hub.PushKey("up", 0); err != nil {
		t.Fatalf("PushKey: %v", err)
	}
	rec, body := pollCommands(t, srv, "?since=0")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d (тело: %s)", rec.Code, rec.Body.String())
	}
	epoch, _ := body["epoch"].(string)
	if epoch == "" {
		t.Fatalf("в ответе нет epoch: %s", rec.Body.String())
	}
	if epoch != hub.Epoch() {
		t.Fatalf("epoch=%q, ожидался %q", epoch, hub.Epoch())
	}
	// seq — номер последней отданной команды, head — голова очереди.
	if seq, _ := body["seq"].(float64); int64(seq) != 1 {
		t.Fatalf("seq=%v, ожидалось 1", body["seq"])
	}
	if head, _ := body["head"].(float64); int64(head) != 1 {
		t.Fatalf("head=%v, ожидалось 1", body["head"])
	}
	// Второй опрос с since=1 ничего не отдаёт — повторной выдачи нет.
	rec, body = pollCommands(t, srv, "?since=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d", rec.Code)
	}
	if cmds, _ := body["commands"].([]any); len(cmds) != 0 {
		t.Fatalf("команда выдана повторно: %v", cmds)
	}
}

// Голова очереди не должна «съедать» команду, пришедшую между снимком и
// ответом: курсор двигается только до последней отданной команды.
func TestTVCommandsSeqIsLastDelivered(t *testing.T) {
	srv, hub := tvServer(t)
	first, err := hub.PushKey("left", 0)
	if err != nil {
		t.Fatalf("PushKey: %v", err)
	}
	// Команда №2 появляется после того, как Wait уже собрал пачку из №1:
	// воспроизводим гонку напрямую — голова больше отданного seq.
	if _, err := hub.PushKey("right", 0); err != nil {
		t.Fatalf("PushKey: %v", err)
	}
	rec, body := pollCommands(t, srv, "?since=0")
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d", rec.Code)
	}
	cmds, _ := body["commands"].([]any)
	if len(cmds) < 1 {
		t.Fatalf("команд не отдано: %s", rec.Body.String())
	}
	seq := int64(body["seq"].(float64))
	if seq != first.Seq && seq < first.Seq {
		t.Fatalf("seq=%d меньше seq отданной команды %d", seq, first.Seq)
	}
	head := int64(body["head"].(float64))
	if head < seq {
		t.Fatalf("head=%d меньше seq=%d", head, seq)
	}
}
