package api

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// authMW — проверка токена (docs/08 §1.1).
//
// Правила:
//   - GET /api/v1/health — без токена (нужен клиенту до ввода токена в настройках);
//   - остальное — Authorization: Bearer <token>, сравнение постоянным временем;
//   - при allowLanOnly=true пускаем только приватные адреса (ТВ, телефон, ПК в своей LAN).
func (s *Server) authMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/api/v1/health" {
			// Health доступен без токена, но не из внешней сети: снаружи он
			// превращался в бесплатный пробник «есть ли orc» и дергал TorrServer
			// на каждый запрос (ревью 2026-10-29, C16).
			if !s.clientAllowed(r) {
				s.writeError(w, r, &apiError{Status: http.StatusUnauthorized, Code: CodeAuthFailed,
					Message: "доступ разрешён только из локальной сети (auth.allowLanOnly)"})
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(path, "/api/") {
			// Статика веб-морды сама покажет форму ввода токена.
			next.ServeHTTP(w, r)
			return
		}
		if !s.clientAllowed(r) {
			s.writeError(w, r, &apiError{Status: http.StatusUnauthorized, Code: CodeAuthFailed,
				Message: "доступ разрешён только из локальной сети (auth.allowLanOnly)"})
			return
		}
		// Журнал клиента ТВ принимается и без токена (docs/08 §1.1): сообщение о
		// падении часто И ЕСТЬ сообщение о неверном токене, и требовать токен здесь
		// значит никогда не узнать причину с телевизора. Защита — не токен, а
		// пределы: тело 16 КиБ, ≤30 сообщений в минуту с адреса, запись только в
		// журнал/кольцевой буфер, чтение (GET) — по токену.
		if r.Method == http.MethodPost && path == clientLogPath {
			next.ServeHTTP(w, r)
			return
		}
		if !s.d.Cfg.AuthRequired() {
			next.ServeHTTP(w, r)
			return
		}
		want := s.d.Cfg.Token()
		// Пустой токен при включённой авторизации — «не настроено», а не «пускать
		// всех»: иначе окно ротации или потерянный токен открывали API.
		if want == "" {
			s.writeError(w, r, &apiError{Status: http.StatusUnauthorized, Code: CodeAuthFailed,
				Message: "токен не настроен на сервере"})
			return
		}
		got := bearer(r)
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			s.writeError(w, r, &apiError{Status: http.StatusUnauthorized, Code: CodeAuthFailed,
				Message: "неверный или отсутствующий токен"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	// AVPlay, <img> и background-image не умеют заголовки: для медиа-путей (поток,
	// постер, субтитры, Range-файл) разрешаем токен в query. Для остального API —
	// только заголовок, иначе токен утекает в историю браузера и в Referer
	// (ревью 10, п.8.2).
	if r.Method == http.MethodGet && isMediaPath(r.URL.Path) {
		return strings.TrimSpace(r.URL.Query().Get("token"))
	}
	return ""
}

// isMediaPath — пути, которые открывает сам плеер/WebView, без возможности задать
// заголовок Authorization.
func isMediaPath(p string) bool {
	for _, prefix := range []string{"/api/v1/hls/", "/api/v1/subs/", "/api/v1/art/", "/api/v1/file/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// clientAllowed проверяет, что клиент — из локальной сети (когда включён allowLanOnly).
func (s *Server) clientAllowed(r *http.Request) bool {
	if !s.d.Cfg.AllowLanOnly() {
		return true
	}
	host := remoteHost(r)
	if host == "" {
		return true // unix-сокет/тесты
	}
	ip := net.ParseIP(host)
	if !isLANIP(ip) {
		return false
	}
	// Если запрос пришёл через локальный reverse-proxy на самом ПК (127.0.0.1 / ::1)
	// и несёт X-Forwarded-For / X-Real-IP, проверяем, что все адреса цепочки тоже
	// принадлежат LAN/loopback — иначе прокси открывал бы allowLanOnly наружу.
	// При не-loopback RemoteAddr заголовкам X-Forwarded-For не доверяем вовсе (C02).
	if ip.IsLoopback() {
		for _, xff := range r.Header.Values("X-Forwarded-For") {
			for _, part := range strings.Split(xff, ",") {
				cand := strings.TrimSpace(part)
				if cand == "" {
					continue
				}
				if !isLANIP(net.ParseIP(cand)) {
					return false
				}
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if !isLANIP(net.ParseIP(xri)) {
				return false
			}
		}
	}
	return true
}

func isLANIP(ip net.IP) bool {
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

func remoteHost(r *http.Request) string {
	addr := r.RemoteAddr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

// corsMW — веб-морда открывается с того же хоста, но во время разработки бывает отдельный порт.
func (s *Server) corsMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && isLocalOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Max-Age", "600")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLocalOrigin(origin string) bool {
	host := strings.TrimPrefix(strings.TrimPrefix(origin, "http://"), "https://")
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return host == "localhost"
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

// logMW пишет запросы в лог (без токенов) и считает метрики.
func (s *Server) logMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&s.requests, 1)
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if s.d.Log == nil {
			return
		}
		dur := time.Since(start)
		// В лог не попадают query-параметры (там может быть token).
		// Long-poll команд ТВ держится десятки секунд by design — иначе каждая
		// его итерация выглядела бы «медленным запросом» и прятала настоящие.
		slowOK := r.URL.Path != "/api/v1/tv/commands"
		if r.URL.Path == "/api/v1/health" || (dur > 2*time.Second && slowOK) || rec.status >= 400 {
			s.d.Log.Info("http",
				"method", r.Method, "path", r.URL.Path, "status", rec.status,
				"ms", dur.Milliseconds(), "client", remoteHost(r))
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// recoverMW не даёт панике обработчика уронить orc (ТВ получит 500 INTERNAL, служба выживет).
func (s *Server) recoverMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.bumpErrors()
				if s.d.Log != nil {
					s.d.Log.Error("паника в обработчике", "path", r.URL.Path, "panic", rec)
				}
				writeJSON(w, http.StatusInternalServerError, errorResponse{Error: errorBody{
					Code: CodeInternal, Message: "внутренняя ошибка сервера (см. logs/orc-*.log)"}})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) bumpErrors() { atomic.AddInt64(&s.errors, 1) }
