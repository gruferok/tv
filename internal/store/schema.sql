-- Схема БД orc v1 (docs/06 §4). Миграции — только вперёд; автобэкап перед применением (data/backup/, 5 копий).

CREATE TABLE IF NOT EXISTS schema_version (
    version    INTEGER NOT NULL,
    applied_at TEXT    NOT NULL
);

CREATE TABLE IF NOT EXISTS media_item (
    id            TEXT PRIMARY KEY,
    kind          TEXT NOT NULL,             -- movie | episode
    title         TEXT NOT NULL,
    orig_title    TEXT,
    year          INTEGER,
    tmdb_id       INTEGER,
    imdb_id       TEXT,
    overview      TEXT,
    poster_local  TEXT,
    backdrop_local TEXT,
    duration_sec  INTEGER,
    rating        REAL,
    genres_json   TEXT,
    created_at    TEXT NOT NULL,
    updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS media_source (
    id              TEXT PRIMARY KEY,
    media_item_id   TEXT,
    type            TEXT NOT NULL,           -- file | torrent
    path            TEXT,                    -- для file
    size            INTEGER,
    mtime           TEXT,
    torrent_hash    TEXT,                    -- для torrent
    file_index      INTEGER,
    container       TEXT,
    vcodec          TEXT,
    acodec          TEXT,
    width           INTEGER,
    height          INTEGER,
    bitrate_kbps    INTEGER,
    audio_tracks_json TEXT,
    sub_tracks_json TEXT,
    hdr             TEXT,
    missing         INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS torrent (
    hash          TEXT PRIMARY KEY,
    magnet        TEXT,
    title         TEXT,
    save_path     TEXT,
    added_at      TEXT NOT NULL,
    last_seen     TEXT,
    state         TEXT,
    progress      REAL,
    down_bps      INTEGER,
    up_bps        INTEGER,
    seeds         INTEGER,
    peers         INTEGER,
    selected_file INTEGER,
    quality       TEXT
);

CREATE TABLE IF NOT EXISTS playback (
    id              TEXT PRIMARY KEY,
    media_item_id   TEXT,
    media_source_id TEXT,
    session         TEXT,
    mode            TEXT,
    started_at      TEXT NOT NULL,
    ended_at        TEXT,
    position_sec    REAL,
    duration_sec    REAL,
    dropped_frames  INTEGER,
    errors_json     TEXT
);

CREATE TABLE IF NOT EXISTS subtitle (
    id              TEXT PRIMARY KEY,
    media_source_id TEXT,
    lang            TEXT,
    title           TEXT,
    source          TEXT,                    -- file | embedded | opensubtitles
    format          TEXT,
    path            TEXT,
    vtt_path        TEXT,
    is_default      INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS net_rule_log (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    ts         TEXT NOT NULL,
    client_ip  TEXT,
    domain     TEXT,
    dst        TEXT,
    port       INTEGER,
    protocol   TEXT,
    rule_id    TEXT,
    group_id   TEXT,
    outbound   TEXT,
    bytes      INTEGER
);

CREATE TABLE IF NOT EXISTS net_event (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    ts           TEXT NOT NULL,
    kind         TEXT NOT NULL,
    message      TEXT,
    details_json TEXT
);

CREATE TABLE IF NOT EXISTS setting (
    key        TEXT PRIMARY KEY,
    value_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS job (
    id          TEXT PRIMARY KEY,
    kind        TEXT NOT NULL,
    state       TEXT NOT NULL,
    progress    REAL,
    message     TEXT,
    started_at  TEXT,
    finished_at TEXT,
    result_json TEXT
);

CREATE INDEX IF NOT EXISTS idx_media_item_tmdb        ON media_item(tmdb_id);
CREATE INDEX IF NOT EXISTS idx_media_source_item      ON media_source(media_item_id);
-- путь — ключ поиска для SourceByPath (листинг «полки» и повторный скан):
CREATE INDEX IF NOT EXISTS idx_media_source_path      ON media_source(path);
CREATE INDEX IF NOT EXISTS idx_media_source_torrent   ON media_source(torrent_hash, file_index);
CREATE INDEX IF NOT EXISTS idx_playback_item          ON playback(media_item_id, started_at DESC);
-- Прогресс ищется по сессии на каждый /progress и heartbeat (ревью 2026-10-29, C10).
CREATE INDEX IF NOT EXISTS idx_playback_session       ON playback(session);
CREATE INDEX IF NOT EXISTS idx_net_rule_log_ts        ON net_rule_log(ts);
CREATE INDEX IF NOT EXISTS idx_net_rule_log_domain    ON net_rule_log(domain);
CREATE INDEX IF NOT EXISTS idx_job_state              ON job(state);
