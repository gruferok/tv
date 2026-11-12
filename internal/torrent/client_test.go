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
	"time"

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
	gets       int32
	adds       int32
	rems       int32
	drops      int32
	ffps       int32
	ffpBody    string // тело ответа /ffp/<hash>/<id>; пусто — 404, как у штатного TorrServer
	streams    int32
	plays      int32
	gstRemoves int32
	// lastGstRemoveQuery — с каким хешем клиент закрывал GStreamer-сессию.
	lastGstRemoveQuery atomic.Value // string
	// lastStreamQuery/lastPlayRange — что клиент реально прислал в
	// preload-запросе и в прямой отдаче (проверяют тесты preload/StreamFile).
	lastStreamQuery atomic.Value // string
	lastPlayRange   atomic.Value // string
	listFn          func() string
	getFn           func(hash string) (string, int)
	addFn           func() string
}

func (f *fakeTorrServer) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/stream" {
			// Настоящий preload мотора: 200 без тела, когда кэш прогрет.
			atomic.AddInt32(&f.streams, 1)
			f.lastStreamQuery.Store(r.URL.RawQuery)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/play/") {
			atomic.AddInt32(&f.plays, 1)
			f.lastPlayRange.Store(r.Header.Get("Range"))
			if strings.Contains(r.URL.Path, "missing") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "video/x-matroska")
			w.Header().Set("Content-Range", "bytes 10-19/100")
			w.Header().Set("Accept-Ranges", "bytes")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, "0123456789")
			return
		}
		if r.URL.Path == "/gst/remove" {
			// Настоящий TorrServer: без хеша — 400 ErrInvalidIdentifier,
			// с хешем — 200 и снимает сессию только этой раздачи.
			atomic.AddInt32(&f.gstRemoves, 1)
			f.lastGstRemoveQuery.Store(r.URL.RawQuery)
			if r.URL.Query().Get("hash") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"success":true}`)
			return
		}
		if r.URL.Path != "/torrents" && !strings.HasPrefix(r.URL.Path, "/ffp/") {
			// Служебные пути форка (/gst/remove и т.п.) штатный TorrServer не
			// знает — 404 без тела, клиент обязан это переживать молча.
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/ffp/") {
			atomic.AddInt32(&f.ffps, 1)
			if f.ffpBody != "" {
				_, _ = io.WriteString(w, f.ffpBody)
				return
			}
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
		// Живой список касается и рабочих раздач (удержание в памяти мотора):
		// get отвечает теми же числами, что и list.
		getFn: func(hash string) (string, int) {
			if hash == "bbb" {
				return `{"hash":"bbb","title":"Стоит","stat":3,"stat_string":"Torrent working"}`, 200
			}
			return `{"hash":"aaa","title":"Качается","stat":3,"stat_string":"Torrent working",` +
				`"download_speed":2048.7,"upload_speed":512.25,"connected_seeders":7,` +
				`"total_peers":12,"active_peers":9,"loaded_size":500,"torrent_size":1000}`, 200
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
	// Обе рабочие раздачи «тронуты» через get ровно по разу: без этого
	// мотор выгрузил бы их за TorrentDisconnectTimeout=30 с, и «Загрузки»
	// снова показали бы stat=5 с нулями (полевой разбор 25.10.2026).
	if got := atomic.LoadInt32(&f.gets); got != 2 {
		t.Errorf("action=get вызван %d раз для двух рабочих раздач, ожидалось 2 (удержание в памяти)", got)
	}
}

// TestListActivatesTorrentsInDB — раздача «только в БД» (stat 5) не должна
// выглядеть мёртвой: клиент просит мотор её поднять (action=get, ответ —
// один объект) и отдаёт настоящие числа. Уже поднятые раздачи тот же get
// удерживает в памяти мотора (иначе выгрузятся за 30 с и снова станут
// нулями). Повторный опрос сразу после первого мотор не дёргает (дроссель),
// Stats — тоже.
func TestListActivatesTorrentsInDB(t *testing.T) {
	f := &fakeTorrServer{
		listFn: func() string {
			return `[{"hash":"aaa","title":"В базе","stat":5,"stat_string":"Torrent in db"},` +
				`{"hash":"bbb","title":"Качается","stat":3,"stat_string":"Torrent working",` +
				`"download_speed":2048,"connected_seeders":5,"total_peers":6,"loaded_size":40,"torrent_size":100}]`
		},
		getFn: func(hash string) (string, int) {
			if hash == "bbb" {
				return `{"hash":"bbb","title":"Качается","stat":3,"stat_string":"Torrent working",` +
					`"download_speed":2048,"connected_seeders":5,"total_peers":6,"loaded_size":40,"torrent_size":100}`, 200
			}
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
	if got := atomic.LoadInt32(&f.gets); got != 2 {
		t.Fatalf("action=get вызван %d раз, ожидалось 2 (подъём stat5 + удержание рабочей)", got)
	}

	// Дроссель: немедленный повторный опрос не должен снова дёргать мотор —
	// поднятие асинхронно, а панель опрашивает список раз в несколько секунд.
	if _, err := c.List(context.Background()); err != nil {
		t.Fatalf("повторный List: %v", err)
	}
	if got := atomic.LoadInt32(&f.gets); got != 2 {
		t.Errorf("дроссель касаний не работает: action=get вызван %d раз за два опроса, ожидалось 2", got)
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

// TestPreloadStartsEnginePreload — «поднять раздачу» по OK на ТВ и
// автопрогрев после добавления: Preload обязан не только поднять раздачу
// через get, но и запустить НАСТОЯЩИЙ preload мотора
// (/stream?link=…&index=…&preload) — без читателя поднятая раздача куски
// не тянет, и «Загрузки» на стенде оставались нулями (полевой разбор
// 25.10.2026). /ffp больше не дёргается; fileId=0 выбирает крупнейший файл.
func TestPreloadStartsEnginePreload(t *testing.T) {
	f := &fakeTorrServer{
		getFn: func(hash string) (string, int) {
			return `{"hash":"aaa","stat":3,"file_stats":[` +
				`{"id":1,"path":"sample.mkv","length":10},` +
				`{"id":2,"path":"film.mkv","length":9000}]}`, 200
		},
	}
	c := newFakeClient(t, f)
	if err := c.Preload(context.Background(), "aaa", 0, 30); err != nil {
		t.Fatalf("Preload: %v", err)
	}
	if got := atomic.LoadInt32(&f.gets); got != 1 {
		t.Errorf("Preload не поднял раздачу: action=get вызван %d раз, ожидался 1", got)
	}
	// Preload-запрос уходит в фоне — ждём его с дедлайном, а не наугад.
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&f.streams) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := atomic.LoadInt32(&f.streams); got != 1 {
		t.Fatalf("preload мотора вызван %d раз, ожидался 1: без /stream мотор не качает", got)
	}
	q, _ := f.lastStreamQuery.Load().(string)
	if !strings.Contains(q, "link=aaa") || !strings.Contains(q, "index=2") || !strings.Contains(q, "preload") {
		t.Errorf("preload-запрос не тот: %q, ожидалось link=aaa&index=2 (крупнейший файл)&preload", q)
	}
	if got := atomic.LoadInt32(&f.ffps); got != 0 {
		t.Errorf("Preload дёрнул /ffp %d раз: прогрев — дело /stream, не ffprobe", got)
	}
}

// TestPreloadWaitsForMetadata — раздача «только в БД»/magnet без метаданных:
// Preload НЕ должен возвращать ошибку (эндпоинт по контракту — 202
// «поднимается»), а прогрев обязан дойти до мотора, когда метаданные
// появятся. Первая версия фикса возвращала ErrNotReady, и ТВ по OK на
// раздаче «в базе» показывал «Не удалось запустить раздачу» (контрольное
// ревью 25.10.2026).
func TestPreloadWaitsForMetadata(t *testing.T) {
	var calls int32
	f := &fakeTorrServer{
		getFn: func(hash string) (string, int) {
			// Первые два get — метаданные ещё едут (нет file_stats),
			// дальше раздача поднялась и отдаёт файлы.
			if atomic.AddInt32(&calls, 1) <= 2 {
				return `{"hash":"aaa","stat":1,"stat_string":"Torrent getting info"}`, 200
			}
			return `{"hash":"aaa","stat":3,"file_stats":[` +
				`{"id":1,"path":"sample.mkv","length":10},` +
				`{"id":2,"path":"film.mkv","length":9000}]}`, 200
		},
	}
	c := newFakeClient(t, f)
	if err := c.Preload(context.Background(), "aaa", 0, 30); err != nil {
		t.Fatalf("Preload без метаданных: %v, ожидался nil (подъём запущен, прогрев — в фоне)", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for atomic.LoadInt32(&f.streams) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := atomic.LoadInt32(&f.streams); got != 1 {
		t.Fatalf("отложенный preload не дошёл до мотора: /stream вызван %d раз, ожидался 1", got)
	}
	q, _ := f.lastStreamQuery.Load().(string)
	if !strings.Contains(q, "index=2") {
		t.Errorf("отложенный preload греет не тот файл: %q, ожидался index=2 (крупнейший)", q)
	}
}

// TestStreamFilePassesRange — прямая отдача «смотреть, пока качается»:
// клиент пробрасывает Range в /play мотора и возвращает поток как есть;
// неизвестный хэш — ErrNotFound, а не висящий ответ.
func TestStreamFilePassesRange(t *testing.T) {
	f := &fakeTorrServer{}
	c := newFakeClient(t, f)
	hdr := http.Header{}
	hdr.Set("Range", "bytes=10-19")
	resp, err := c.StreamFile(context.Background(), "aaa", 2, hdr)
	if err != nil {
		t.Fatalf("StreamFile: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		t.Errorf("StreamFile: статус %d, ожидался 206", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Range"); got != "bytes 10-19/100" {
		t.Errorf("StreamFile: Content-Range %q, ожидался проброс от мотора", got)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "0123456789" {
		t.Errorf("StreamFile: тело %q err=%v, ожидался поток мотора без изменений", body, err)
	}
	if got, _ := f.lastPlayRange.Load().(string); got != "bytes=10-19" {
		t.Errorf("мотор получил Range %q, ожидался «bytes=10-19» от ТВ", got)
	}
	if _, err := c.StreamFile(context.Background(), "missing", 1, http.Header{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("StreamFile(missing): err=%v, ожидался ErrNotFound", err)
	}
	if _, err := c.StreamFile(context.Background(), "aaa", 0, http.Header{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("StreamFile(fileId=0): err=%v, ожидался ErrNotFound (файл не выбран)", err)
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

// TestRemoveClosesOnlyItsOwnGstSession — удаление раздачи закрывает
// GStreamer-сессию ИМЕННО этой раздачи.
//
// Регрессия (ревью 5 #13, rev/2.md X-17): orc звал GET /gst/remove без хеша,
// а мотор (YouROK/TorrServer, server/gstreamer/handlers.go) без хеша отвечает
// 400 ErrInvalidIdentifier — запрос был бесполезным, а сессия оставалась жить.
func TestRemoveClosesOnlyItsOwnGstSession(t *testing.T) {
	f := &fakeTorrServer{}
	c := newFakeClient(t, f)
	if err := c.Remove(context.Background(), "abc123", true); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if atomic.LoadInt32(&f.gstRemoves) != 1 {
		t.Fatalf("gst/remove вызван %d раз, ожидался 1", atomic.LoadInt32(&f.gstRemoves))
	}
	q, _ := f.lastGstRemoveQuery.Load().(string)
	if !strings.Contains(q, "hash=abc123") {
		t.Fatalf("gst/remove без хеша раздачи: query=%q, ожидался hash=abc123", q)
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

// C14: ffprobe через TorrServer отдаёт color_transfer — по нему resolver
// понимает, что поток HDR, и включает тонемап. Раньше поле не читалось, и
// HDR10-раздача уезжала на SDR-панель как обычный direct.
func TestProbeFileDetectsHDR(t *testing.T) {
	f := &fakeTorrServer{ffpBody: `{"streams":[{"codec_type":"video","codec_name":"hevc",` +
		`"width":3840,"height":2160,"color_transfer":"smpte2084"},` +
		`{"codec_type":"audio","codec_name":"eac3"}],` +
		`"format":{"duration":"7200.5","bit_rate":"85000000"}}`}
	c := newFakeClient(t, f)
	fi, err := c.ProbeFile(context.Background(), "abc", 7)
	if err != nil {
		t.Fatalf("ProbeFile: %v", err)
	}
	if fi.HDR != "hdr10" {
		t.Errorf("HDR=%q, ожидалось hdr10 (color_transfer=smpte2084)", fi.HDR)
	}
	if fi.VCodec != "hevc" || fi.ACodec != "eac3" || fi.BitrateKbps != 85000 {
		t.Errorf("ffprobe разобран неверно: %+v", fi)
	}
}

func TestProbeFileSDRHasNoHDR(t *testing.T) {
	f := &fakeTorrServer{ffpBody: `{"streams":[{"codec_type":"video","codec_name":"h264",` +
		`"width":1920,"height":1080,"color_transfer":"bt709"}],"format":{"duration":"60"}}`}
	c := newFakeClient(t, f)
	fi, err := c.ProbeFile(context.Background(), "abc", 1)
	if err != nil {
		t.Fatalf("ProbeFile: %v", err)
	}
	if fi.HDR != "" {
		t.Errorf("SDR-файл помечен как HDR (%q) — тонемап испортит цвета", fi.HDR)
	}
	if fi.Height != 1080 {
		t.Errorf("Height=%d, ожидалось 1080", fi.Height)
	}
}

func TestHDRFromTransfer(t *testing.T) {
	cases := []struct{ in, want string }{
		{"smpte2084", "hdr10"},
		{"SMPTE2084", "hdr10"},
		{" arib-std-b67 ", "hlg"},
		{"bt709", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := hdrFromTransfer(c.in); got != c.want {
			t.Errorf("hdrFromTransfer(%q)=%q, ожидалось %q", c.in, got, c.want)
		}
	}
}

func TestProbeFileSkipsAttachedPicAndExtractsStreamDetails(t *testing.T) {
	// Вшитая обложка mjpeg (attached_pic=1) стоит ПЕРЕД реальной дорожкой HEVC DV Profile 8.1;
	// вторая дорожка видео имеет default=1 и должна победить.
	f := &fakeTorrServer{ffpBody: `{
		"streams": [
			{"codec_type":"video","codec_name":"mjpeg","width":600,"height":900,"disposition":{"attached_pic":1,"default":0}},
			{"codec_type":"video","codec_name":"h264","profile":"Main","pix_fmt":"yuv420p","level":40,"width":1280,"height":720,"disposition":{"attached_pic":0,"default":0}},
			{"codec_type":"video","codec_name":"hevc","codec_tag_string":"hev1","profile":"Main 10","pix_fmt":"yuv420p10le","level":153,"width":3840,"height":2160,"disposition":{"attached_pic":0,"default":1},
			 "side_data_list":[{"side_data_type":"DOVI configuration record","dv_profile":8,"dv_bl_signal_compatibility_id":1}]},
			{"codec_type":"audio","codec_name":"eac3","disposition":{"default":1}}
		],
		"format":{"duration":"5400.0","bit_rate":"24000000"}
	}`}
	c := newFakeClient(t, f)
	fi, err := c.ProbeFile(context.Background(), "abc", 2)
	if err != nil {
		t.Fatalf("ProbeFile: %v", err)
	}
	if fi.VCodec != "hevc" || fi.Width != 3840 || fi.Height != 2160 {
		t.Fatalf("ожидалась дорожка hevc 3840x2160 (default=1, обложка mjpeg отсеяна), получено %+v", fi)
	}
	if fi.Profile != "Main 10" || fi.PixFmt != "yuv420p10le" || fi.Level != 153 || fi.CodecTag != "hev1" {
		t.Fatalf("профиль/pix_fmt/level/tag разобраны неверно: %+v", fi)
	}
	if fi.DVProfile != 8 || fi.DVBLSignalCompatID != 1 || fi.HDR != "hdr10" {
		t.Fatalf("Dolby Vision Profile 8.1 должен выставлять DVProfile=8, Compat=1 и HDR=hdr10: %+v", fi)
	}
}

func TestProbeFileExtractsDolbyVisionProfile5WithoutHDR10(t *testing.T) {
	f := &fakeTorrServer{ffpBody: `{
		"streams": [
			{"codec_type":"video","codec_name":"hevc","codec_tag_string":"dvh1","profile":"Main 10","pix_fmt":"yuv420p10le","level":150,"width":3840,"height":2160,
			 "side_data_list":[{"side_data_type":"DOVI configuration record","dv_profile":5,"dv_bl_signal_compatibility_id":0}]},
			{"codec_type":"audio","codec_name":"eac3"}
		],
		"format":{"duration":"3600","bit_rate":"18000000"}
	}`}
	c := newFakeClient(t, f)
	fi, err := c.ProbeFile(context.Background(), "abc", 1)
	if err != nil {
		t.Fatalf("ProbeFile: %v", err)
	}
	if fi.DVProfile != 5 || fi.DVBLSignalCompatID != 0 || fi.CodecTag != "dvh1" {
		t.Fatalf("DV Profile 5 разобран неверно: %+v", fi)
	}
	if fi.HDR != "" {
		t.Fatalf("DV Profile 5 не имеет базового слоя HDR10, ожидался пустой HDR, получено %q", fi.HDR)
	}
}

func TestValidateMagnetAndAddRejectMalformedBTIH(t *testing.T) {
	valid := []string{
		"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&dn=Film",
		"magnet:?xt=urn:btih:ABCDEF234567ABCDEF234567ABCDEF23&dn=Base32Film",
		"magnet:?xt=urn:btmh:1220abcdef01&dn=V2Film",
	}
	for _, m := range valid {
		if err := ValidateMagnet(m); err != nil {
			t.Errorf("ValidateMagnet(%q) = %v, ожидался nil", m, err)
		}
	}
	invalid := []string{
		"",
		"http://127.0.0.1/file.torrent",
		"magnet:?dn=NoXtParam",
		"magnet:?xt=urn:btih:",
		"magnet:?xt=urn:btih:short",
		"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef0123456z",
		"magnet:?xt=urn:btih:ABCDEF234567ABCDEF234567ABCDEF18", // '1' и '8' не входят в Base32 RFC 4648
	}
	f := &fakeTorrServer{}
	c := newFakeClient(t, f)
	for _, m := range invalid {
		if err := ValidateMagnet(m); !errors.Is(err, ErrInvalidMagnet) {
			t.Errorf("ValidateMagnet(%q) = %v, ожидался ErrInvalidMagnet", m, err)
		}
		if _, err := c.Add(context.Background(), m, "", true); !errors.Is(err, ErrInvalidMagnet) {
			t.Errorf("Add(%q) = %v, ожидался ErrInvalidMagnet", m, err)
		}
	}
}

func TestPlaylistURLUsesIndexQuery(t *testing.T) {
	f := &fakeTorrServer{}
	c := newFakeClient(t, f)
	got := c.PlaylistURL("deadbeef", 7)
	if !strings.HasSuffix(got, "/gst/deadbeef/master.m3u8?index=7") {
		t.Fatalf("PlaylistURL = %q, ожидался суффикс /gst/deadbeef/master.m3u8?index=7", got)
	}
}

func TestPreloadSemaphoreCapsConcurrencyAndExecLimitsBody(t *testing.T) {
	var active, maxSeen int32
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/torrents":
			_, _ = w.Write([]byte(`{"hash":"aaa","stat":3,"file_stats":[{"id":1,"path":"1.mkv","length":100},{"id":2,"path":"2.mkv","length":100},{"id":3,"path":"3.mkv","length":100},{"id":4,"path":"4.mkv","length":100},{"id":5,"path":"5.mkv","length":100},{"id":6,"path":"6.mkv","length":100}]}`))
		case r.URL.Path == "/stream":
			cur := atomic.AddInt32(&active, 1)
			for {
				prev := atomic.LoadInt32(&maxSeen)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxSeen, prev, cur) {
					break
				}
			}
			<-unblock
			atomic.AddInt32(&active, -1)
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/huge":
			w.WriteHeader(http.StatusOK)
			chunk := strings.Repeat("x", 64<<10)
			for written := 0; written <= maxTorrServerBody+1024; written += len(chunk) {
				if _, err := w.Write([]byte(chunk)); err != nil {
					return
				}
			}
		}
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.TorrServer.Addr = strings.TrimPrefix(srv.URL, "http://")
	c, err := New(cfg.TorrServer, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for id := 1; id <= 6; id++ {
		if err := c.Preload(context.Background(), "aaa", id, 10); err != nil {
			t.Fatalf("Preload(%d): %v", id, err)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&maxSeen) < maxConcurrentPreloads && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(40 * time.Millisecond)
	if got := atomic.LoadInt32(&maxSeen); got > maxConcurrentPreloads {
		close(unblock)
		t.Fatalf("одновременно шло %d preload-запросов, потолок %d", got, maxConcurrentPreloads)
	}
	close(unblock)

	if _, err := c.FetchRaw(context.Background(), "/huge"); !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("FetchRaw(/huge) = %v, ожидался ErrResponseTooLarge", err)
	}
}

func TestParseFFprobeJSONSubtitles(t *testing.T) {
	raw := []byte(`{
		"streams": [
			{"index": 0, "codec_type": "video", "codec_name": "h264", "width": 1920, "height": 1080, "disposition": {"default": 1}},
			{"index": 1, "codec_type": "audio", "codec_name": "aac", "disposition": {"default": 1}},
			{"index": 2, "codec_type": "subtitle", "codec_name": "subrip", "disposition": {"default": 1, "forced": 0}, "tags": {"language": "rus", "title": "Full"}},
			{"index": 3, "codec_type": "subtitle", "codec_name": "hdmv_pgs_subtitle", "disposition": {"default": 0}, "tags": {"language": "eng"}},
			{"index": 4, "codec_type": "subtitle", "codec_name": "ass", "disposition": {"default": 0, "forced": 1}, "tags": {"LANGUAGE": "eng", "TITLE": "Signs"}}
		],
		"format": {"duration": "120.5", "bit_rate": "5000000"}
	}`)
	fi, ok := ParseFFprobeJSON(raw)
	if !ok {
		t.Fatal("ParseFFprobeJSON returned ok=false")
	}
	if len(fi.Subtitles) != 2 {
		t.Fatalf("expected 2 text subtitle streams (bitmap PGS skipped), got %d: %+v", len(fi.Subtitles), fi.Subtitles)
	}
	if fi.Subtitles[0].StreamIndex != 2 || fi.Subtitles[0].Codec != "subrip" || fi.Subtitles[0].Lang != "rus" || !fi.Subtitles[0].Default {
		t.Fatalf("sub[0] mismatch: %+v", fi.Subtitles[0])
	}
	if fi.Subtitles[1].StreamIndex != 4 || fi.Subtitles[1].Codec != "ass" || fi.Subtitles[1].Lang != "eng" || !fi.Subtitles[1].Forced {
		t.Fatalf("sub[1] mismatch: %+v", fi.Subtitles[1])
	}
}
