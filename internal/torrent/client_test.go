package torrent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"orc/internal/config"
)

// hashFromMagnet — из magnet-ссылки достаём info-hash, по которому потом ищем
// раздачу в TorrServer. Тихо вернуть "" здесь означает «кнопка „на ТВ“ не
// сработает», поэтому проверяем и успех, и отказы.
func TestHashFromMagnet(t *testing.T) {
	cases := []struct {
		name, magnet, want string
	}{
		{"обычная", "magnet:?xt=urn:btih:ABCDEF0123456789ABCDEF0123456789ABCDEF12&dn=test", "abcdef0123456789abcdef0123456789abcdef12"},
		{"заглавные приводятся к нижнему", "magnet:?xt=urn:btih:DEADBEEF", "deadbeef"},
		{"URN в другом регистре", "magnet:?xt=URN:BTIH:deadbeef", "deadbeef"},
		{"лишние параметры", "magnet:?tr=http://t&xt=urn:btih:abc123&dn=x", "abc123"},
		{"не magnet", "https://example.com/file.mkv", ""},
		{"без xt", "magnet:?dn=test", ""},
		{"другой urn", "magnet:?xt=urn:sha1:abcdef", ""},
		{"пустой xt", "magnet:?xt=", ""},
		{"пустая строка", "", ""},
	}
	for _, c := range cases {
		if got := hashFromMagnet(c.magnet); got != c.want {
			t.Errorf("%s: hashFromMagnet(%q) = %q, ожидалось %q", c.name, c.magnet, got, c.want)
		}
	}
}

func TestMax64(t *testing.T) {
	cases := []struct {
		a, b, want int64
	}{
		{1, 2, 2}, {2, 1, 2}, {0, 0, 0}, {-5, 3, 3}, {3, -5, 3}, {-1, -2, -1},
	}
	for _, c := range cases {
		if got := max64(c.a, c.b); got != c.want {
			t.Errorf("max64(%d, %d) = %d, ожидалось %d", c.a, c.b, got, c.want)
		}
	}
}

func TestMax64Int(t *testing.T) {
	if got := max64Int(4, 9); got != 9 {
		t.Errorf("max64Int(4, 9) = %d, ожидалось 9", got)
	}
	if got := max64Int(9, 4); got != 9 {
		t.Errorf("max64Int(9, 4) = %d, ожидалось 9", got)
	}
	if got := max64Int(0, -1); got != 0 {
		t.Errorf("max64Int(0, -1) = %d, ожидалось 0", got)
	}
}

// TestListActivatesTorrentsInDB — раздача, лежащая только в БД TorrServer (stat 5),
// не должна выглядеть мёртвой: list отдаёт у неё нули по скоростям и сидам, пока
// мотор её не поднимет. Клиент обязан поднять такую раздачу запросом action=get и
// отдать настоящие числа, а раздачи, уже загруженные в мотор, не трогать лишними
// запросами (иначе панель будет опрашивать мотор десятками запросов в секунду).
func TestListActivatesTorrentsInDB(t *testing.T) {
	var gets int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req torrentsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("тело запроса к TorrServer не разобрано: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Action {
		case "list":
			_, _ = io.WriteString(w, `{"torrents":[`+
				`{"hash":"aaa","title":"В базе","stat":5,"progress":0,"download_speed":{"down":0},"seeders":0,"total_peers":0},`+
				`{"hash":"bbb","title":"Качается","stat":3,"progress":0.4,"download_speed":{"down":2048},"seeders":5,"total_peers":6}`+
				`]}`)
		case "get":
			atomic.AddInt32(&gets, 1)
			_, _ = io.WriteString(w, `{"torrents":[{"hash":"aaa","title":"В базе","stat":3,"progress":0.1,`+
				`"download_speed":{"down":1024},"seeders":7,"total_peers":9,`+
				`"file_stats":[{"id":1,"path":"a.mkv","length":100}]}]}`)
		default:
			t.Errorf("неожиданное действие %q", req.Action)
		}
	}))
	defer srv.Close()

	c, err := New(config.TorrServer{Addr: strings.TrimPrefix(srv.URL, "http://")}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	list, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List вернул %d раздач, ожидалось 2", len(list))
	}
	/* После добора раздача уже не «только в БД»: мотор её поднял (stat 3). */
	if list[0].InDB || list[0].Stat != 3 {
		t.Errorf("раздача осталась в БД: stat=%s inDb=%v, ожидалось stat=3 inDb=false",
			strconv.Itoa(list[0].Stat), list[0].InDB)
	}
	if list[0].Seeds != 7 || list[0].Peers != 9 || list[0].DownBPS != 1024 {
		t.Errorf("раздача из БД не обогащена: seeds=%d peers=%d down=%d, ожидалось 7/9/1024",
			list[0].Seeds, list[0].Peers, list[0].DownBPS)
	}
	if len(list[0].Files) != 1 {
		t.Errorf("у раздачи из БД нет файлов: %d", len(list[0].Files))
	}
	if list[1].Seeds != 5 || list[1].DownBPS != 2048 {
		t.Errorf("обычная раздача испорчена: seeds=%d down=%d", list[1].Seeds, list[1].DownBPS)
	}
	if got := atomic.LoadInt32(&gets); got != 1 {
		t.Errorf("action=get вызван %d раз, ожидался ровно 1 (только для stat 5)", got)
	}

	// Stats не должен ждать добора: это агрегат для /health, его опрашивают часто.
	before := atomic.LoadInt32(&gets)
	if _, err := c.Stats(context.Background()); err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if after := atomic.LoadInt32(&gets); after != before {
		t.Errorf("Stats дёрнул action=get (%d → %d): агрегат обязан быть дешёвым", before, after)
	}
}
