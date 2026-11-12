package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"orc/internal/config"
	"orc/internal/torrent"
)

// handleRotateToken — POST /api/v1/auth/token/rotate.
//
// Токен меняется по кнопке в веб-морде: после этого ТВ нужно один раз ввести новый токен.
// Возвращаем новый токен один раз в ответе (в логи он не попадает).
func (s *Server) handleRotateToken(w http.ResponseWriter, r *http.Request) {
	cfg := s.d.Cfg
	// Новый токен готовим ДО изменения конфига: обнуление Token перед генерацией
	// оставляло окно, в котором пустой токен означал «авторизация выключена».
	token, err := config.NewToken()
	if err != nil {
		s.writeError(w, r, errInternal(err))
		return
	}
	cfg.Begin()
	defer cfg.End()
	old := cfg.Token()
	cfg.SetToken(token)
	if err := cfg.SaveLocked(cfg.Path); err != nil {
		// Без отката клиент получил бы 500 и старый токен, а сервер — новый:
		// ТВ/панель ловили 401 до перезапуска orc.
		cfg.SetToken(old)
		s.writeError(w, r, errInternal(err))
		return
	}
	if s.d.Log != nil {
		// В лог — только факт смены, сам токен не пишем.
		s.d.Log.Warn("токен доступа перегенерирован через веб-морду")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token": token,
		"note":  "введите новый токен в настройках приложения на ТВ (Настройки → Сервер → Токен)",
	})
}

// handleLogs — GET /api/v1/logs?tail=200&level=warn: хвост логов для админки.
// Фильтр level применяется до ограничения tail: tail=N возвращает последние N
// записей подходящего уровня из доступного кольца, а не фильтрует последние N
// записей вообще.
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	tail := queryInt(r, "tail", 200, 1, 500)
	level := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("level")))
	entries := []LogEntryDTO{}
	if s.d.Log != nil {
		for _, e := range s.d.Log.Recent(0) {
			if level != "" && !strings.EqualFold(e.Level, level) {
				continue
			}
			entries = append(entries, LogEntryDTO{Time: e.Time, Level: e.Level, Msg: e.Msg, Attrs: e.Attrs})
		}
	}
	if len(entries) > tail {
		entries = entries[len(entries)-tail:]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": entries,
		"file":    s.d.LogFilePath(),
	})
}

// handleTorrentUpload — POST /api/v1/torrents/upload: загрузка .torrent-файла (multipart).
func (s *Server) handleTorrentUpload(w http.ResponseWriter, r *http.Request) {
	if s.d.Torrent == nil {
		s.writeError(w, r, &apiError{Status: http.StatusServiceUnavailable, Code: CodeUpstreamDown,
			Message: "торрент-мотор не сконфигурирован"})
		return
	}
	const maxTorrentBytes = 8 << 20
	const maxMultipartOverhead = 64 << 10
	// Жёстко ограничиваем всё тело запроса ДО ParseMultipartForm, чтобы многогигабайтный
	// поток не проливался во временный файл на диск (#28).
	r.Body = http.MaxBytesReader(w, r.Body, maxTorrentBytes+maxMultipartOverhead)
	if err := r.ParseMultipartForm(maxTorrentBytes); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.writeError(w, r, &apiError{Status: http.StatusRequestEntityTooLarge, Code: CodeBadRequest,
				Message: "файл .torrent больше 8 МБ — такой торрент не поддерживается"})
			return
		}
		s.writeError(w, r, errBadRequest("не удалось разобрать multipart: %v", err))
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		s.writeError(w, r, errBadRequest("нужно поле file с .torrent-файлом"))
		return
	}
	defer func() { _ = file.Close() }()
	if !strings.HasSuffix(strings.ToLower(header.Filename), ".torrent") {
		s.writeError(w, r, errBadRequest("ожидается файл с расширением .torrent"))
		return
	}
	// Читаем с запасом +1 байт: так видно, что файл больше лимита, и вместо
	// молчаливого обрезания (битый .torrent) отдаём 413 (ревью 10, п.3.5).
	data, err := io.ReadAll(io.LimitReader(file, maxTorrentBytes+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.writeError(w, r, &apiError{Status: http.StatusRequestEntityTooLarge, Code: CodeBadRequest,
				Message: "файл .torrent больше 8 МБ — такой торрент не поддерживается"})
			return
		}
		s.writeError(w, r, errInternal(err))
		return
	}
	if len(data) > maxTorrentBytes {
		s.writeError(w, r, &apiError{Status: http.StatusRequestEntityTooLarge, Code: CodeBadRequest,
			Message: "файл .torrent больше 8 МБ — такой торрент не поддерживается"})
		return
	}
	info, err := s.d.Torrent.AddFile(r.Context(), header.Filename, data)
	if err != nil && !errors.Is(err, torrent.ErrNotReady) {
		s.writeError(w, r, err)
		return
	}
	// Как и для magnet: добавленная раздача сразу начинает качаться (preload).
	s.startPreloadFor(r.Context(), info)
	status := http.StatusCreated
	if len(info.Files) == 0 {
		status = http.StatusAccepted
	}
	writeJSON(w, status, AddTorrentResponse{
		Hash: info.Hash, Title: info.Title, State: info.State, Progress: info.Progress,
		Files: len(info.Files), Ready: len(info.Files) > 0,
	})
}

// handleFavoritesGet — GET /api/v1/favorites: избранное (хранится в setting как JSON-массив).
func (s *Server) handleFavoritesGet(w http.ResponseWriter, r *http.Request) {
	s.favMu.Lock()
	raw, ok, err := s.d.Store.Settings.Get(r.Context(), "favorites")
	s.favMu.Unlock()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if !ok || raw == "" {
		raw = "[]"
	}
	// Не склеиваем JSON строками: битое значение в setting дало бы клиенту
	// синтаксически невалидный ответ, а writeJSON ещё и ставит Cache-Control
	// no-store (docs/08 §1.3). Ревью 10, п.3.3.
	items := []string{}
	if err := jsonUnmarshal(raw, &items); err != nil {
		if s.d.Log != nil {
			s.d.Log.Warn("избранное в setting не разобралось как JSON-массив", "err", err.Error())
		}
		items = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleFavoritesSet — POST /api/v1/favorites {mediaId, on}: добавить/убрать из избранного.
// Контракт из docs/08 §6: одна ручка на оба действия, ответ 204.
func (s *Server) handleFavoritesSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MediaID string `json:"mediaId"`
		On      bool   `json:"on"`
	}
	if err := decodeBody(w, r, &req); err != nil {
		s.writeError(w, r, err)
		return
	}
	if req.MediaID == "" {
		s.writeError(w, r, errBadRequest("нужно поле mediaId"))
		return
	}
	s.favMu.Lock()
	defer s.favMu.Unlock()
	list, err := s.favorites(r)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	next := make([]string, 0, len(list)+1)
	found := false
	for _, id := range list {
		if id == req.MediaID {
			found = true
			if !req.On {
				continue
			}
		}
		next = append(next, id)
	}
	if req.On && !found {
		next = append(next, req.MediaID)
	}
	if (req.On && found) || (!req.On && !found) {
		w.WriteHeader(http.StatusNoContent) // состояние уже такое, как просили — идемпотентно
		return
	}
	if err := s.saveFavorites(r, next); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) favorites(r *http.Request) ([]string, error) {
	raw, ok, err := s.d.Store.Settings.Get(r.Context(), "favorites")
	if err != nil {
		return nil, err
	}
	if !ok || raw == "" {
		return nil, nil
	}
	var list []string
	if err := jsonUnmarshal(raw, &list); err != nil {
		// Битое значение избранного не должно ломать API: считаем список пустым и пишем в лог.
		if s.d.Log != nil {
			s.d.Log.Warn("избранное повреждено, сбрасываю список", "err", err.Error())
		}
		return nil, nil
	}
	return list, nil
}

func (s *Server) saveFavorites(r *http.Request, list []string) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.d.Store.Settings.Set(r.Context(), "favorites", string(b))
}

func jsonUnmarshal(raw string, v any) error { return json.Unmarshal([]byte(raw), v) }
