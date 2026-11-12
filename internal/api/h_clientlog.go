package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	logutil "orc/internal/log"
)

// clientLogPath — путь журнала ТВ-клиента.
//
// Константа, а не литерал в мидлвари: журнал принимается и без токена (см.
// authMW), и это решение должно читаться как исключение с объяснением, а не
// как случайно забытая проверка.
const clientLogPath = "/api/v1/client-log"

const (
	// clientLogRing — сколько последних сообщений держим в памяти. Телевизор
	// присылает 2-3 сообщения за запуск, панель показывает их без чтения файлов.
	clientLogRing = 50
	// clientLogBody — предел тела запроса: сообщение клиента не может быть
	// каналом для заливки мегабайтов в память сервера.
	clientLogBody = 16 << 10
	// clientLogPerMin — сколько сообщений принимаем с одного адреса в минуту.
	// Защита от «клиент в цикле перезапускается» и от чужого спама в журнал.
	clientLogPerMin = 30
	// clientLogMaxIPs — верхний потолок уникальных адресов в карте лимитера,
	// чтобы при переборе IP карта rates не росла бесконечно.
	clientLogMaxIPs = 256
	// clientLogDetail — сколько символов текста причины храним.
	clientLogDetail = 4000
)

// clientLogStore — кольцевой буфер сообщений клиента ТВ плюс ограничитель частоты.
type clientLogStore struct {
	mu      sync.Mutex
	entries []ClientLogEntryDTO
	rates   map[string]*clientLogRate
	lastAt  time.Time
}

type clientLogRate struct {
	window time.Time
	count  int
}

func newClientLogStore() *clientLogStore {
	return &clientLogStore{
		entries: make([]ClientLogEntryDTO, 0, clientLogRing),
		rates:   make(map[string]*clientLogRate),
	}
}

// add кладёт сообщение в кольцо. false — сработал ограничитель частоты.
func (s *clientLogStore) add(e ClientLogEntryDTO) bool {
	if s == nil {
		return false
	}
	now := e.Time
	if now.IsZero() {
		now = time.Now().UTC()
		e.Time = now
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for ip, rt := range s.rates {
		if rt == nil || now.Sub(rt.window) >= time.Minute {
			delete(s.rates, ip)
		}
	}
	rate := s.rates[e.Client]
	if rate == nil {
		if len(s.rates) >= clientLogMaxIPs {
			var oldestIP string
			var oldestAt time.Time
			for ip, rt := range s.rates {
				if oldestIP == "" || rt.window.Before(oldestAt) {
					oldestIP = ip
					oldestAt = rt.window
				}
			}
			if oldestIP != "" {
				delete(s.rates, oldestIP)
			}
		}
		rate = &clientLogRate{window: now}
		s.rates[e.Client] = rate
	}
	if rate.count >= clientLogPerMin {
		return false
	}
	rate.count++
	s.entries = append(s.entries, e)
	if len(s.entries) > clientLogRing {
		s.entries = s.entries[len(s.entries)-clientLogRing:]
	}
	s.lastAt = now
	return true
}

func (s *clientLogStore) list() []ClientLogEntryDTO {
	if s == nil {
		return []ClientLogEntryDTO{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ClientLogEntryDTO, len(s.entries))
	copy(out, s.entries)
	return out
}

func (s *clientLogStore) last() (time.Time, bool) {
	if s == nil {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastAt.IsZero() {
		return time.Time{}, false
	}
	return s.lastAt, true
}

// handleClientLogPost — POST /api/v1/client-log (docs/08 §8.2).
//
// Зачем: у телевизора нет консоли. Любая ошибка старта (не загрузился модуль,
// пустой экран, недоступный orc, неверный токен) раньше умирала на ТВ, и на ПК
// о ней не оставалось ничего. Теперь причина приезжает сюда и попадает и в
// журнал orc, и в панель: человек видит на ПК то, что происходит на ТВ.
//
// Токен не требуется — сообщение о падении часто и есть сообщение о неверном
// токене. Ограничения: тело 16 КиБ, не больше 30 сообщений в минуту с адреса,
// в журнал пишется только текст причины (никаких секретов клиент не отправляет,
// а сервер дополнительно не логирует заголовки).
func (s *Server) handleClientLogPost(w http.ResponseWriter, r *http.Request) {
	var req ClientLogEntry
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, clientLogBody))
	// Без DisallowUnknownFields: поле, добавленное в клиенте будущей версии, не
	// должно превращать сообщение об ошибке в ещё одну ошибку.
	if err := dec.Decode(&req); err != nil {
		s.writeError(w, r, errBadRequest("некорректный JSON: %v", err))
		return
	}
	entry := ClientLogEntryDTO{
		Time:    time.Now().UTC(),
		Stage:   cutText(req.Stage, 40),
		Message: safeDiagnosticText(cutText(req.Message, 500)),
		Detail:  safeStoredDiagnosticDetail(cutText(req.Detail, clientLogDetail)),
		Version: cutText(req.Version, 60),
		State:   cutText(req.State, 20),
		Env:     safeDiagnosticText(cutText(req.Env, 600)),
		Client:  remoteHost(r),
	}
	if entry.Message == "" && entry.Stage == "" && entry.Detail == "" {
		s.writeError(w, r, errBadRequest("пустое сообщение журнала (нужно field message или detail)"))
		return
	}
	if !s.clientLog.add(entry) {
		// Для клиента это не ошибка: журнал не должен мешать показу экрана.
		writeJSON(w, http.StatusAccepted, map[string]any{"stored": false, "reason": "слишком часто"})
		return
	}
	if s.d.Log != nil {
		attrs := []any{"stage", entry.Stage, "state", entry.State,
			"version", entry.Version, "client", entry.Client, "message", safeDiagnosticText(entry.Message)}
		if detail := safeClientLogDetail(entry.Detail); detail != "" {
			attrs = append(attrs, "detail", detail)
		}
		if strings.Contains(entry.Stage, "error") || strings.Contains(entry.Stage, "failed") || entry.Stage == "fail" {
			s.d.Log.Warn("сообщение клиента ТВ", attrs...)
		} else {
			s.d.Log.Info("сообщение клиента ТВ", attrs...)
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"stored": true})
}

// handleClientLogGet — GET /api/v1/client-log: последние сообщения клиента ТВ.
//
// Это ответ на «на телевизоре пустой экран, а что случилось — неизвестно»:
// панель (web/app.js) и оператор читают этот список с ПК.
func (s *Server) handleClientLogGet(w http.ResponseWriter, r *http.Request) {
	resp := ClientLogResponse{Entries: s.clientLog.list()}
	if at, ok := s.clientLog.last(); ok {
		resp.LastAt = &at
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleWSEvents — совместимость со старыми клиентами.
//
// Панель и клиент сборок ≤1.0.0 опрашивают этот путь каждые 3-5 секунд и
// получали 404: за сутки в журнале orc накапливалось ~8 800 строк «http 404».
// Событий у сервера нет — отдаём пустой список и подсказку, где смотреть
// состояние клиента. Маршрут можно удалить, когда все сборки обновятся.
func (s *Server) handleWSEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"events": []any{},
		"note":   "живых событий нет; журнал клиента ТВ — " + clientLogPath,
	})
}

// Сетевые адреса в диагностике оставляем без query и userinfo: токен может быть
// частью URL, а клиентские строки не считаются доверенными.
var diagnosticURLPattern = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
var diagnosticSecretPattern = regexp.MustCompile(`(?i)(^|[?&\s])(?:token|auth|password|key|secret)=[^&#\s"'<>]*`)

func safeDiagnosticText(text string) string {
	text = diagnosticURLPattern.ReplaceAllStringFunc(text, func(raw string) string {
		if i := strings.IndexAny(raw, "?#"); i >= 0 {
			raw = raw[:i]
		}
		if scheme := strings.Index(raw, "://"); scheme >= 0 {
			hostStart := scheme + 3
			if at := strings.Index(raw[hostStart:], "@"); at >= 0 {
				raw = raw[:hostStart] + raw[hostStart+at+1:]
			}
		}
		return raw
	})
	return diagnosticSecretPattern.ReplaceAllString(text, "***")
}

func sanitizeDiagnosticValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			typed[key] = sanitizeDiagnosticValue(item)
		}
		return typed
	case []any:
		for i, item := range typed {
			typed[i] = sanitizeDiagnosticValue(item)
		}
		return typed
	case string:
		return safeDiagnosticText(typed)
	default:
		return value
	}
}

// safeStoredDiagnosticDetail сохраняет обычные boot-подробности как текст, но
// рекурсивно редактирует секреты в JSON-деталях.
func safeStoredDiagnosticDetail(detail string) string {
	detail = safeDiagnosticText(detail)
	if json.Valid([]byte(detail)) {
		return safeClientLogDetail(detail)
	}
	return detail
}

// safeClientLogDetail возвращает только безопасный JSON для постоянного журнала.
func safeClientLogDetail(detail string) string {
	raw := []byte(strings.TrimSpace(detail))
	if len(raw) == 0 || !json.Valid(raw) {
		return ""
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	clean, err := json.Marshal(sanitizeDiagnosticValue(value))
	if err != nil {
		return ""
	}
	return string(logutil.RedactJSON(clean))
}

func safeDiagnosticJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return safeClientLogDetail(string(raw))
}

// cutText обрезает строку до n символов, не разрезая UTF-8 посередине.
func cutText(s string, n int) string {
	s = strings.TrimSpace(s)
	if n <= 0 || len(s) <= n {
		return s
	}
	/* Режем по границе руны: прежняя проверка смотрела только последний байт и
	   обрывала строку на НАЧАЛЬНОМ байте последовательности. «яяя» (по 2 байта),
	   n=3 давало "\xd1\x8f\xd1…" — битый UTF-8 в журнале клиента ТВ, из-за
	   которого морда показывала ромбики вместо сообщения об ошибке. */
	cut := s[:n]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + "…"
}
