package fsmedia

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/store"
)

func storeFiles(roots ...string) config.Files { return config.Files{Roots: roots} }

// realStore открывает настоящую SQLite-базу. Если драйвер не зарегистрирован
// (в песочнице modernc.org/sqlite заменён заглушкой для сборки), тест
// пропускается: поведение SQL проверяется на стенде с реальным драйвером.
func realStore(t *testing.T) *store.Store {
	t.Helper()
	drv := ""
	for _, d := range sql.Drivers() {
		if d == "sqlite" || d == "sqlite3" {
			drv = d
			break
		}
	}
	if drv == "" {
		t.Skip("SQLite-драйвер не зарегистрирован")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "data", "library.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func writeMedia(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// mtime хранится с долями секунды: иначе неизменённый файл считается новым и
// переобрабатывается на каждом скане (ревью 2026-10-29, C09).
func TestScanIncrementalUsesFullMtime(t *testing.T) {
	st := realStore(t)
	root := t.TempDir()
	path := filepath.Join(root, "Дюна.2021.mkv")
	writeMedia(t, path, time.Unix(1700000000, 123456789))
	fs := New(storeFiles(root), st, nil)

	if res, err := fs.Scan(context.Background(), nil, "", nil); err != nil {
		t.Fatalf("первый скан: %v", err)
	} else if res.Sources != 1 || res.Unchanged != 0 {
		t.Fatalf("первый скан: sources=%d unchanged=%d", res.Sources, res.Unchanged)
	}
	res, err := fs.Scan(context.Background(), nil, "", nil)
	if err != nil {
		t.Fatalf("повторный скан: %v", err)
	}
	if res.Unchanged != 1 || res.Sources != 0 {
		t.Fatalf("неизменённый файл переобработан: unchanged=%d sources=%d", res.Unchanged, res.Sources)
	}
}

// Повторный скан (в том числе full) не должен стирать обогащённые TMDb/ffprobe поля.
func TestScanKeepsEnrichedFields(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	root := t.TempDir()
	writeMedia(t, filepath.Join(root, "Дюна.2021.mkv"), time.Unix(1700000000, 500))
	fs := New(storeFiles(root), st, nil)
	res, err := fs.Scan(ctx, nil, "", nil)
	if err != nil {
		t.Fatalf("скан: %v", err)
	}
	if res.Items != 1 {
		t.Fatalf("записей: %d, ожидалась 1", res.Items)
	}
	items, err := st.Media.List(ctx, "", 10, 0)
	if err != nil || len(items) != 1 {
		t.Fatalf("List: %v, %d", err, len(items))
	}
	item := items[0]
	item.Overview = "Описание из TMDb"
	item.DurationSec = 9300
	item.PosterLocal = "data/posters/dune.jpg"
	item.TMDBID = 438631
	if err := st.Media.UpsertItem(ctx, item); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}

	sources, err := st.Media.Sources(ctx, item.ID)
	if err != nil || len(sources) != 1 {
		t.Fatalf("Sources: %v, %d", err, len(sources))
	}
	src := sources[0]
	src.VCodec, src.ACodec = "hevc", "eac3"
	src.Width, src.Height, src.BitrateKbps = 3840, 2160, 45000
	src.HDR = "HDR10"
	if err := st.Media.AddSource(ctx, src); err != nil {
		t.Fatalf("AddSource: %v", err)
	}

	for _, mode := range []string{"incremental", "full"} {
		if _, err := fs.Scan(ctx, nil, mode, nil); err != nil {
			t.Fatalf("скан %s: %v", mode, err)
		}
		got, err := st.Media.Item(ctx, item.ID)
		if err != nil {
			t.Fatalf("Item: %v", err)
		}
		if got.Overview != "Описание из TMDb" || got.DurationSec != 9300 ||
			got.PosterLocal != "data/posters/dune.jpg" || got.TMDBID != 438631 {
			t.Fatalf("скан %s стёр обогащение: overview=%q duration=%d poster=%q tmdb=%d",
				mode, got.Overview, got.DurationSec, got.PosterLocal, got.TMDBID)
		}
		srcs, err := st.Media.Sources(ctx, item.ID)
		if err != nil || len(srcs) != 1 {
			t.Fatalf("Sources после %s: %v, %d", mode, err, len(srcs))
		}
		if srcs[0].VCodec != "hevc" || srcs[0].ACodec != "eac3" || srcs[0].Width != 3840 ||
			srcs[0].Height != 2160 || srcs[0].BitrateKbps != 45000 || srcs[0].HDR != "HDR10" {
			t.Fatalf("скан %s стёр технические поля источника: %+v", mode, srcs[0])
		}
	}
}

// Удалённый файл после успешного прохода помечается missing и пропадает из
// «Главной», но остаётся в истории (ревью 2026-10-29, C09).
func TestScanMarksMissingFiles(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	root := t.TempDir()
	gone := filepath.Join(root, "Удалённый.2020.mkv")
	alive := filepath.Join(root, "Оставшийся.2021.mkv")
	writeMedia(t, gone, time.Unix(1700000000, 0))
	writeMedia(t, alive, time.Unix(1700000100, 0))
	fs := New(storeFiles(root), st, nil)
	if _, err := fs.Scan(ctx, nil, "", nil); err != nil {
		t.Fatalf("первый скан: %v", err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	res, err := fs.Scan(ctx, nil, "", nil)
	if err != nil {
		t.Fatalf("второй скан: %v", err)
	}
	if res.Missing != 1 {
		t.Fatalf("missing=%d, ожидался 1 (файл удалён)", res.Missing)
	}
	list, err := st.Media.RecentSources(ctx, "file", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range list {
		if src.Path == gone {
			t.Fatalf("удалённый файл остался в «Главной»: %+v", src)
		}
	}
	// История не удаляется: запись о файле остаётся с missing=1.
	src, err := st.Media.SourceByPath(ctx, gone)
	if err != nil {
		t.Fatalf("история потеряна: %v", err)
	}
	if !src.Missing {
		t.Fatal("источник удалённого файла не помечен missing")
	}
}

// Файл вне просканированных корней не должен помечаться отсутствующим.
func TestScanDoesNotMarkOutsideRoots(t *testing.T) {
	st := realStore(t)
	ctx := context.Background()
	root := t.TempDir()
	outside := t.TempDir()
	writeMedia(t, filepath.Join(root, "В.корне.2021.mkv"), time.Unix(1700000000, 0))
	writeMedia(t, filepath.Join(outside, "Снаружи.2020.mkv"), time.Unix(1700000000, 0))
	fs := New(storeFiles(root, outside), st, nil)
	if _, err := fs.Scan(ctx, nil, "", nil); err != nil {
		t.Fatalf("скан: %v", err)
	}
	if err := os.Remove(filepath.Join(outside, "Снаружи.2020.mkv")); err != nil {
		t.Fatal(err)
	}
	// Сканируем только первый корень: второй не обойдён — его файлы не трогаем.
	res, err := fs.Scan(ctx, []string{root}, "", nil)
	if err != nil {
		t.Fatalf("скан одного корня: %v", err)
	}
	if res.Missing != 0 {
		t.Fatalf("missing=%d: файлы вне обойдённых корней помечать нельзя", res.Missing)
	}
}
