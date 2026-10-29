package fsmedia

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"orc/internal/config"
	"orc/internal/store"
)

// newStoreServer поднимает «полку» с БД: без неё сверять каталог с диском нечем.
func newStoreServer(t *testing.T, root string) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "library.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return New(config.Files{Roots: []string{root}}, st, nil), st
}

// TestScanMarksMissingFiles — файл, которого больше нет на диске, помечается
// в каталоге как отсутствующий (missing=1), а не остаётся в «полке» навсегда.
//
// Регрессия (ревью 6 R9-09 / 9 R9-09, rev/2.md X-9): MarkMissing был написан,
// но не вызывался нигде — удалённый фильм навсегда оставался в каталоге и
// предлагался к просмотру (docs/06 §4: «media_source для удалённых файлов —
// помечается missing»).
func TestScanMarksMissingFiles(t *testing.T) {
	root := t.TempDir()
	first := filepath.Join(root, "Дюна.2021.mkv")
	second := filepath.Join(root, "Матрица.1999.mp4")
	for _, p := range []string{first, second} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	fs, st := newStoreServer(t, root)
	ctx := context.Background()

	res, err := fs.Scan(ctx, nil, "", nil)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.Files != 2 {
		t.Fatalf("первый скан: файлов %d, ожидалось 2", res.Files)
	}

	// Файл убрали с диска.
	if err := os.Remove(first); err != nil {
		t.Fatalf("remove: %v", err)
	}
	res, err = fs.Scan(ctx, nil, "", nil)
	if err != nil {
		t.Fatalf("Scan после удаления: %v", err)
	}
	if res.Missing != 1 {
		t.Fatalf("помечено пропавших %d, ожидалось 1", res.Missing)
	}

	src, err := st.Media.SourceByPath(ctx, first)
	if err != nil {
		t.Fatalf("SourceByPath: %v", err)
	}
	if !src.Missing {
		t.Fatalf("удалённый файл не помечен как отсутствующий")
	}

	// Оставшийся файл — на месте, его не трогаем.
	src, err = st.Media.SourceByPath(ctx, second)
	if err != nil {
		t.Fatalf("SourceByPath: %v", err)
	}
	if src.Missing {
		t.Fatalf("существующий файл помечен как отсутствующий")
	}

	// Вернули файл на диск — следующий скан снимает отметку.
	if err := os.WriteFile(first, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := fs.Scan(ctx, nil, "", nil); err != nil {
		t.Fatalf("Scan после возврата: %v", err)
	}
	src, err = st.Media.SourceByPath(ctx, first)
	if err != nil {
		t.Fatalf("SourceByPath: %v", err)
	}
	if src.Missing {
		t.Fatalf("вернувшийся файл остался помеченным как отсутствующий")
	}
}

// TestScanKeepsSourcesOutsideWalkedDirs — каталог, который не обошли (нет
// доступа, отключённый диск), не должен приводить к «пропаже» его файлов.
func TestScanKeepsSourcesOutsideWalkedDirs(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "Дюна.2021.mkv")
	if err := os.WriteFile(inside, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	fs, st := newStoreServer(t, root)
	ctx := context.Background()
	if _, err := fs.Scan(ctx, nil, "", nil); err != nil {
		t.Fatalf("Scan: %v", err)
	}

	// Источник из каталога, который скан не обходил (диск отключили, папка
	// без прав): путь в БД есть, а на диске — нет. Помечать его нельзя:
	// мы не видели этот каталог и ничего о нём не знаем.
	outside := filepath.Join(root, "не-обойдено", "Матрица.1999.mp4")
	if err := st.Media.AddSource(ctx, store.MediaSource{
		ID: "f_outside", MediaItemID: "m_outside", Type: "file", Path: outside, Size: 10,
	}); err != nil {
		t.Fatalf("AddSource: %v", err)
	}
	if _, err := fs.Scan(ctx, nil, "", nil); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	src, err := st.Media.Source(ctx, "f_outside")
	if err != nil {
		t.Fatalf("Source: %v", err)
	}
	if src.Missing {
		t.Fatalf("файл из необойдённого каталога помечен как отсутствующий")
	}
}

// TestScanKeepsCatalogMetadata — скан не затирает метаданные каталога.
//
// Регрессия (ревью 6/9 R9-09, rev/2.md X-9): апсерт писал все поля из
// сканируемой записи, поэтому инкрементальный скан стирал описание, постер и
// результаты ffprobe у уже известных файлов.
func TestScanKeepsCatalogMetadata(t *testing.T) {
	root := t.TempDir()
	movie := filepath.Join(root, "Дюна.2021.mkv")
	if err := os.WriteFile(movie, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	fs, st := newStoreServer(t, root)
	ctx := context.Background()
	if _, err := fs.Scan(ctx, nil, "", nil); err != nil {
		t.Fatalf("Scan: %v", err)
	}

	itemID := ItemIDFor(movie)
	sourceID := SourceIDFor(movie)
	if err := st.Media.UpsertItem(ctx, store.MediaItem{
		ID: itemID, Kind: "movie", Title: "Дюна", Overview: "Пустыня и спецназ",
		PosterLocal: "poster.jpg", DurationSec: 9300, Rating: 8.1, GenresJSON: `["sci-fi"]`,
	}); err != nil {
		t.Fatalf("UpsertItem: %v", err)
	}
	src, err := st.Media.Source(ctx, sourceID)
	if err != nil {
		t.Fatalf("Source: %v", err)
	}
	src.VCodec = "hevc"
	src.ACodec = "eac3"
	src.Width = 3840
	src.Height = 2160
	src.BitrateKbps = 45000
	src.AudioTracksJSON = `[{"idx":1}]`
	if err := st.Media.AddSource(ctx, src); err != nil {
		t.Fatalf("AddSource: %v", err)
	}

	// Файл изменился (размер/время) — инкрементальный скан его перезапишет.
	if err := os.WriteFile(movie, []byte("xx"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := fs.Scan(ctx, nil, "", nil); err != nil {
		t.Fatalf("Scan: %v", err)
	}

	item, err := st.Media.Item(ctx, itemID)
	if err != nil {
		t.Fatalf("Item: %v", err)
	}
	if item.Overview != "Пустыня и спецназ" || item.PosterLocal != "poster.jpg" ||
		item.DurationSec != 9300 || item.Rating != 8.1 || item.GenresJSON != `["sci-fi"]` {
		t.Fatalf("метаданные записи стёрлись: %+v", item)
	}
	got, err := st.Media.Source(ctx, sourceID)
	if err != nil {
		t.Fatalf("Source: %v", err)
	}
	if got.VCodec != "hevc" || got.ACodec != "eac3" || got.Width != 3840 ||
		got.Height != 2160 || got.BitrateKbps != 45000 || got.AudioTracksJSON != `[{"idx":1}]` {
		t.Fatalf("метаданные источника стёрлись: %+v", got)
	}
}
