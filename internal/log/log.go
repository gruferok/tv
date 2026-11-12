// Package log — структурированные логи orc: JSON-строки в файл (с суточной ротацией)
// плюс кольцевой буфер в памяти для API (GET /api/v1/debug/bundle).
//
// Правила (docs/06 §13):
//   - секреты не попадают в логи никогда: значения атрибутов с ключами token/pass/key/secret
//     заменяются на "***" до записи;
//   - уровень и каталог берутся из orc.config.json (секция log);
//   - файл на день: logs/orc-2026-10-15.log, старше keepDays — удаляются.
package log

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const ringSize = 500

// Entry — одна запись лога в кольцевом буфере.
type Entry struct {
	Time  time.Time      `json:"time"`
	Level string         `json:"level"`
	Msg   string         `json:"msg"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// Options — параметры логгера (из секции log конфига).
type Options struct {
	Level     string // debug|info|warn|error
	Dir       string // каталог логов
	KeepDays  int    // сколько дней хранить файлы
	ToStderr  bool   // дублировать в stderr (режим --debug)
	Component string // имя компонента, добавляется во все записи
}

// Logger — логгер с файлом и кольцевым буфером.
type Logger struct {
	*slog.Logger

	// mu: Lock — смена файла/очистка/кольцо, RLock — запись в текущий sink.
	// Так ротация не закроет файл под пишущей горутиной.
	mu          sync.RWMutex
	level       slog.LevelVar
	ring        []Entry
	file        *os.File
	fileHandler slog.Handler
	errHandler  slog.Handler
	dir         string
	day         string
	keep        int
	opts        Options
	now         func() time.Time // подменяется в тестах (смена суток)
}

// New создаёт логгер. Каталог создаётся при необходимости.
func New(opts Options) (*Logger, error) {
	if opts.KeepDays <= 0 {
		opts.KeepDays = 14
	}
	if opts.Dir == "" {
		opts.Dir = "logs"
	}
	if err := os.MkdirAll(opts.Dir, 0o755); err != nil {
		return nil, err
	}
	l := &Logger{ring: make([]Entry, 0, ringSize), dir: opts.Dir, keep: opts.KeepDays, opts: opts, now: time.Now}
	l.level.Set(parseLevel(opts.Level))
	if opts.ToStderr {
		l.errHandler = slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: &l.level})
	}
	if err := l.rotate(l.now()); err != nil {
		return nil, err
	}
	// Один обработчик на всё время жизни: он сам переключает файл при смене суток,
	// поэтому slog.Logger не пересоздаётся и гонки «поменяли handler во время
	// записи» нет.
	l.Logger = slog.New(&teeHandler{ring: l})
	l.cleanupOld()
	return l, nil
}

// rotate открывает файл на дату now (при смене суток — закрывает вчерашний).
// Вызывать под l.mu.Lock (из New — до публикации логгера).
func (l *Logger) rotate(now time.Time) error {
	day := now.Format("2006-01-02")
	if l.file != nil && l.day == day {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(l.dir, "orc-"+day+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if l.file != nil {
		_ = l.file.Close()
	}
	l.file, l.day = f, day
	l.fileHandler = slog.NewJSONHandler(f, &slog.HandlerOptions{Level: &l.level})
	return nil
}

// ensureDay переключает файл, если сутки сменились, и чистит старые логи.
//
// Раньше rotate/cleanupOld вызывались только из New, и служба, живущая месяцами,
// писала всё в файл даты запуска, а старые файлы не удалялись (ревью 2026-10-29,
// находки 2/H4, 8/§3.4, 9/R9-04).
func (l *Logger) ensureDay() {
	today := l.now().Format("2006-01-02")
	l.mu.RLock()
	same := l.day == today && l.file != nil
	l.mu.RUnlock()
	if same {
		return
	}
	l.mu.Lock()
	err := l.rotate(l.now())
	l.mu.Unlock()
	if err != nil {
		return
	}
	l.cleanupOld()
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// SetLevel потокобезопасно меняет уровень живого логгера (кольца, файла и stderr).
func (l *Logger) SetLevel(level string) {
	if l == nil {
		return
	}
	l.level.Set(parseLevel(level))
	l.mu.Lock()
	l.opts.Level = level
	l.mu.Unlock()
}

// Recent возвращает последние n записей (свежие — в конце).
func (l *Logger) Recent(n int) []Entry {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if n <= 0 || n > len(l.ring) {
		n = len(l.ring)
	}
	out := make([]Entry, n)
	copy(out, l.ring[len(l.ring)-n:])
	return out
}

// FilePath — путь текущего файла лога (для диагностики).
func (l *Logger) FilePath() string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return filepath.Join(l.dir, "orc-"+l.day+".log")
}

// Close закрывает файл лога.
func (l *Logger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	l.fileHandler = nil
	return err
}

// push добавляет запись в кольцо (вызывается из handler'а под mu).
func (l *Logger) push(e Entry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.ring) == ringSize {
		copy(l.ring, l.ring[1:])
		l.ring[len(l.ring)-1] = e
		return
	}
	l.ring = append(l.ring, e)
}

func (l *Logger) cleanupOld() {
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := l.now().AddDate(0, 0, -l.keep)
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "orc-") || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		day := strings.TrimSuffix(strings.TrimPrefix(e.Name(), "orc-"), ".log")
		t, err := time.Parse("2006-01-02", day)
		if err == nil && t.Before(cut) {
			_ = os.Remove(filepath.Join(l.dir, e.Name()))
		}
	}
}

// teeHandler — единственный обработчик slog: пишет в файл текущих суток, в кольцо
// (для API) и, при ToStderr, в stderr. Все sink получают ОДНУ И ТУ ЖЕ
// отредактированную запись: раньше файл и stderr получали исходную, и токен
// попадал в logs/orc-*.log в открытом виде (ревью 2026-10-29, находки 1/H4,
// 6/#6, 8/§3.3).
type teeHandler struct {
	ring *Logger
}

func (h *teeHandler) Enabled(_ context.Context, lv slog.Level) bool {
	return lv >= h.ring.level.Level()
}

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	l := h.ring
	l.ensureDay()

	// Редактируем ДО любых sink: и файл, и stderr, и кольцо видят одно и то же.
	red := redactRecord(r)
	attrs := map[string]any{}
	red.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	// Кольцо небольшое (500 записей) — храним всё, что прошло уровень логирования:
	// его читает GET /api/v1/debug/bundle и экран «Диагностика» на ТВ.
	l.push(Entry{Time: red.Time.UTC(), Level: red.Level.String(), Msg: red.Message, Attrs: attrs})

	l.mu.RLock()
	fileHandler, errHandler := l.fileHandler, l.errHandler
	err := error(nil)
	if fileHandler != nil {
		err = fileHandler.Handle(ctx, red)
	}
	l.mu.RUnlock()
	if err != nil {
		return err
	}
	if errHandler != nil {
		return errHandler.Handle(ctx, red)
	}
	return nil
}

// WithAttrs/WithGroup: атрибуты логируются как есть, редактирование выполняет
// Handle для всей записи, поэтому здесь достаточно передать их дальше.
func (h *teeHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &withAttrsHandler{next: h, attrs: as}
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	return &withGroupHandler{next: h, name: name}
}

// withAttrsHandler дописывает атрибуты из Logger.With(...) к каждой записи.
type withAttrsHandler struct {
	next  slog.Handler
	attrs []slog.Attr
}

func (h *withAttrsHandler) Enabled(ctx context.Context, lv slog.Level) bool {
	return h.next.Enabled(ctx, lv)
}

func (h *withAttrsHandler) Handle(ctx context.Context, r slog.Record) error {
	out := r.Clone()
	out.AddAttrs(h.attrs...)
	return h.next.Handle(ctx, out)
}

func (h *withAttrsHandler) WithAttrs(as []slog.Attr) slog.Handler {
	merged := make([]slog.Attr, 0, len(h.attrs)+len(as))
	merged = append(merged, h.attrs...)
	merged = append(merged, as...)
	return &withAttrsHandler{next: h.next, attrs: merged}
}

func (h *withAttrsHandler) WithGroup(name string) slog.Handler {
	return &withGroupHandler{next: h, name: name}
}

// withGroupHandler оборачивает последующие атрибуты в группу.
type withGroupHandler struct {
	next slog.Handler
	name string
}

func (h *withGroupHandler) Enabled(ctx context.Context, lv slog.Level) bool {
	return h.next.Enabled(ctx, lv)
}

func (h *withGroupHandler) Handle(ctx context.Context, r slog.Record) error {
	out := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	out.AddAttrs(slog.Group(h.name, copyAttrs(r)...))
	return h.next.Handle(ctx, out)
}

func (h *withGroupHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &withAttrsHandler{next: h, attrs: as}
}

func (h *withGroupHandler) WithGroup(name string) slog.Handler {
	return &withGroupHandler{next: h, name: name}
}

func copyAttrs(r slog.Record) []any {
	out := make([]any, 0, 4)
	r.Attrs(func(a slog.Attr) bool {
		out = append(out, a)
		return true
	})
	return out
}

// redactRecord возвращает копию записи, в которой замаскированы секреты:
// атрибуты с секретными ключами, секреты внутри URL/текста сообщения и вложенные
// группы (раньше группы не обходились вовсе).
func redactRecord(r slog.Record) slog.Record {
	out := slog.NewRecord(r.Time, r.Level, RedactText(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(redactAttr(a))
		return true
	})
	return out
}

func redactAttr(a slog.Attr) slog.Attr {
	if a.Value.Kind() == slog.KindGroup {
		group := a.Value.Group()
		out := make([]slog.Attr, 0, len(group))
		for _, g := range group {
			out = append(out, redactAttr(g))
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	}
	return slog.Attr{Key: a.Key, Value: slog.AnyValue(Redact(a.Key, a.Value.Any()))}
}

// sensitive — ключи, значения которых нельзя писать в лог целиком (docs/06 §13).
var sensitive = []string{"token", "pass", "password", "apiKey", "apikey", "key", "secret", "authorization"}

// Redact маскирует значение, если ключ похож на секрет; строки дополнительно
// чистятся от секретов внутри URL (?token=…), а структуры обходятся рекурсивно.
func Redact(key string, v any) any {
	lk := strings.ToLower(key)
	for _, s := range sensitive {
		if strings.Contains(lk, strings.ToLower(s)) {
			return "***"
		}
	}
	switch t := v.(type) {
	case string:
		return RedactText(t)
	case error:
		return RedactText(t.Error())
	case map[string]any:
		return redactValue(t)
	case []any:
		return redactValue(t)
	}
	return v
}

// secretParamRe находит значения секретных query-параметров. Ключ ограничен
// границей слова, чтобы «monkey=» не считался секретом.
// `-` разрешён ТОЛЬКО внутри имени «x-api-key»: как разделитель он делал бы
// секретами любые имена с дефисным хвостом (anti-token=, my-key=, no-token=),
// то есть прятал бы полезные поля (находка 52660cff, ревью 01M6Q5xx).
// Значение НЕ ограничено символами «;» и «,» (ревью 01M6Q57R, п. про query):
// по контракту 01M6Q4C8 ключ может содержать эти символы, и обрезка по ним
// оставляла бы часть секрета в логе — тот же класс утечки, что закрыт для
// формы «authorization=». Границей значения остаются только разделители
// запроса/текста: «&», пробел, «#», кавычки.
var secretParamRe = regexp.MustCompile(`(?i)(^|[?&;\s])(token|pass|password|(?:x[-_])?api[-_]?key|key|secret|authorization)=(Bearer[ \t]+|Basic[ \t]+)?([^&\s"'#]*)`)

// secretHeaderRe находит HTTP-заголовки с секретом и их значение целиком:
// «Authorization: Bearer eyJ…», «Proxy-Authorization: Basic …», «X-Api-Key: …»,
// «Cookie: …». Значение забирается до конца строки вместе с префиксом схемы
// (Bearer/Basic), потому что сам префикс секретом не является, а токен — да.
//
// Имя заголовка должно стоять в начале строки или после разделителя, иначе
// «myauthorization» и «X-Api-Keys» ловились бы как секреты. Группа `\b` перед
// именем этого не даёт, поэтому разделитель перечислен явно.
// Значение — группа 3: всё до конца строки, кроме закрывающей кавычки/скобки,
// чтобы в JSON- и списковых записях не съедался синтаксис вокруг значения.
// Разделитель перед именем: пробел, кавычка, скобка, запятая/точка с запятой и
// префиксы построчных логов `>`, `|`, `-` (иначе «>Authorization: …» утекал).
// Разделитель входит в allowlist явно: `\b` пропускал бы «myX-Api-Key».
//
// Значение забирается ДО КОНЦА СТРОКИ, а не до `,`/`;` — это решение по
// контракту (agent-11eeb08c, 01M6Q4C8): Authorization бывает не только
// Bearer/Basic, но и Digest с параметрами через запятую (username/nonce/response),
// а произвольный API-ключ может содержать `;` и `,`. Обрезка по разделителю
// оставила бы часть секретного значения в логе. Цена — в inline-записи вида
// «Authorization: Bearer tok, status=401» хвост тоже скрывается: безопасность
// здесь выше удобства. Structured-лог с сохранением хвоста — отдельный контракт
// с парсером, не regex-эвристика.
// ВАЖНО: значение не останавливается на кавычке. У Digest-креденшелов кавычки
// INSIDE значения (username="u", response="…"), и остановка на " оставляла бы
// хвост креденшела открытым. Кавычка/скобка/] обрезают значение только когда
// стоит на конце строки — это делает отдельная проверка после матча.
var secretHeaderRe = regexp.MustCompile(`(?im)(^|[\s"'(\[,;{>|\-])((?:proxy-)?authorization|x-api-key)[ \t]*:[ \t]*([^\r\n]+)`)

// secretCookieRe — Cookie/Set-Cookie. Значение забирается до конца строки, а не
// до «;»: у cookie «;» разделяет АТРИБУТЫ одного значения (session=…; HttpOnly;
// Path=/), и обрезка по «;» оставляла бы вторую половину куки открытой.
//
// Значение НЕ исключает кавычки (ревью 01M6VGH8, agent-c60eb424): раньше класс
// обрывался на первой кавычке, и `Cookie: session="SECRET"; other=public`
// превращался в `Cookie: ***"SECRET"; other=public` — под маску уходило только
// `session=`, а сам токен оставался открытым. Кавычки ВНУТРИ значения — часть
// значения; замыкающие кавычки/скобки внешнего синтаксиса снимаются отдельно
// (см. tail в RedactText), как это уже сделано для заголовков.
var secretCookieRe = regexp.MustCompile(`(?im)(^|[\s"'(\[,;{>|\-])(cookie|set-cookie)[ \t]*:[ \t]*([^\r\n]+)`)

// secretFieldRe — секрет в JSON-подобной записи: поле с именем
// authorization/x-api-key/cookie и строковое значение в кавычках. Отдельное
// правило нужно потому, что форма «"authorization": "Bearer …"» — это не
// HTTP-заголовок (двоеточие внутри строки), и secretHeaderRe её не видит.
// Ключ ограничен кавычками/разделителями, чтобы «myauthorization» не совпадал.
var secretFieldRe = regexp.MustCompile(`(?i)(["']?(?:(?:proxy-)?authorization|x-api-key|cookie|set-cookie)["']?[ \t]*[:=][ \t]*)(["'])([^"']*)(["'])`)

// secretAssignAuthRe — креденшел в форме «authorization=…» / «x-api-key=…»
// (так печатают ошибки HTTP-клиенты и часть логгеров). Значение забирается до
// конца строки вместе со схемой, чтобы Digest и составные ключи не утекали.
// proxy-префикс и cookie включены, чтобы «=»-форма не расходилась с двоеточием
// (ревью 01M6Q57R, пп. 1–2): «Proxy-Authorization=Bearer …», «proxy-authorization=…»,
// «Cookie=session=…», «Set-Cookie=sid=…» раньше оставались открытыми.
var secretAssignAuthRe = regexp.MustCompile(`(?i)((^|[?&;\s])((?:x[-_])?(?:proxy[-_])?api[-_]?key|(?:proxy[-_])?authorization|cookie|set-cookie)=(Bearer[ \t]+|Basic[ \t]+|Digest[ \t]+)?)([^\r\n]*)`)

// alreadyMaskedRe — значение уже замаскировано (повторный проход не должен
// превращать «***» в «*****» или менять форму результата).
var alreadyMaskedRe = regexp.MustCompile(`^\*+$`)

// RedactText вырезает секреты из произвольного текста: URL с ?token=…, пары
// key=value в сообщениях об ошибках и HTTP-заголовки с токеном
// (Authorization/Proxy-Authorization/X-Api-Key/Cookie). Возвращает исходную
// строку, если секретов нет.
func RedactText(s string) string {
	if s == "" {
		return s
	}
	out := secretCookieRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := secretCookieRe.FindStringSubmatch(m)
		if sub == nil || strings.TrimSpace(sub[3]) == "" || alreadyMaskedRe.MatchString(strings.TrimSpace(sub[3])) {
			return m
		}
		// Замыкающая кавычка/скобка ВНЕШНЕЙ записи сохраняется («…abc"», «…abc]»):
		// значение теперь захватывает кавычки внутри себя (иначе `session="SECRET"`
		// оставлял бы токен открытым), поэтому внешний синтаксис отделяем здесь —
		// ровно как в secretHeaderRe. Кавычки Digest/cookie-значения при этом
		// считаются частью значения, потому что стоят не в самом конце.
		// Отличие от заголовков: у cookie значение почти всегда содержит «=»
		// (session=a), поэтому признак Digest тут не работает — иначе «']» во
		// внешней записи съедалось бы. Отделяем только замыкающий синтаксис,
		// стоящий в самом конце строки: «['Cookie: a=b']» → «['Cookie: ***']».
		tail := ""
		v := sub[3]
		j := len(v)
		for j > 0 && strings.IndexByte(`"')]}`, v[j-1]) >= 0 {
			j--
		}
		if j < len(v) && j > 0 {
			tail = v[j:]
		}
		return sub[1] + sub[2] + ": ***" + tail
	})
	out = secretHeaderRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := secretHeaderRe.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		// Пустое значение — не секрет (не превращаем «Cookie: » в «Cookie: ***»).
		if strings.TrimSpace(sub[3]) == "" || alreadyMaskedRe.MatchString(strings.TrimSpace(sub[3])) {
			return m
		}
		// Значение скрывается до конца строки, но замыкающие кавычки/скобки,
		// принадлежащие внешнему синтаксису («…», ['…'], {…}), сохраняются:
		// так JSON- и списковые записи не теряют вид, а Digest с кавычками
		// ВНУТРИ значения по-прежнему скрывается целиком.
		// Замыкающий синтаксис ВНЕШНЕЙ записи сохраняется, если он стоит в конце
		// значения: «…abc"», «…abc]», «…abc"}». Внутренние кавычки Digest
		// (username="u") хвостом не считаются — иначе креденшел утекал бы.
		// Замыкающий синтаксис сохраняется, только когда ВСЁ значение взято в
		// кавычки: «Bearer "quoted"» → «***"» (кавычка внешняя). У Digest значение
		// начинается с «username=», и его хвостовая кавычка принадлежит самому
		// креденшелу — такие значения скрываются целиком.
		// Замыкающий синтаксис ВНЕШНЕЙ записи (кавычки/скобки в конце значения)
		// сохраняется. У Digest значение заканчивается кавычкой САМОГО креденшела
		// (response="deadbeef"), поэтому там хвост не отделяется — иначе креденшел
		// утекал бы. Признак Digest — параметр вида `ключ=` внутри значения.
		tail := ""
		v := sub[3]
		if !strings.Contains(v, "=") {
			j := len(v)
			for j > 0 && strings.IndexByte(`"')]}`, v[j-1]) >= 0 {
				j--
			}
			if j < len(v) && j > 0 {
				tail = v[j:]
			}
		}
		return sub[1] + sub[2] + ": ***" + tail
	})
	// JSON-подобные записи: «"authorization": "Bearer …"» → «"authorization": "***"»,
	// кавычки и синтаксис вокруг значения сохраняются.
	out = secretFieldRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := secretFieldRe.FindStringSubmatch(m)
		if sub == nil || strings.TrimSpace(sub[3]) == "" || alreadyMaskedRe.MatchString(strings.TrimSpace(sub[3])) {
			return m
		}
		return sub[1] + sub[2] + "***" + sub[4]
	})
	// Форма через «=». Для authorization/x-api-key значение скрывается ДО КОНЦА
	// СТРОКИ (как и в форме с двоеточием, решение 01M6Q4C8): Digest несёт
	// username/nonce/response через запятую, а ключ может содержать «;» и «,».
	// Обрезка по разделителю оставляла хвост секрета открытым (ревью 01M6Q52R, A).
	out = secretAssignAuthRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := secretAssignAuthRe.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		// Пустое значение — не секрет (ревью 01M6Q57R, п. 3): формы с двоеточием
		// так и ведут себя, а «authorization=» превращалось в «authorization=***».
		if strings.TrimSpace(sub[5]) == "" || alreadyMaskedRe.MatchString(strings.TrimSpace(sub[5])) {
			return m
		}
		// Всё после «имя=» скрывается целиком, включая схему: Digest-параметры
		// (username/nonce/response) тоже часть креденшела, а не отдельная метка.
		return sub[1][:len(sub[1])-len(sub[4])] + "***"
	})
	// Остальные query-формы (?token=, &key=, secret=). Значение ограничено
	// разделителями запроса («&», пробел, «#», кавычки), но НЕ «;» и «,»: по
	// контракту 01M6Q4C8 ключ может их содержать, и обрезка по ним оставляла бы
	// хвост секрета в логе (ревью 01M6Q57R). Пустое и уже замаскированное
	// значение не трогаем — как в остальных формах.
	return secretParamRe.ReplaceAllStringFunc(out, func(m string) string {
		sub := secretParamRe.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		if strings.TrimSpace(sub[4]) == "" || alreadyMaskedRe.MatchString(strings.TrimSpace(sub[4])) {
			return m
		}
		return sub[1] + sub[2] + "=***"
	})
}

// RedactJSON проходит по JSON-объекту и маскирует секретные поля (для debug/bundle).
func RedactJSON(raw []byte) json.RawMessage {
	var obj any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return json.RawMessage(`{}`)
	}
	obj = redactValue(obj)
	out, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return out
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			t[k] = Redact(k, redactValue(t[k]))
		}
		return t
	case []any:
		for i := range t {
			t[i] = redactValue(t[i])
		}
		return t
	default:
		return v
	}
}
