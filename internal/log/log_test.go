package log

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseLevel(t *testing.T) {
	cases := []struct {
		in   string
		want slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"DEBUG", slog.LevelDebug},
		{" warn ", slog.LevelWarn},
		{"warning", slog.LevelWarn},
		{"error", slog.LevelError},
		{"info", slog.LevelInfo},
		{"", slog.LevelInfo},
		{"чушь", slog.LevelInfo},
	}
	for _, c := range cases {
		if got := parseLevel(c.in); got != c.want {
			t.Errorf("parseLevel(%q) = %v, ожидалось %v", c.in, got, c.want)
		}
	}
}

// Кольцевой буфер — то, что морда показывает в «Состоянии». Молча потерять
// запись здесь значит лишить заказчика единственного источника диагностики.
func TestRecentRing(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir, Component: "test"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	for _, msg := range []string{"первая", "вторая", "третья"} {
		l.Info(msg)
	}
	recent := l.Recent(10)
	if len(recent) != 3 {
		t.Fatalf("Recent(10) вернул %d записей, ожидалось 3", len(recent))
	}
	// Свежие — в конце: морда показывает список как есть.
	if recent[len(recent)-1].Msg != "третья" {
		t.Fatalf("последняя запись = %q, ожидалась «третья»", recent[len(recent)-1].Msg)
	}
	if recent[0].Msg != "первая" {
		t.Fatalf("первая запись = %q, ожидалась «первая»", recent[0].Msg)
	}
	if recent[0].Level != "INFO" {
		t.Errorf("уровень = %q, ожидался INFO", recent[0].Level)
	}

	// Recent(0) — все записи, а не пусто.
	if len(l.Recent(0)) != 3 {
		t.Errorf("Recent(0) = %d записей, ожидалось 3", len(l.Recent(0)))
	}
}

func TestNewCreatesDirAndFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs", "nested")
	l, err := New(Options{Level: "info", Dir: dir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()
	l.Info("запись")
	path := l.FilePath()
	if !strings.HasPrefix(filepath.Base(path), "orc-") || filepath.Ext(path) != ".log" {
		t.Fatalf("FilePath() = %q, ожидался orc-<дата>.log", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("файл лога не создан: %v", err)
	}
	if !strings.Contains(string(data), "запись") {
		t.Fatalf("в файле лога нет записи: %s", data)
	}
}

func TestNewDefaultsKeepDays(t *testing.T) {
	// KeepDays <= 0 не должен приводить к падению или к немедленной очистке.
	l, err := New(Options{Level: "info", Dir: t.TempDir(), KeepDays: 0})
	if err != nil {
		t.Fatalf("New с KeepDays=0: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// Секреты не должны попадать НИ В ОДИН sink: раньше редактировалась только
// запись для кольцевого буфера, а файл и stderr получали исходную (ревью 2026-10-29, C05).
func TestSecretsRedactedInFileAndRing(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()

	l.Info("проба",
		"token", "attr-secret",
		"url", "http://192.168.1.5:8000/api/v1/hls/s_7f3a/master.m3u8?token=url-secret",
		"err", "запрос не удался: GET http://h/x?token=err-secret&x=1",
		"msg", "обычный текст без секретов")
	l.With("password", "group-secret").Info("с группой", slog.Group("g", "apiKey", "nested-secret"))

	raw, err := os.ReadFile(l.FilePath())
	if err != nil {
		t.Fatalf("файл лога: %v", err)
	}
	text := string(raw)
	for _, secret := range []string{"attr-secret", "url-secret", "err-secret", "group-secret", "nested-secret"} {
		if strings.Contains(text, secret) {
			t.Errorf("секрет %q попал в файл лога: %s", secret, text)
		}
	}
	if !strings.Contains(text, "обычный текст без секретов") {
		t.Errorf("обычный текст потерян: %s", text)
	}
	if !strings.Contains(text, "token=***") {
		t.Errorf("в файле нет маскировки URL-секрета: %s", text)
	}
	for _, e := range l.Recent(10) {
		blob, _ := json.Marshal(e.Attrs)
		for _, secret := range []string{"attr-secret", "url-secret", "err-secret", "group-secret", "nested-secret"} {
			if strings.Contains(string(blob), secret) {
				t.Errorf("секрет %q попал в кольцо: %s", secret, blob)
			}
		}
	}
}

func TestRedactTextKeepsHarmlessFields(t *testing.T) {
	cases := []struct{ in, want string }{
		{"http://h/x?token=abc&page=2", "http://h/x?token=***&page=2"},
		{"http://h/x?apiKey=abc", "http://h/x?apiKey=***"},
		{"monkey=banana", "monkey=banana"},
		{"нет секретов", "нет секретов"},
		{"?key=1&keyboard=2", "?key=***&keyboard=2"},
	}
	for _, c := range cases {
		if got := RedactText(c.in); got != c.want {
			t.Errorf("RedactText(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}

	// Ревью 01M6Q52R: форма через «=» тоже обязана скрывать значение до конца
	// строки — Digest несёт параметры через запятую, ключ может содержать «;»/«,».
	for _, c := range []struct{ in, want string }{
		{`authorization=Digest username="u", realm="r", response="deadbeef"`, "authorization=***"},
		{"X-Api-Key=abc;def,ghi", "X-Api-Key=***"},
		{"authorization=Bearer eyJhbGciOiJIUzI1NiJ9.X", "authorization=***"},
		// Ревью 01M6Q57R: для query-значения разделителями остаются только «&»,
		// пробел, «#» и кавычки. «;» и «,» — часть значения, потому что по
		// контракту 01M6Q4C8 ключ может их содержать; обрезка по ним оставляла
		// хвост секрета в логе.
		{"?token=abc;def,ghi", "?token=***"},
		{"?token=abc;def,ghi&keep=ok", "?token=***&keep=ok"},
		{"?token=abc&x=1", "?token=***&x=1"},
	} {
		if got := RedactText(c.in); got != c.want {
			t.Errorf("RedactText(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}

	// Ревью 01M6Q463: имя заголовка примыкает к префиксу построчного лога
	// (>, |, -) — раньше такой заголовок не маскировался вовсе.
	for _, c := range []struct{ in, want string }{
		{">Authorization: Bearer LEAK", ">Authorization: ***"},
		{"|Cookie: a=b|", "|Cookie: ***"},
		{"-X-Api-Key: LEAK", "-X-Api-Key: ***"},
		// cookie — это НЕ «до ;»: HttpOnly/Path — атрибуты того же значения,
		// и обрезка по «;» оставляла бы половину куки открытой.
		{"Cookie: session=abc123; HttpOnly; Path=/", "Cookie: ***"},
		{"Set-Cookie: sid=x; Secure; HttpOnly", "Set-Cookie: ***"},
		{"|Set-Cookie: a=b; c=d|", "|Set-Cookie: ***"},
		// форма с «=» вместо «:» для X-Api-Key (ревью 01M6Q463, п.2)
		{"X-Api-Key=abc", "X-Api-Key=***"},
		{"?x-api-key=abc", "?x-api-key=***"},
		// Ревью 01M6Q57R, пп. 1–2: «=»-форма не должна расходиться с двоеточием.
		// Раньше эти строки уходили в лог открытым текстом.
		{"Proxy-Authorization=Bearer LEAK", "Proxy-Authorization=***"},
		{"proxy-authorization=Basic LEAK", "proxy-authorization=***"},
		{"Cookie=session=LEAK", "Cookie=***"},
		{"Set-Cookie=sid=LEAK", "Set-Cookie=***"},
	} {
		if got := RedactText(c.in); got != c.want {
			t.Errorf("RedactText(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}
}

// Служба живёт месяцами: при смене суток файл должен переключаться сам, а старые
// логи — удаляться (раньше rotate/cleanupOld вызывались только из New).
func TestRotationHappensOnWrite(t *testing.T) {
	dir := t.TempDir()
	l, err := New(Options{Level: "info", Dir: dir, KeepDays: 2})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = l.Close() }()
	l.Info("до полуночи")
	first := l.FilePath()

	// Сдвигаем «часы» логгера на сутки вперёд — как будто процесс пережил полночь.
	tomorrow := time.Now().AddDate(0, 0, 1)
	l.mu.Lock()
	l.now = func() time.Time { return tomorrow }
	l.mu.Unlock()
	l.Info("после полуночи")

	second := l.FilePath()
	if second == first {
		t.Fatalf("файл не переключился: %s", second)
	}
	if !strings.Contains(second, tomorrow.Format("2006-01-02")) {
		t.Fatalf("имя файла не за завтрашнюю дату: %s", second)
	}
	data, err := os.ReadFile(second)
	if err != nil || !strings.Contains(string(data), "после полуночи") {
		t.Fatalf("запись не попала в новый файл: %v, %q", err, data)
	}
	if data, err := os.ReadFile(first); err != nil || !strings.Contains(string(data), "до полуночи") {
		t.Fatalf("старый файл потерял запись: %v", err)
	}

	// Файл старше keepDays удаляется при ротации.
	old := filepath.Join(dir, "orc-2000-01-01.log")
	if err := os.WriteFile(old, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	l.now = func() time.Time { return tomorrow.AddDate(0, 0, 1) }
	l.mu.Unlock()
	l.Info("ещё день спустя")
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("старый лог не удалён: %v", err)
	}
}

// Секреты в HTTP-заголовках (Authorization/Proxy-Authorization/X-Api-Key/Cookie)
// не маскировались вообще: secretParamRe знал только форму «?token=…» с
// разделителем. Токен из заголовка уходил в текстовый лог и в debug-бандл
// открытым текстом (находка C05, задача 01M6Q37FTQ4RJT7J0XFQ406GZM).
// Проверяется СТРОКА ЦЕЛИКОМ: важно и то, что секрет скрыт, и то, что вокруг
// ничего не пострадало.
func TestRedactTextHidesAuthHeaders(t *testing.T) {
	cases := []struct{ in, want string }{
		// положительные: значение целиком, включая префикс схемы
		{"Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.PAYLOAD.SIG", "Authorization: ***"},
		{"authorization: bearer lowercase", "authorization: ***"},
		{"Proxy-Authorization: Basic dXNlcjpwYXNz", "Proxy-Authorization: ***"},
		{"X-Api-Key: 0123456789abcdef", "X-Api-Key: ***"},
		{"x-api-key: short", "x-api-key: ***"},
		{"Cookie: session=abc123; theme=dark", "Cookie: ***"},
		{"Set-Cookie: session=abc123; HttpOnly; Path=/", "Set-Cookie: ***"},
		// форма без двоеточия — так печатают ошибки HTTP-клиентов
		{"authorization=Bearer eyJhbGciOiJIUzI1NiJ9.X", "authorization=***"},
		{"authorization:Basic b64creds", "authorization: ***"},
		// КОНТРАКТ (01M6Q4C8): значение скрывается ДО КОНЦА СТРОКИ, даже если в
		// inline-записи после него был полезный хвост. Причина: Authorization —
		// это не только Bearer/Basic; Digest несёт параметры через запятую, а
		// API-ключ может содержать «;»/«,». Обрезка по разделителю оставила бы
		// часть секрета открытой, поэтому хвост приносится в жертву.
		{"запрос отклонён: Authorization: Bearer abc, код 401", "запрос отклонён: Authorization: ***"},
		{"Authorization: Bearer tok, status=401 url=/v1/x", "Authorization: ***"},
		{`Authorization: Digest username="u", realm="r", nonce="n", response="deadbeef"`, "Authorization: ***"},
		{"X-Api-Key: abc;def,ghi", "X-Api-Key: ***"},
		{"authorization: Basic dXNlcjpwYXNz", "authorization: ***"},
		// Замыкающий синтаксис ВНЕШНЕЙ записи сохраняется, а Digest с кавычками
		// ВНУТРИ значения скрывается целиком (иначе хвост креденшела утекал).
		{`Authorization: Bearer abc"`, `Authorization: ***"`},
		{"[Authorization: Bearer abc]", "[Authorization: ***]"},
		{`{"note": "Authorization: Bearer abc"}`, `{"note": "Authorization: ***"}`},
		// JSON-подобная запись
		{`{"authorization": "Bearer abc"}`, `{"authorization": "***"}`},
		{"['Cookie: a=b']", "['Cookie: ***']"},
		// Ревью 01M6VGH8 (agent-c60eb424): значение cookie в КАВЫЧКАХ раньше
		// обрывалось на первой кавычке, и токен оставался открытым:
		// `Cookie: session="SECRET"` → `Cookie: ***"SECRET"`. Кавычки внутри
		// значения — часть значения; граница ищется по концам строки.
		{`Cookie: session="SECRET123"; other=public`, "Cookie: ***"},
		{`Set-Cookie: session="SECRET123"; HttpOnly; Path=/`, "Set-Cookie: ***"},
		{`Cookie: session='SECRET123'; other=public`, "Cookie: ***"},
		// JSON-подобная ветка маскирует значение поля целиком (как и для
		// authorization), а не только часть после «=».
		{`{"cookie": "session=SECRET123"}`, `{"cookie": "***"}`},
	}
	for _, c := range cases {
		if got := RedactText(c.in); got != c.want {
			t.Errorf("RedactText(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}
}

// ОГРАНИЧЕНИЕ КОНТРАКТА (ревью 01M6Q52R, находка B), зафиксировано тестом, а не
// молчаливым поведением: RedactText — построчный редактор. Если строка содержит
// секрет в заголовке, хвост строки скрывается ВМЕСТЕ с секретом. Для целых
// JSON-объектов это означает порчу структуры, поэтому к ним применяется
// RedactJSON (он маскирует только значение поля, структура сохраняется).
// Проверяется именно поведение: если кто-то решит «сохранять хвост», тест
// упадёт, и решение придётся принимать осознанно.
func TestRedactTextSwallowsTailInStructuredLines(t *testing.T) {
	cases := []struct{ in, want string }{
		// JSON-запись: скрывается значение, замыкающие кавычки/скобки сохраняются,
		// но соседние поля строкой не спасаются — для них нужен RedactJSON.
		{`{"note":"Authorization: Bearer abc","keep":"ok","user":"ivan"}`, `{"note":"Authorization: ***"}`},
		{"[Authorization: Bearer abc] tail=important", "[Authorization: ***"},
		{"ts=1 Authorization: Bearer abc user=bob action=login", "ts=1 Authorization: ***"},
	}
	for _, c := range cases {
		if got := RedactText(c.in); got != c.want {
			t.Errorf("RedactText(%q) = %q, ожидалось %q (контракт: хвост скрывается)", c.in, got, c.want)
		}
	}
	// Правильный путь для структур: RedactJSON сохраняет и структуру, и соседние поля.
	out := string(RedactJSON([]byte(`{"note":"Authorization: Bearer abc","keep":"ok"}`)))
	if strings.Contains(out, "abc") || !strings.Contains(out, `"keep":"ok"`) {
		t.Errorf("RedactJSON: секрет не скрыт или потеряно поле: %s", out)
	}
}

// Отрицательные: похожие на секреты слова не должны маскироваться, иначе логи
// станут бесполезны. Плюс повторный проход не должен менять уже замаскированное.
func TestRedactTextKeepsNonSecretsAndIsIdempotent(t *testing.T) {
	cases := []struct{ in, want string }{
		// Находка 52660cff: дефисное имя не делает параметр секретом, иначе
		// прятались бы полезные поля (в 62364bd это было регрессом).
		{"anti-token=abc", "anti-token=abc"},
		{"my-key=value", "my-key=value"},
		{"no-token=plain", "no-token=plain"},
		{"x-token=plain", "x-token=plain"},
		{"not-x-api-key=abc", "not-x-api-key=abc"},
		{"monkey=banana", "monkey=banana"},               // граница слова
		{"author=Иван", "author=Иван"},                   // author ≠ authorization
		{"Authorization header", "Authorization header"}, // двоеточия нет — не заголовок
		{"X-Api-Keys: 2", "X-Api-Keys: 2"},               // другое имя заголовка
		{"мойauthorization: x", "мойauthorization: x"},   // имя приклеено к слову
		{"Authorization:", "Authorization:"},             // значение пустое
		{"Cookie: ", "Cookie: "},
		{"authorization=", "authorization="},               // пустое значение в «=»-форме
		{"authorization=Bearer ", "authorization=Bearer "}, // схема без значения
		{"Cookie= ", "Cookie= "},
		{"Content-Type: application/json", "Content-Type: application/json"},
	}
	for _, c := range cases {
		if got := RedactText(c.in); got != c.want {
			t.Errorf("RedactText(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
	}
	// Идемпотентность: повторная очистка не портит уже скрытое значение.
	for _, in := range []string{"Authorization: Bearer abc", "Cookie: a=b", "?token=abc"} {
		once := RedactText(in)
		if twice := RedactText(once); twice != once {
			t.Errorf("RedactText не идемпотентен: %q → %q → %q", in, once, twice)
		}
	}
}

// RedactJSON/RedactValue обязаны вести себя так же: значение секретного ключа
// скрывается целиком, а текст внутри несекретного ключа чистится RedactText.
func TestRedactJSONAgreesWithRedactText(t *testing.T) {
	raw := []byte(`{"note":"Authorization: Bearer abc","headers":{"Authorization":"Bearer zzz"},"keep":"ok"}`)
	out := string(RedactJSON(raw))
	if strings.Contains(out, "abc") || strings.Contains(out, "zzz") {
		t.Fatalf("RedactJSON оставил секрет: %s", out)
	}
	if !strings.Contains(out, `"keep":"ok"`) {
		t.Fatalf("RedactJSON испортил несекретное поле: %s", out)
	}
}
