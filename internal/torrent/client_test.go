package torrent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"orc/internal/config"
)

// ВАЖНО про моки в этом файле (ревью 25.10.2026): ответы поддельного
// TorrServer повторяют формы НАСТОЯЩЕГО YouROK/TorrServer (master):
// list — голый массив [...], get/add/upload — один объект {...},
// скорости — числа с плавающей точкой, сиды — connected_seeders,
// нулевые поля опущены (omitempty). Прошлая версия мока отвечала
// выдуманной обёрткой {"torrents":[...]} с полями seeders/progress и
// download_speed объектом — тесты были зелёными, а против живого мотора
// клиент не работал вовсе (Issue 1: «Torrent in db и нулевые скорости»).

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
		{"гибрид v1+v2: btmh первым, нужен btih", "magnet:?xt=urn:btmh:1220abcd&xt=urn:btih:deadbeef", "deadbeef"},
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

// fakeTorrServer — поддельный TorrServer с настоящими формами ответов.
// listBody отдаётся на action=list, getBody — на action=get; счётчики
// позволяют проверить, что лишних запросов клиент не делает.
type fakeTorrServer struct {
	gets   int32
	adds   int32
	rems   int32
	drops  int32
	ffps   int32
	listFn func() string
	getFn  func(hash string) (string, int)
	addFn  func() string
}

func (f *fakeTorrServer) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/torrents" && !strings.HasPrefix(r.URL.Path, "/ffp/") {
			// Служебные пути форка (/gst/remove и т.п.) штатный TorrServer не
			// знает — 404 без тела, клиент обязан это переживать молча.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/ffp/") {
			atomic.AddInt32(&f.ffps, 1)
			// Штатный TorrServer без форка /ffp не знает: 404.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req torrentsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("тело запроса к TorrServer не разобрано: %v", err)
			return
		}
		switch req.Action {
		case "list":
			_, _ = io.WriteString(w, f.listFn())
		case "get":
			atomic.AddInt32(&f.gets, 1)
			body, status := f.getFn(req.Hash)
			if status != 0 && status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
			_, _ = io.WriteString(w, body)
		case "add":
			atomic.AddInt32(&f.adds, 1)
			_, _ = io.WriteString(w, f.addFn())
		case "rem":
			atomic.AddInt32(&f.rems, 1)
		case "drop":
			atomic.AddInt32(&f.drops, 1)
		default:
			t.Errorf("неожиданное действие %q", req.Action)
		}
	})
}

func newFakeClient(t *testing.T, f *fakeTorrServer) *Client {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	c, err := New(config.TorrServer{Addr: strings.TrimPrefix(srv.URL, "http://")}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// TestListParsesRealTorrServerShape — list против настоящего TorrServer:
// голый массив, скорости float, сиды в connected_seeders, прогресс считается
// из loaded/torrent, а опущенные omitempty-поля не ломают разбор.
func TestListParsesRealTorrServerShape(t *testing.T) {
	f := &fakeTorrServer{
		listFn: func() string {
			return `[{"hash":"aaa","title":"Качается","stat":3,"stat_string":"Torrent working",` +
				`"download_speed":2048.7,"upload_speed":512.25,"connected_seeders":7,` +
				`"total_peers":12,"active_peers":9,"loaded_size":500,"torrent_size":1000},` +
				`{"hash":"bbb","title":"Стоит","stat":3,"stat_string":"Torrent working"}]`
		},
	}
	c := newFakeClient(t, f)
	list, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List вернул %d раздач, ожидалось 2", len(list))
	}
	if list[0].DownBPS != 2048 || list[0].UpBPS != 512 {
		t.Errorf("скорости float не прочитаны: down=%d up=%d, ожидалось 2048/512", list[0].DownBPS, list[0].UpBPS)
	}
	if list[0].Seeds != 7 {
		t.Errorf("сиды: got %d, ожидалось 7 (connected_seeders)", list[0].Seeds)
	}
	if list[0].Peers != 12 {
		t.Errorf("пиры: got %d, ожидалось 12 (total_peers)", list[0].Peers)
	}
	if list[0].Progress != 0.5 {
		t.Errorf("прогресс: got %v, ожидалось 0.5 (loaded_size/torrent_size)", list[0].Progress)
	}
	if list[0].InDB || list[1].InDB {
		t.Errorf("рабочие раздачи помечены inDb: %v/%v", list[0].InDB, list[1].InDB)
	}
	if got := atomic.LoadInt32(&f.gets); got != 0 {
		t.Errorf("action=get вызван %d раз для рабочих раздач, ожидалось 0", got)
	}
}

// TestListActivatesTorrentsInDB — раздача «только в БД» (stat 5) не должна
// выглядеть мёртвой: клиент просит мотор её поднять (action=get, ответ —
// один объект) и отдаёт настоящие числа, не трогая уже поднятые раздачи.
// Повторный опрос сразу после первого мотор не дёргает (дроссель), Stats — тоже.
func TestListActivatesTorrentsInDB(t *testing.T) {
	f := &fakeTorrServer{
		listFn: func() string {
			return `[{"hash":"aaa","title":"В базе","stat":5,"stat_string":"Torrent in db"},` +
				`{"hash":"bbb","title":"Качается","stat":3,"stat_string":"Torrent working",` +
				`"download_speed":2048,"connected_seeders":5,"total_peers":6,"loaded_size":40,"torrent_size":100}]`
		},
		getFn: func(hash string) (string, int) {
			return `{"hash":"aaa","title":"В базе","stat":3,"stat_string":"Torrent working",` +
				`"download_speed":1024.5,"connected_seeders":7,"total_peers":9,` +
				`"loaded_size":10,"torrent_size":100,"file_stats":[{"id":1,"path":"a.mkv","length":100}]}`, 200
		},
	}
	c := newFakeClient(t, f)
	list, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if list[0].InDB || list[0].Stat != 3 {
		t.Errorf("раздача осталась в БД: stat=%d inDb=%v, ожидалось stat=3 inDb=false", list[0].Stat, list[0].InDB)
	}
	if list[0].Seeds != 7 || list[0].Peers != 9 || list[0].DownBPS != 1024 {
		t.Errorf("раздача из БД не обогащена: seeds=%d peers=%d down=%d, ожидалось 7/9/1024",
			list[0].Seeds, list[0].Peers, list[0].DownBPS)
	}
	if list[0].Progress != 0.1 {
		t.Errorf("прогресс поднятой раздачи: got %v, ожидалось 0.1", list[0].Progress)
	}
	if len(list[0].Files) != 1 {
		t.Errorf("у раздачи из БД нет файлов: %d", len(list[0].Files))
	}
	if list[1].Seeds != 5 || list[1].DownBPS != 2048 || list[1].Progress != 0.4 {
		t.Errorf("обычная раздача испорчена: seeds=%d down=%d progress=%v", list[1].Seeds, list[1].DownBPS, list[1].Progress)
	}
	if got := atomic.LoadInt32(&f.gets); got != 1 {
		t.Fatalf("action=get вызван %d раз, ожидался ровно 1 (только для stat 5)", got)
	}

	// Дроссель: немедленный повторный опрос не должен снова дёргать мотор —
	// поднятие асинхронно, а панель опрашивает список раз в несколько секунд.
	if _, err := c.List(context.Background()); err != nil {
		t.Fatalf("повторный List: %v", err)
	}
	if got := atomic.LoadInt32(&f.gets); got != 1 {
		t.Errorf("дроссель поднятия не работает: action=get вызван %d раз за два опроса, ожидался 1", got)
	}

	// Stats не должен ждать добора: это агрегат для /health, его опрашивают часто.
	before := atomic.LoadInt32(&f.gets)
	if _, err := c.Stats(context.Background()); err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if after := atomic.LoadInt32(&f.gets); after != before {
		t.Errorf("Stats дёрнул action=get (%d → %d): агрегат обязан быть дешёвым", before, after)
	}
}

// TestListKeepsInDBWhileEngineStarts — поднятие в TorrServer асинхронно:
// первый get ещё отвечает stat=5 с нулями. Клиент обязан оставить честное
// «в базе» (InDB=true), а не показать нули как факт.
func TestListKeepsInDBWhileEngineStarts(t *testing.T) {
	f := &fakeTorrServer{
		listFn: func() string {
			return `[{"hash":"aaa","title":"В базе","stat":5,"stat_string":"Torrent in db"}]`
		},
		getFn: func(hash string) (string, int) {
			// Мотор принял запрос, раздача ещё поднимается: статус всё ещё из БД.
			return `{"hash":"aaa","title":"В базе","stat":5,"stat_string":"Torrent in db"}`, 200
		},
	}
	c := newFakeClient(t, f)
	list, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !list[0].InDB || list[0].Stat != statInDB {
		t.Errorf("поднимающаяся раздача потеряла признак «в базе»: stat=%d inDb=%v", list[0].Stat, list[0].InDB)
	}
	if got := atomic.LoadInt32(&f.gets); got != 1 {
		t.Errorf("action=get вызван %d раз, ожидался 1 (запрос на поднятие)", got)
	}
}

// TestGetRealShapes — get настоящего TorrServer: один объект; неизвестный
// хэш — HTTP 404 и ErrNotFound у клиента.
func TestGetRealShapes(t *testing.T) {
	f := &fakeTorrServer{
		getFn: func(hash string) (string, int) {
			if hash != "aaa" {
				return "", http.StatusNotFound
			}
			return `{"hash":"aaa","title":"Фильм","stat":3,"connected_seeders":3,` +
				`"file_stats":[{"id":1,"path":"film.mkv","length":2048}]}`, 200
		},
	}
	c := newFakeClient(t, f)
	info, err := c.Get(context.Background(), "aaa")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if info.Hash != "aaa" || info.Seeds != 3 || len(info.Files) != 1 || info.Files[0].Path != "film.mkv" {
		t.Errorf("Get разобрал объект неверно: %+v", info)
	}
	if _, err := c.Get(context.Background(), "unknown"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get(unknown): err=%v, ожидался ErrNotFound", err)
	}
}

// TestAddParsesAddResponse — add отвечает одним объектом без файлов
// (метаданные ещё едут), хэш клиент берёт из ответа, если в magnet нет btih,
// и дожидается файлов поллингом get.
func TestAddParsesAddResponse(t *testing.T) {
	f := &fakeTorrServer{
		addFn: func() string {
			return `{"hash":"ccc","title":"","stat":1,"stat_string":"Torrent getting info"}`
		},
		getFn: func(hash string) (string, int) {
			return `{"hash":"ccc","title":"Фильм","stat":3,` +
				`"file_stats":[{"id":1,"path":"film.mkv","length":100}]}`, 200
		},
	}
	c := newFakeClient(t, f)
	info, err := c.Add(context.Background(), "magnet:?xt=urn:btmh:1220abcd&dn=x", "", true)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if info.Hash != "ccc" || len(info.Files) != 1 {
		t.Errorf("Add не дождался метаданных по хэшу из ответа: %+v", info)
	}
	if got := atomic.LoadInt32(&f.adds); got != 1 {
		t.Errorf("action=add вызван %d раз, ожидался 1", got)
	}
}

// TestPreloadActivatesViaGet — «поднять раздачу» по OK на ТВ: сначала get
// (он запускает подъём из БД), и отсутствие /ffp на штатном TorrServer
// не превращает preload в ошибку.
func TestPreloadActivatesViaGet(t *testing.T) {
	f := &fakeTorrServer{
		getFn: func(hash string) (string, int) {
			return `{"hash":"aaa","stat":5,"stat_string":"Torrent in db"}`, 200
		},
	}
	c := newFakeClient(t, f)
	if err := c.Preload(context.Background(), "aaa", 1, 30); err != nil {
		t.Fatalf("Preload: %v (404 от /ffp не должен быть ошибкой)", err)
	}
	if got := atomic.LoadInt32(&f.gets); got != 1 {
		t.Errorf("Preload не поднял раздачу: action=get вызван %d раз, ожидался 1", got)
	}
	if got := atomic.LoadInt32(&f.ffps); got != 1 {
		t.Errorf("Preload(fileId=1): /ffp вызван %d раз, ожидался 1 (прогрев лучшим усилием)", got)
	}
}

// TestRemoveUsesRem — удаление обязано быть action=rem: drop только
// выгружает раздачу из памяти, и сохранённая в БД раздача возвращается
// в список («удаление не работает»).
func TestRemoveUsesRem(t *testing.T) {
	f := &fakeTorrServer{}
	c := newFakeClient(t, f)
	if err := c.Remove(context.Background(), "aaa", true); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if atomic.LoadInt32(&f.rems) != 1 || atomic.LoadInt32(&f.drops) != 0 {
		t.Errorf("Remove: rem=%d drop=%d, ожидалось rem=1 drop=0",
			atomic.LoadInt32(&f.rems), atomic.LoadInt32(&f.drops))
	}
}

// TestParseTorrentSingleShapes — все формы одиночного ответа и пустое тело.
func TestParseTorrentSingleShapes(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		ok   bool
		hash string
	}{
		{"голый объект (настоящий TorrServer)", `{"hash":"a1","stat":3}`, true, "a1"},
		{"массив из одного", `[{"hash":"a2","stat":3}]`, true, "a2"},
		{"обёртка старых сборок", `{"torrents":[{"hash":"a3","stat":3}]}`, true, "a3"},
		{"пустое тело", ``, false, ""},
		{"пустой массив", `[]`, false, ""},
		{"пустой объект", `{}`, false, ""},
	}
	for _, tc := range cases {
		got, ok, err := parseTorrentSingle([]byte(tc.raw))
		if err != nil {
			t.Errorf("%s: ошибка разбора: %v", tc.name, err)
			continue
		}
		if ok != tc.ok || got.Hash != tc.hash {
			t.Errorf("%s: got ok=%v hash=%q, ожидалось ok=%v hash=%q", tc.name, ok, got.Hash, tc.ok, tc.hash)
		}
	}
	if _, _, err := parseTorrentSingle([]byte(`не json`)); err == nil {
		t.Errorf("битый JSON обязан давать ошибку разбора, а не молчаливые нули")
	}
}
