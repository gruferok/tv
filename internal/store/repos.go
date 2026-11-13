package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ErrNotFound — объект не найден (API превращает это в 404 NOT_FOUND).
var ErrNotFound = errors.New("not found")

func iso(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	// RFC3339Nano, а не RFC3339: без долей секунды mtime из БД никогда не
	// совпадал с файловым временем, и каждый скан заново обрабатывал весь
	// каталог (ревью 2026-10-29, C09).
	return t.UTC().Format(time.RFC3339Nano)
}

// isoPtr — время-указатель в строку БД: nil и нулевое время дают "".
func isoPtr(t *time.Time) string {
	if t == nil || t.IsZero() {
		return ""
	}
	return iso(*t)
}

// parseISOPtr — обратное к isoPtr: пустая строка → nil (сессия ещё открыта).
func parseISOPtr(s string) *time.Time {
	if s == "" {
		return nil
	}
	t := parseISO(s)
	if t.IsZero() {
		return nil
	}
	return &t
}

func parseISO(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	// RFC3339Nano разбирает и старые записи без долей секунды.
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// ---------- media ----------

// MediaRepo — чтение и запись каталога.
type MediaRepo struct{ s *Store }

// UpsertItem создаёт или обновляет запись каталога по id.
func (r *MediaRepo) UpsertItem(ctx context.Context, m MediaItem) error {
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	m.UpdatedAt = time.Now().UTC()
	_, err := r.s.DB.ExecContext(ctx, `
INSERT INTO media_item(id,kind,title,orig_title,year,tmdb_id,imdb_id,overview,poster_local,backdrop_local,
                       duration_sec,rating,genres_json,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  kind=excluded.kind,
  title=CASE WHEN excluded.title<>'' THEN excluded.title ELSE title END,
  year=excluded.year,
  -- Обогащённые поля (TMDb/ffprobe) сканер не знает и передаёт NULL: COALESCE
  -- сохраняет ранее заполненные значения, иначе повторный скан стирал описание,
  -- постеры и длительность (ревью 2026-10-29, C09).
  orig_title=CASE WHEN excluded.orig_title<>'' THEN excluded.orig_title ELSE orig_title END,
  tmdb_id=CASE WHEN excluded.tmdb_id<>0 THEN excluded.tmdb_id ELSE tmdb_id END,
  imdb_id=CASE WHEN excluded.imdb_id<>'' THEN excluded.imdb_id ELSE imdb_id END,
  overview=CASE WHEN excluded.overview<>'' THEN excluded.overview ELSE overview END,
  poster_local=CASE WHEN excluded.poster_local<>'' THEN excluded.poster_local ELSE poster_local END,
  backdrop_local=CASE WHEN excluded.backdrop_local<>'' THEN excluded.backdrop_local ELSE backdrop_local END,
  duration_sec=CASE WHEN excluded.duration_sec<>0 THEN excluded.duration_sec ELSE duration_sec END,
  rating=CASE WHEN excluded.rating<>0 THEN excluded.rating ELSE rating END,
  genres_json=CASE WHEN excluded.genres_json<>'' THEN excluded.genres_json ELSE genres_json END,
  updated_at=excluded.updated_at`,
		m.ID, m.Kind, m.Title, m.OrigTitle, m.Year, nullInt(m.TMDBID), m.IMDBID, m.Overview,
		m.PosterLocal, m.BackdropLocal, m.DurationSec, m.Rating, m.GenresJSON,
		iso(m.CreatedAt), iso(m.UpdatedAt))
	return err
}

// Item возвращает запись каталога по id.
func (r *MediaRepo) Item(ctx context.Context, id string) (MediaItem, error) {
	row := r.s.DB.QueryRowContext(ctx, `
SELECT id,kind,title,COALESCE(orig_title,''),COALESCE(year,0),COALESCE(tmdb_id,0),COALESCE(imdb_id,''),
       COALESCE(overview,''),COALESCE(poster_local,''),COALESCE(backdrop_local,''),COALESCE(duration_sec,0),
       COALESCE(rating,0),COALESCE(genres_json,''),created_at,updated_at
FROM media_item WHERE id=?`, id)
	return scanItem(row)
}

// ByTMDBID ищет запись по идентификатору TMDB (для сопоставления при скане).
func (r *MediaRepo) ByTMDBID(ctx context.Context, kind string, tmdbID int) (MediaItem, error) {
	row := r.s.DB.QueryRowContext(ctx, `
SELECT id,kind,title,COALESCE(orig_title,''),COALESCE(year,0),COALESCE(tmdb_id,0),COALESCE(imdb_id,''),
       COALESCE(overview,''),COALESCE(poster_local,''),COALESCE(backdrop_local,''),COALESCE(duration_sec,0),
       COALESCE(rating,0),COALESCE(genres_json,''),created_at,updated_at
FROM media_item WHERE kind=? AND tmdb_id=? LIMIT 1`, kind, tmdbID)
	return scanItem(row)
}

// List отдаёт страницу каталога (сортировка — по дате обновления).
func (r *MediaRepo) List(ctx context.Context, kind string, limit, offset int) ([]MediaItem, error) {
	q := `SELECT id,kind,title,COALESCE(orig_title,''),COALESCE(year,0),COALESCE(tmdb_id,0),COALESCE(imdb_id,''),
       COALESCE(overview,''),COALESCE(poster_local,''),COALESCE(backdrop_local,''),COALESCE(duration_sec,0),
       COALESCE(rating,0),COALESCE(genres_json,''),created_at,updated_at
FROM media_item`
	args := []any{}
	if kind != "" {
		q += ` WHERE kind=?`
		args = append(args, kind)
	}
	q += ` ORDER BY updated_at DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := r.s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	return scanItems(rows)
}

// SearchItems ищет записи каталога по подстроке в title или orig_title без учёта регистра
// (включая кириллицу — сравнение в Go, так как встроенный LOWER() в SQLite без ICU только для ASCII).
func (r *MediaRepo) SearchItems(ctx context.Context, query, kind string, limit int) ([]MediaItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	items, err := r.List(ctx, kind, 2000, 0)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		if len(items) > limit {
			items = items[:limit]
		}
		return items, nil
	}
	out := make([]MediaItem, 0, limit)
	for _, m := range items {
		if strings.Contains(strings.ToLower(m.Title), q) ||
			strings.Contains(strings.ToLower(m.OrigTitle), q) {
			out = append(out, m)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// SearchFileSources ищет файловые источники по подстроке пути без учёта регистра (включая кириллицу).
func (r *MediaRepo) SearchFileSources(ctx context.Context, query string, limit int) ([]MediaSource, error) {
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	rows, err := r.s.DB.QueryContext(ctx, `
SELECT id,COALESCE(media_item_id,''),type,COALESCE(path,''),COALESCE(size,0),COALESCE(mtime,''),
       COALESCE(torrent_hash,''),COALESCE(file_index,0),COALESCE(container,''),COALESCE(vcodec,''),
       COALESCE(acodec,''),COALESCE(width,0),COALESCE(height,0),COALESCE(bitrate_kbps,0),
       COALESCE(audio_tracks_json,''),COALESCE(sub_tracks_json,''),COALESCE(hdr,''),COALESCE(missing,0)
FROM media_source WHERE type='file' AND missing=0 ORDER BY mtime DESC LIMIT 2000`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]MediaSource, 0, limit)
	for rows.Next() {
		src, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		if q == "" || strings.Contains(strings.ToLower(src.Path), q) {
			out = append(out, src)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, rows.Err()
}

// upsertSourceSQL — один и тот же оператор для одиночной и пакетной записи:
// источник идентифицируется по id, поэтому повторный скан обновляет строку,
// а не плодит дубликаты (docs/06 §4).
const upsertSourceSQL = `
INSERT INTO media_source(id,media_item_id,type,path,size,mtime,torrent_hash,file_index,container,vcodec,
                         acodec,width,height,bitrate_kbps,audio_tracks_json,sub_tracks_json,hdr,missing)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  media_item_id=excluded.media_item_id, type=excluded.type, path=excluded.path, size=excluded.size,
  mtime=excluded.mtime, torrent_hash=excluded.torrent_hash, file_index=excluded.file_index,
  container=excluded.container, missing=excluded.missing,
  -- Технические поля заполняет ffprobe, сканер передаёт пустые: не затираем их
  -- повторным сканом (ревью 2026-10-29, C09).
  vcodec=CASE WHEN excluded.vcodec<>'' THEN excluded.vcodec ELSE vcodec END,
  acodec=CASE WHEN excluded.acodec<>'' THEN excluded.acodec ELSE acodec END,
  width=CASE WHEN excluded.width<>0 THEN excluded.width ELSE width END,
  height=CASE WHEN excluded.height<>0 THEN excluded.height ELSE height END,
  bitrate_kbps=CASE WHEN excluded.bitrate_kbps<>0 THEN excluded.bitrate_kbps ELSE bitrate_kbps END,
  audio_tracks_json=CASE WHEN excluded.audio_tracks_json<>'' THEN excluded.audio_tracks_json ELSE audio_tracks_json END,
  sub_tracks_json=CASE WHEN excluded.sub_tracks_json<>'' THEN excluded.sub_tracks_json ELSE sub_tracks_json END,
  hdr=CASE WHEN excluded.hdr<>'' THEN excluded.hdr ELSE hdr END`

const upsertItemSQL = `
INSERT INTO media_item(id,kind,title,orig_title,year,tmdb_id,imdb_id,overview,poster_local,backdrop_local,
                       duration_sec,rating,genres_json,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET
  kind=excluded.kind,
  title=CASE WHEN excluded.title<>'' THEN excluded.title ELSE title END,
  year=excluded.year,
  -- Обогащённые поля (TMDb/ffprobe) сканер не знает и передаёт NULL: COALESCE
  -- сохраняет ранее заполненные значения, иначе повторный скан стирал описание,
  -- постеры и длительность (ревью 2026-10-29, C09).
  orig_title=CASE WHEN excluded.orig_title<>'' THEN excluded.orig_title ELSE orig_title END,
  tmdb_id=CASE WHEN excluded.tmdb_id<>0 THEN excluded.tmdb_id ELSE tmdb_id END,
  imdb_id=CASE WHEN excluded.imdb_id<>'' THEN excluded.imdb_id ELSE imdb_id END,
  overview=CASE WHEN excluded.overview<>'' THEN excluded.overview ELSE overview END,
  poster_local=CASE WHEN excluded.poster_local<>'' THEN excluded.poster_local ELSE poster_local END,
  backdrop_local=CASE WHEN excluded.backdrop_local<>'' THEN excluded.backdrop_local ELSE backdrop_local END,
  duration_sec=CASE WHEN excluded.duration_sec<>0 THEN excluded.duration_sec ELSE duration_sec END,
  rating=CASE WHEN excluded.rating<>0 THEN excluded.rating ELSE rating END,
  genres_json=CASE WHEN excluded.genres_json<>'' THEN excluded.genres_json ELSE genres_json END,
  updated_at=excluded.updated_at`

// AddSource добавляет источник к записи каталога (или обновляет существующий).
func (r *MediaRepo) AddSource(ctx context.Context, src MediaSource) error {
	if src.ID == "" {
		src.ID = NewID("f")
	}
	_, err := r.s.DB.ExecContext(ctx, upsertSourceSQL,
		src.ID, src.MediaItemID, src.Type, src.Path, src.Size, iso(src.MTime), src.TorrentHash, src.FileIndex,
		src.Container, src.VCodec, src.ACodec, src.Width, src.Height, src.BitrateKbps,
		src.AudioTracksJSON, src.SubTracksJSON, src.HDR, boolInt(src.Missing))
	return err
}

// UpsertBatch записывает записи каталога и их источники одной транзакцией.
//
// Нужен сканеру: на библиотеке в несколько тысяч файлов отдельные INSERT'ы
// (каждый со своей синхронизацией WAL) занимают минуты, а обрыв на середине
// оставляет каталог наполовину заполненным. Транзакция даёт «всё или ничего»
// и один fsync на пачку.
func (r *MediaRepo) UpsertBatch(ctx context.Context, items []MediaItem, sources []MediaSource) error {
	if len(items) == 0 && len(sources) == 0 {
		return nil
	}
	tx, err := r.s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if len(items) > 0 {
		stmt, err := tx.PrepareContext(ctx, upsertItemSQL)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, m := range items {
			if m.CreatedAt.IsZero() {
				m.CreatedAt = now
			}
			if _, err := stmt.ExecContext(ctx,
				m.ID, m.Kind, m.Title, m.OrigTitle, m.Year, nullInt(m.TMDBID), m.IMDBID, m.Overview,
				m.PosterLocal, m.BackdropLocal, m.DurationSec, m.Rating, m.GenresJSON,
				iso(m.CreatedAt), iso(now)); err != nil {
				_ = stmt.Close()
				return err
			}
		}
		if err := stmt.Close(); err != nil {
			return err
		}
	}
	if len(sources) > 0 {
		stmt, err := tx.PrepareContext(ctx, upsertSourceSQL)
		if err != nil {
			return err
		}
		for _, src := range sources {
			if src.ID == "" {
				src.ID = NewID("f")
			}
			if _, err := stmt.ExecContext(ctx,
				src.ID, src.MediaItemID, src.Type, src.Path, src.Size, iso(src.MTime), src.TorrentHash,
				src.FileIndex, src.Container, src.VCodec, src.ACodec, src.Width, src.Height,
				src.BitrateKbps, src.AudioTracksJSON, src.SubTracksJSON, src.HDR,
				boolInt(src.Missing)); err != nil {
				_ = stmt.Close()
				return err
			}
		}
		if err := stmt.Close(); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RecentSources отдаёт последние источники заданного типа (для «Главной»: недавние файлы).
// Сортировка — по времени изменения файла, а не по времени записи в БД: пользователь ждёт
// «что я недавно положил на диск», а не «что я недавно просканировал».
func (r *MediaRepo) RecentSources(ctx context.Context, typ string, limit int) ([]MediaSource, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	rows, err := r.s.DB.QueryContext(ctx, `
SELECT id,COALESCE(media_item_id,''),type,COALESCE(path,''),COALESCE(size,0),COALESCE(mtime,''),
       COALESCE(torrent_hash,''),COALESCE(file_index,0),COALESCE(container,''),COALESCE(vcodec,''),
       COALESCE(acodec,''),COALESCE(width,0),COALESCE(height,0),COALESCE(bitrate_kbps,0),
       COALESCE(audio_tracks_json,''),COALESCE(sub_tracks_json,''),COALESCE(hdr,''),COALESCE(missing,0)
FROM media_source WHERE type=? AND missing=0 ORDER BY mtime DESC LIMIT ?`, typ, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MediaSource
	for rows.Next() {
		src, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// CountSources считает источники в каталоге (для честных подсказок «пусто, потому что…»).
func (r *MediaRepo) CountSources(ctx context.Context, typ string) (int, error) {
	q := `SELECT COUNT(*) FROM media_source WHERE missing=0`
	args := []any{}
	if typ != "" {
		q += ` AND type=?`
		args = append(args, typ)
	}
	var n int
	if err := r.s.DB.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// Source возвращает источник по id.
func (r *MediaRepo) Source(ctx context.Context, id string) (MediaSource, error) {
	row := r.s.DB.QueryRowContext(ctx, `
SELECT id,COALESCE(media_item_id,''),type,COALESCE(path,''),COALESCE(size,0),COALESCE(mtime,''),
       COALESCE(torrent_hash,''),COALESCE(file_index,0),COALESCE(container,''),COALESCE(vcodec,''),
       COALESCE(acodec,''),COALESCE(width,0),COALESCE(height,0),COALESCE(bitrate_kbps,0),
       COALESCE(audio_tracks_json,''),COALESCE(sub_tracks_json,''),COALESCE(hdr,''),COALESCE(missing,0)
FROM media_source WHERE id=?`, id)
	return scanSource(row)
}

// SourceByPath ищет источник-файл по пути (для «полки» и повторного скана).
func (r *MediaRepo) SourceByPath(ctx context.Context, path string) (MediaSource, error) {
	row := r.s.DB.QueryRowContext(ctx, `
SELECT id,COALESCE(media_item_id,''),type,COALESCE(path,''),COALESCE(size,0),COALESCE(mtime,''),
       COALESCE(torrent_hash,''),COALESCE(file_index,0),COALESCE(container,''),COALESCE(vcodec,''),
       COALESCE(acodec,''),COALESCE(width,0),COALESCE(height,0),COALESCE(bitrate_kbps,0),
       COALESCE(audio_tracks_json,''),COALESCE(sub_tracks_json,''),COALESCE(hdr,''),COALESCE(missing,0)
FROM media_source WHERE path=? LIMIT 1`, path)
	return scanSource(row)
}

// Sources отдаёт все источники записи (файл + раздачи).
func (r *MediaRepo) Sources(ctx context.Context, mediaItemID string) ([]MediaSource, error) {
	rows, err := r.s.DB.QueryContext(ctx, `
SELECT id,COALESCE(media_item_id,''),type,COALESCE(path,''),COALESCE(size,0),COALESCE(mtime,''),
       COALESCE(torrent_hash,''),COALESCE(file_index,0),COALESCE(container,''),COALESCE(vcodec,''),
       COALESCE(acodec,''),COALESCE(width,0),COALESCE(height,0),COALESCE(bitrate_kbps,0),
       COALESCE(audio_tracks_json,''),COALESCE(sub_tracks_json,''),COALESCE(hdr,''),COALESCE(missing,0)
FROM media_source WHERE media_item_id=? ORDER BY size DESC`, mediaItemID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []MediaSource
	for rows.Next() {
		src, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// FileSource — минимальная запись источника для проверки «файл ещё на диске».
type FileSource struct {
	ID   string
	Path string
}

// FileSources перечисляет файловые источники, которые ещё не помечены missing.
// Нужен сканеру, чтобы после успешного прохода пометить исчезнувшие файлы.
func (r *MediaRepo) FileSources(ctx context.Context) ([]FileSource, error) {
	rows, err := r.s.DB.QueryContext(ctx,
		`SELECT id, COALESCE(path,'') FROM media_source WHERE type='file' AND missing=0 AND COALESCE(path,'')<>''`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []FileSource
	for rows.Next() {
		var f FileSource
		if err := rows.Scan(&f.ID, &f.Path); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// MarkMissing помечает источники, которых больше нет на диске (не удаляем — это история).
func (r *MediaRepo) MarkMissing(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if _, err := r.s.DB.ExecContext(ctx, `UPDATE media_source SET missing=1 WHERE id=?`, id); err != nil {
			return err
		}
	}
	return nil
}

// Count возвращает число записей каталога.
func (r *MediaRepo) Count(ctx context.Context) (int, error) {
	var n int
	err := r.s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_item`).Scan(&n)
	return n, err
}

type rowScanner interface{ Scan(dest ...any) error }

func scanItem(row rowScanner) (MediaItem, error) {
	var m MediaItem
	var created, updated string
	err := row.Scan(&m.ID, &m.Kind, &m.Title, &m.OrigTitle, &m.Year, &m.TMDBID, &m.IMDBID, &m.Overview,
		&m.PosterLocal, &m.BackdropLocal, &m.DurationSec, &m.Rating, &m.GenresJSON, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if err != nil {
		return m, err
	}
	m.CreatedAt, m.UpdatedAt = parseISO(created), parseISO(updated)
	return m, nil
}

func scanItems(rows *sql.Rows) ([]MediaItem, error) {
	var out []MediaItem
	for rows.Next() {
		m, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanSource(row rowScanner) (MediaSource, error) {
	var s MediaSource
	var mtime string
	var missing int
	err := row.Scan(&s.ID, &s.MediaItemID, &s.Type, &s.Path, &s.Size, &mtime, &s.TorrentHash, &s.FileIndex,
		&s.Container, &s.VCodec, &s.ACodec, &s.Width, &s.Height, &s.BitrateKbps,
		&s.AudioTracksJSON, &s.SubTracksJSON, &s.HDR, &missing)
	if errors.Is(err, sql.ErrNoRows) {
		return s, ErrNotFound
	}
	if err != nil {
		return s, err
	}
	s.MTime = parseISO(mtime)
	s.Missing = missing == 1
	return s, nil
}

// ---------- torrents ----------

// TorrentRepo — зеркало раздач TorrServer в нашей БД.
type TorrentRepo struct{ s *Store }

// Upsert сохраняет состояние раздачи.
func (r *TorrentRepo) Upsert(ctx context.Context, t Torrent) error {
	if t.AddedAt.IsZero() {
		t.AddedAt = time.Now().UTC()
	}
	_, err := r.s.DB.ExecContext(ctx, `
INSERT INTO torrent(hash,magnet,title,save_path,added_at,last_seen,state,progress,down_bps,up_bps,seeds,peers,selected_file,quality)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(hash) DO UPDATE SET
  title=excluded.title, save_path=excluded.save_path, last_seen=excluded.last_seen, state=excluded.state,
  progress=excluded.progress, down_bps=excluded.down_bps, up_bps=excluded.up_bps, seeds=excluded.seeds,
  peers=excluded.peers, selected_file=excluded.selected_file, quality=excluded.quality,
  magnet=CASE WHEN excluded.magnet<>'' THEN excluded.magnet ELSE torrent.magnet END`,
		t.Hash, t.Magnet, t.Title, t.SavePath, iso(t.AddedAt), iso(t.LastSeen), t.State, t.Progress,
		t.DownBPS, t.UpBPS, t.Seeds, t.Peers, t.SelectedFile, t.Quality)
	return err
}

// Get возвращает раздачу по хэшу.
func (r *TorrentRepo) Get(ctx context.Context, hash string) (Torrent, error) {
	row := r.s.DB.QueryRowContext(ctx, `
SELECT hash,COALESCE(magnet,''),COALESCE(title,''),COALESCE(save_path,''),added_at,COALESCE(last_seen,''),
       COALESCE(state,''),COALESCE(progress,0),COALESCE(down_bps,0),COALESCE(up_bps,0),COALESCE(seeds,0),
       COALESCE(peers,0),COALESCE(selected_file,0),COALESCE(quality,'')
FROM torrent WHERE hash=?`, hash)
	var t Torrent
	var added, seen string
	err := row.Scan(&t.Hash, &t.Magnet, &t.Title, &t.SavePath, &added, &seen, &t.State, &t.Progress,
		&t.DownBPS, &t.UpBPS, &t.Seeds, &t.Peers, &t.SelectedFile, &t.Quality)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	t.AddedAt, t.LastSeen = parseISO(added), parseISO(seen)
	return t, nil
}

// List возвращает все известные раздачи.
func (r *TorrentRepo) List(ctx context.Context) ([]Torrent, error) {
	rows, err := r.s.DB.QueryContext(ctx, `
SELECT hash,COALESCE(magnet,''),COALESCE(title,''),COALESCE(save_path,''),added_at,COALESCE(last_seen,''),
       COALESCE(state,''),COALESCE(progress,0),COALESCE(down_bps,0),COALESCE(up_bps,0),COALESCE(seeds,0),
       COALESCE(peers,0),COALESCE(selected_file,0),COALESCE(quality,'')
FROM torrent ORDER BY added_at DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Torrent
	for rows.Next() {
		var t Torrent
		var added, seen string
		if err := rows.Scan(&t.Hash, &t.Magnet, &t.Title, &t.SavePath, &added, &seen, &t.State, &t.Progress,
			&t.DownBPS, &t.UpBPS, &t.Seeds, &t.Peers, &t.SelectedFile, &t.Quality); err != nil {
			return nil, err
		}
		t.AddedAt, t.LastSeen = parseISO(added), parseISO(seen)
		out = append(out, t)
	}
	return out, rows.Err()
}

// Delete удаляет раздачу из БД (сам TorrServer чистит файл кэша отдельно).
func (r *TorrentRepo) Delete(ctx context.Context, hash string) error {
	_, err := r.s.DB.ExecContext(ctx, `DELETE FROM torrent WHERE hash=?`, hash)
	return err
}

// ---------- playback ----------

// PlaybackRepo — история просмотра и позиции.
type PlaybackRepo struct{ s *Store }

// Start открывает сессию просмотра.
func (r *PlaybackRepo) Start(ctx context.Context, p Playback) error {
	if p.ID == "" {
		p.ID = NewID("p")
	}
	if p.StartedAt.IsZero() {
		p.StartedAt = time.Now().UTC()
	}
	_, err := r.s.DB.ExecContext(ctx, `
INSERT INTO playback(id,media_item_id,media_source_id,session,mode,started_at,ended_at,position_sec,duration_sec,dropped_frames,errors_json)
VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.MediaItemID, p.MediaSourceID, p.Session, p.Mode, iso(p.StartedAt), isoPtr(p.EndedAt),
		p.PositionSec, p.DurationSec, p.DroppedFrames, p.ErrorsJSON)
	return err
}

// SaveProgress обновляет позицию сессии (POST /api/v1/progress и heartbeat).
// Сессия может быть уже закрыта — тогда пишем только позицию, без ошибки (docs/08 §5).
//
// Нулевая позиция не затирает сохранённую: клиент присылает 0 при выключении
// экрана, и «Продолжить просмотр» начинал фильм с начала. Если записи сессии
// нет (orc перезапускался), создаётся ровно одна «сиротская» запись — раньше
// INSERT выполнялся на каждый /progress, потому что UPDATE не находил строк
// (ревью 2026-10-29, C10).
func (r *PlaybackRepo) SaveProgress(ctx context.Context, session string, pos, dur float64) error {
	res, err := r.s.DB.ExecContext(ctx, `
UPDATE playback SET
  position_sec=CASE WHEN ?>0 THEN ? ELSE position_sec END,
  duration_sec=CASE WHEN ?>0 THEN ? ELSE duration_sec END
WHERE session=?`, pos, pos, dur, dur, session)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// INSERT … SELECT … WHERE NOT EXISTS — одна атомарная вставка: два
		// параллельных /progress не создадут две записи на одну сессию.
		_, err = r.s.DB.ExecContext(ctx, `
INSERT INTO playback(id,media_item_id,media_source_id,session,mode,started_at,position_sec,duration_sec)
SELECT ?,?,?,?,?,?,?,?
WHERE NOT EXISTS (SELECT 1 FROM playback WHERE session=?)`,
			NewID("p"), "", "", session, "", nowISO(), pos, dur, session)
	}
	return err
}

// Finish закрывает сессию (POST /play/{session}/stop).
//
// Позицию перезаписываем только положительным значением: клиент вправе закрыть
// сессию без тела (или с positionSec=0, если экран уже погас), и раньше это
// обнуляло запомненное место — «Продолжить просмотр» начинал фильм с начала
// (ревью 25.10.2026, раунд 9).
// Повторный Finish (поздний /stop, heartbeat-stop после закрытия) не
// перезаписывает ended_at, но уточняет позицию и дропы: раньше второй вызов
// молча ничего не делал, и «Продолжить» оставался на позиции 0, если первым
// пришёл /stop без тела (ревью 2026-10-29, C17).
func (r *PlaybackRepo) Finish(ctx context.Context, session string, pos float64, dropped int) error {
	_, err := r.s.DB.ExecContext(ctx,
		`UPDATE playback SET
		        ended_at=CASE WHEN COALESCE(ended_at,'')='' THEN ? ELSE ended_at END,
		        position_sec=CASE WHEN ?>0 THEN ? ELSE position_sec END,
		        dropped_frames=CASE WHEN ?>0 THEN ? ELSE dropped_frames END
		 WHERE session=?`,
		nowISO(), pos, pos, dropped, dropped, session)
	return err
}

// PruneOrphans удаляет «сиротские» записи прогресса (без записи каталога),
// закрытые раньше olderThan. История реальных просмотров (media_item_id<>”)
// не удаляется никогда — это требование docs/06 §4.
func (r *PlaybackRepo) PruneOrphans(ctx context.Context, olderThan time.Time) (int64, error) {
	res, err := r.s.DB.ExecContext(ctx,
		`DELETE FROM playback WHERE COALESCE(media_item_id,'')='' AND COALESCE(ended_at,'')<>'' AND started_at<?`,
		iso(olderThan))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Session возвращает запись по идентификатору сессии.
func (r *PlaybackRepo) Session(ctx context.Context, session string) (Playback, error) {
	row := r.s.DB.QueryRowContext(ctx, `
SELECT id,COALESCE(media_item_id,''),COALESCE(media_source_id,''),COALESCE(session,''),COALESCE(mode,''),
       started_at,COALESCE(ended_at,''),COALESCE(position_sec,0),COALESCE(duration_sec,0),
       COALESCE(dropped_frames,0),COALESCE(errors_json,'')
FROM playback WHERE session=? ORDER BY started_at DESC LIMIT 1`, session)
	var p Playback
	var started, ended string
	err := row.Scan(&p.ID, &p.MediaItemID, &p.MediaSourceID, &p.Session, &p.Mode, &started, &ended,
		&p.PositionSec, &p.DurationSec, &p.DroppedFrames, &p.ErrorsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	if err != nil {
		return p, err
	}
	p.StartedAt, p.EndedAt = parseISO(started), parseISOPtr(ended)
	return p, nil
}

// AddError дописывает ошибку плеера к сессии (POST /play/{session}/error).
//
// Запись собирается encoding/json, а не Sprintf: кавычка, перевод строки или
// обратный слэш в сообщении AVPlay делали errors_json невалидным JSON, и
// история целиком переставала разбираться клиентом (ревью 2026-10-29, C17).
func (r *PlaybackRepo) AddError(ctx context.Context, session, code, message string) error {
	entryBytes, err := json.Marshal(map[string]string{"ts": nowISO(), "code": code, "message": message})
	if err != nil {
		return err
	}
	entry := string(entryBytes)
	_, err = r.s.DB.ExecContext(ctx, `
UPDATE playback
SET errors_json = CASE WHEN COALESCE(errors_json,'')='' THEN '[' || ? || ']'
                       ELSE substr(errors_json,1,length(errors_json)-1) || ',' || ? || ']' END
WHERE session=?`, entry, entry, session)
	return err
}

// Continue возвращает «Продолжить просмотр»: последние незакрытые/недосмотренные сессии.
func (r *PlaybackRepo) Continue(ctx context.Context, limit int) ([]Playback, error) {
	rows, err := r.s.DB.QueryContext(ctx, `
SELECT id,COALESCE(media_item_id,''),COALESCE(media_source_id,''),COALESCE(session,''),COALESCE(mode,''),
       started_at,COALESCE(ended_at,''),COALESCE(position_sec,0),COALESCE(duration_sec,0),
       COALESCE(dropped_frames,0),COALESCE(errors_json,'')
FROM (
  -- Ровно одна запись на фильм: самая свежая. Раньше условие
  -- p.started_at = MAX(started_at) ломалось на равных временах: started_at
  -- хранится с точностью до секунды, и после двух быстрых перезапусков
  -- «Продолжить» показывал фильм дважды (или не показывал вовсе, потому что
  -- строки с более поздним id не проходили сравнение).
  SELECT id, media_item_id, media_source_id, session, mode, started_at, ended_at,
         position_sec, duration_sec, dropped_frames, errors_json,
         ROW_NUMBER() OVER (PARTITION BY media_item_id
                            ORDER BY started_at DESC, id DESC) AS rn
  FROM playback
  WHERE media_item_id<>''
    AND position_sec>30
    AND (duration_sec=0 OR position_sec < duration_sec*0.95)
) p
WHERE p.rn=1
ORDER BY p.started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Playback
	for rows.Next() {
		var p Playback
		var started, ended string
		if err := rows.Scan(&p.ID, &p.MediaItemID, &p.MediaSourceID, &p.Session, &p.Mode, &started, &ended,
			&p.PositionSec, &p.DurationSec, &p.DroppedFrames, &p.ErrorsJSON); err != nil {
			return nil, err
		}
		p.StartedAt, p.EndedAt = parseISO(started), parseISOPtr(ended)
		out = append(out, p)
	}
	return out, rows.Err()
}

// History отдаёт историю просмотра (свежие — первыми).
func (r *PlaybackRepo) History(ctx context.Context, limit int) ([]Playback, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := r.s.DB.QueryContext(ctx, `
SELECT id,COALESCE(media_item_id,''),COALESCE(media_source_id,''),COALESCE(session,''),COALESCE(mode,''),
       started_at,COALESCE(ended_at,''),COALESCE(position_sec,0),COALESCE(duration_sec,0),
       COALESCE(dropped_frames,0),COALESCE(errors_json,'')
FROM playback WHERE media_item_id<>'' ORDER BY started_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Playback
	for rows.Next() {
		var p Playback
		var started, ended string
		if err := rows.Scan(&p.ID, &p.MediaItemID, &p.MediaSourceID, &p.Session, &p.Mode, &started, &ended,
			&p.PositionSec, &p.DurationSec, &p.DroppedFrames, &p.ErrorsJSON); err != nil {
			return nil, err
		}
		p.StartedAt, p.EndedAt = parseISO(started), parseISOPtr(ended)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---------- subtitles ----------

// SubtitleRepo — дорожки субтитров.
type SubtitleRepo struct{ s *Store }

// Upsert сохраняет дорожку.
func (r *SubtitleRepo) Upsert(ctx context.Context, sub Subtitle) error {
	if sub.ID == "" {
		sub.ID = NewID("sub")
	}
	_, err := r.s.DB.ExecContext(ctx, `
INSERT INTO subtitle(id,media_source_id,lang,title,source,format,path,vtt_path,is_default)
VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET lang=excluded.lang,title=excluded.title,format=excluded.format,
  path=excluded.path,vtt_path=excluded.vtt_path,is_default=excluded.is_default`,
		sub.ID, sub.MediaSourceID, sub.Lang, sub.Title, sub.Source, sub.Format, sub.Path, sub.VTTPath,
		boolInt(sub.IsDefault))
	return err
}

// ForSource отдаёт дорожки источника.
func (r *SubtitleRepo) ForSource(ctx context.Context, sourceID string) ([]Subtitle, error) {
	rows, err := r.s.DB.QueryContext(ctx, `
SELECT id,COALESCE(media_source_id,''),COALESCE(lang,''),COALESCE(title,''),COALESCE(source,''),
       COALESCE(format,''),COALESCE(path,''),COALESCE(vtt_path,''),COALESCE(is_default,0)
FROM subtitle WHERE media_source_id=? ORDER BY is_default DESC, lang`, sourceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Subtitle
	for rows.Next() {
		var sub Subtitle
		var def int
		if err := rows.Scan(&sub.ID, &sub.MediaSourceID, &sub.Lang, &sub.Title, &sub.Source, &sub.Format,
			&sub.Path, &sub.VTTPath, &def); err != nil {
			return nil, err
		}
		sub.IsDefault = def == 1
		out = append(out, sub)
	}
	return out, rows.Err()
}

// ---------- net ----------

// NetRepo — журнал политики и события контура.
type NetRepo struct{ s *Store }

// LogRules пишет пачку решений политики (сюда же приходят данные из ядра).
func (r *NetRepo) LogRules(ctx context.Context, items []NetRuleLog) error {
	tx, err := r.s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO net_rule_log(ts,client_ip,domain,dst,port,protocol,rule_id,group_id,outbound,bytes)
VALUES(?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, it := range items {
		ts := it.TS
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		if _, err := stmt.ExecContext(ctx, iso(ts), it.ClientIP, it.Domain, it.Dst, it.Port, it.Protocol,
			it.RuleID, it.GroupID, it.Outbound, it.Bytes); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Connections отдаёт последние решения с фильтром по выходу (vpn|direct|block).
func (r *NetRepo) Connections(ctx context.Context, limit int, filter string) ([]NetRuleLog, error) {
	q := `SELECT id,ts,COALESCE(client_ip,''),COALESCE(domain,''),COALESCE(dst,''),COALESCE(port,0),
       COALESCE(protocol,''),COALESCE(rule_id,''),COALESCE(group_id,''),COALESCE(outbound,''),COALESCE(bytes,0)
FROM net_rule_log`
	args := []any{}
	if filter != "" {
		q += ` WHERE outbound=?`
		args = append(args, filter)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []NetRuleLog
	for rows.Next() {
		var it NetRuleLog
		var ts string
		if err := rows.Scan(&it.ID, &ts, &it.ClientIP, &it.Domain, &it.Dst, &it.Port, &it.Protocol,
			&it.RuleID, &it.GroupID, &it.Outbound, &it.Bytes); err != nil {
			return nil, err
		}
		it.TS = parseISO(ts)
		out = append(out, it)
	}
	return out, rows.Err()
}

// Event сохраняет событие контура (рестарт ядра, kill-switch, ошибка DNS).
func (r *NetRepo) Event(ctx context.Context, kind, message, detailsJSON string) error {
	_, err := r.s.DB.ExecContext(ctx,
		`INSERT INTO net_event(ts,kind,message,details_json) VALUES(?,?,?,?)`,
		nowISO(), kind, message, detailsJSON)
	return err
}

// Events отдаёт последние события.
func (r *NetRepo) Events(ctx context.Context, limit int) ([]NetEvent, error) {
	rows, err := r.s.DB.QueryContext(ctx,
		`SELECT id,ts,kind,COALESCE(message,''),COALESCE(details_json,'') FROM net_event ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []NetEvent
	for rows.Next() {
		var e NetEvent
		var ts string
		if err := rows.Scan(&e.ID, &ts, &e.Kind, &e.Message, &e.DetailsJSON); err != nil {
			return nil, err
		}
		e.TS = parseISO(ts)
		out = append(out, e)
	}
	return out, rows.Err()
}

// CleanupRuleLog удаляет записи журнала старше keepDays (ретенция — 14 дней, docs/06 §4).
func (r *NetRepo) CleanupRuleLog(ctx context.Context, keepDays int) (int64, error) {
	cut := time.Now().UTC().AddDate(0, 0, -keepDays).Format(time.RFC3339)
	res, err := r.s.DB.ExecContext(ctx, `DELETE FROM net_rule_log WHERE ts < ?`, cut)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------- jobs ----------

// JobRepo — состояние фоновых задач (переживает перезапуск orc).
type JobRepo struct{ s *Store }

// Save сохраняет задачу.
func (r *JobRepo) Save(ctx context.Context, j JobRecord) error {
	_, err := r.s.DB.ExecContext(ctx, `
INSERT INTO job(id,kind,state,progress,message,started_at,finished_at,result_json)
VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET state=excluded.state,progress=excluded.progress,message=excluded.message,
  started_at=excluded.started_at,finished_at=excluded.finished_at,result_json=excluded.result_json`,
		j.ID, j.Kind, j.State, j.Progress, j.Message, iso(j.StartedAt), iso(j.FinishedAt), j.ResultJSON)
	return err
}

// Get возвращает задачу по id.
func (r *JobRepo) Get(ctx context.Context, id string) (JobRecord, error) {
	row := r.s.DB.QueryRowContext(ctx, `
SELECT id,kind,state,COALESCE(progress,0),COALESCE(message,''),COALESCE(started_at,''),
       COALESCE(finished_at,''),COALESCE(result_json,'')
FROM job WHERE id=?`, id)
	var j JobRecord
	var started, finished string
	err := row.Scan(&j.ID, &j.Kind, &j.State, &j.Progress, &j.Message, &started, &finished, &j.ResultJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return j, ErrNotFound
	}
	if err != nil {
		return j, err
	}
	j.StartedAt, j.FinishedAt = parseISO(started), parseISO(finished)
	return j, nil
}

// List отдаёт последние задачи.
func (r *JobRepo) List(ctx context.Context, limit int) ([]JobRecord, error) {
	rows, err := r.s.DB.QueryContext(ctx, `
SELECT id,kind,state,COALESCE(progress,0),COALESCE(message,''),COALESCE(started_at,''),
       COALESCE(finished_at,''),COALESCE(result_json,'')
FROM job ORDER BY COALESCE(started_at, finished_at) DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []JobRecord
	for rows.Next() {
		var j JobRecord
		var started, finished string
		if err := rows.Scan(&j.ID, &j.Kind, &j.State, &j.Progress, &j.Message, &started, &finished,
			&j.ResultJSON); err != nil {
			return nil, err
		}
		j.StartedAt, j.FinishedAt = parseISO(started), parseISO(finished)
		out = append(out, j)
	}
	return out, rows.Err()
}

// MarkRunningAsFailed помечает «зависшие» задачи после перезапуска orc.
func (r *JobRepo) MarkRunningAsFailed(ctx context.Context, message string) (int64, error) {
	res, err := r.s.DB.ExecContext(ctx,
		`UPDATE job SET state='failed', finished_at=?, message=? WHERE state IN ('queued','running')`,
		nowISO(), message)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------- settings ----------

// SettingRepo — key/value настройки (JSON), например «максимальное качество на ТВ».
type SettingRepo struct{ s *Store }

// Get читает значение.
func (r *SettingRepo) Get(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := r.s.DB.QueryRowContext(ctx, `SELECT value_json FROM setting WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

// Set записывает значение.
func (r *SettingRepo) Set(ctx context.Context, key, valueJSON string) error {
	_, err := r.s.DB.ExecContext(ctx, `
INSERT INTO setting(key,value_json) VALUES(?,?)
ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`, key, valueJSON)
	return err
}

// All возвращает все настройки.
func (r *SettingRepo) All(ctx context.Context) (map[string]string, error) {
	rows, err := r.s.DB.QueryContext(ctx, `SELECT key,value_json FROM setting`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func nullInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
