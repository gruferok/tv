package api

import (
	"context"
	"strconv"
	"strings"

	"orc/internal/browser"
	"orc/internal/fsmedia"
	"orc/internal/store"
	"orc/internal/torrent"
)

// registerTorrentSource заводит в каталоге запись для выбранного файла раздачи.
//
// Зачем: история и «Продолжить» строятся по media_item_id (docs/06 §4). Торрент-сессии
// раньше писались с пустым media_item_id, поэтому SQL с условием
// `WHERE media_item_id<>”` их отбрасывал, и после просмотра фильма с торрента
// «История» оставалась пустой — ровно то, что видел заказчик на ТВ.
//
// Идентификаторы детерминированы (hash от «torrent|hash|fileIndex»): повторный
// просмотр того же файла обновляет ту же запись, а не создаёт дубликат.
// Возвращает пустые строки, если хранилище недоступно — воспроизведение из-за
// этого ломаться не должно.
func (s *Server) registerTorrentSource(ctx context.Context, info torrent.Info, fileID int) (mediaID, sourceID string) {
	if s.d.Store == nil || fileID <= 0 {
		// fileIndex=0 у TorrServer — «файл не выбран»: такую запись нельзя
		// возобновить, поэтому в каталог её не пишем вовсе.
		return "", ""
	}
	file := torrent.FileInfo{}
	found := false
	for _, f := range info.Files {
		if f.ID == fileID {
			file = f
			found = true
			break
		}
	}
	if !found && len(info.Files) > 0 {
		file = info.Files[0]
	}
	name := file.Path
	if name == "" {
		name = info.Title
	}
	title, year := fsmedia.ParseName(name)
	if strings.TrimSpace(title) == "" {
		title = info.Title
	}

	key := "torrent|" + strings.ToLower(info.Hash) + "|" + strconv.Itoa(fileID)
	mediaID = fsmedia.HashID("m", key)
	sourceID = fsmedia.HashID("t", key)

	item := store.MediaItem{ID: mediaID, Kind: "movie", Title: title, Year: year}
	src := store.MediaSource{
		ID: sourceID, MediaItemID: mediaID, Type: "torrent", Path: name,
		Size: file.Size, TorrentHash: strings.ToLower(info.Hash), FileIndex: file.ID,
		Container: strings.ToLower(extOf(name)),
	}
	if err := s.d.Store.Media.UpsertBatch(ctx, []store.MediaItem{item}, []store.MediaSource{src}); err != nil {
		if s.d.Log != nil {
			s.d.Log.Warn("не удалось записать источник раздачи в каталог",
				"hash", info.Hash, "fileId", fileID, "err", err.Error())
		}
		return "", ""
	}
	return mediaID, sourceID
}

// registerOnlineSource сохраняет открытый онлайн-источник в каталоге, чтобы
// история и «Продолжить просмотр» возобновляли страницу с нужной секунды (docs/12 §7).
func (s *Server) registerOnlineSource(ctx context.Context, snap browser.TabSnapshot, cand browser.StreamCandidate) (mediaID, sourceID string) {
	if s.d.Store == nil || strings.TrimSpace(snap.URL) == "" {
		return "", ""
	}
	cleanURL := strings.TrimSpace(snap.URL)
	title := strings.TrimSpace(snap.Title)
	if title == "" {
		title = cleanURL
	}
	key := "online|" + cleanURL
	mediaID = fsmedia.HashID("m", key)
	sourceID = fsmedia.HashID("o", key)

	item := store.MediaItem{
		ID:          mediaID,
		Kind:        "movie",
		Title:       title,
		DurationSec: int(snap.DurationSec),
	}
	src := store.MediaSource{
		ID:          sourceID,
		MediaItemID: mediaID,
		Type:        "online",
		Path:        cleanURL,
		Container:   cand.Kind,
		Width:       cand.Width,
		Height:      cand.Height,
		BitrateKbps: cand.Bandwidth / 1000,
	}
	if err := s.d.Store.Media.UpsertBatch(ctx, []store.MediaItem{item}, []store.MediaSource{src}); err != nil {
		if s.d.Log != nil {
			s.d.Log.Warn("не удалось записать онлайн-источник в каталог", "url", cleanURL, "err", err.Error())
		}
		return "", ""
	}
	return mediaID, sourceID
}

// extOf — расширение файла внутри раздачи (пути там всегда со «/»).
func extOf(path string) string {
	if i := strings.LastIndexByte(path, '.'); i >= 0 && i < len(path)-1 {
		if j := strings.LastIndexByte(path, '/'); j < i {
			return path[i:]
		}
	}
	return ""
}
