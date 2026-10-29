package fsmedia

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/store"
)

func TestFullScanPreservesEnrichedMetadataAndPreciseMTime(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	path := filepath.Join(root, "Дюна.2021.mkv")
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatalf("write media: %v", err)
	}
	wantMTime := time.Date(2024, time.January, 2, 3, 4, 5, 678901234, time.UTC)
	if err := os.Chtimes(path, wantMTime, wantMTime); err != nil {
		t.Fatalf("set mtime: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat media: %v", err)
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	fs := New(config.Files{Roots: []string{root}}, st, nil)
	if _, err := fs.Scan(ctx, nil, "full", nil); err != nil {
		t.Fatalf("initial full scan: %v", err)
	}

	itemID := ItemIDFor(path)
	sourceID := SourceIDFor(path)
	enrichedItem := store.MediaItem{
		ID: itemID, Kind: "movie", Title: "Dune: Part Two", OrigTitle: "Dune: Part Two",
		Year: 2024, TMDBID: 693134, Overview: "Обогащённое описание",
		PosterLocal: "posters/dune.jpg", DurationSec: 9960, Rating: 8.2,
		GenresJSON: `["sci-fi"]`,
	}
	enrichedSource := store.MediaSource{
		ID: sourceID, MediaItemID: itemID, Type: "file", Path: path,
		Size: info.Size(), MTime: info.ModTime().UTC(), Container: ".mkv",
		VCodec: "hevc", ACodec: "eac3", Width: 3840, Height: 2160,
		BitrateKbps: 18000, AudioTracksJSON: `[{"lang":"ru"}]`, HDR: "hdr10",
	}
	if err := st.Media.UpsertItem(ctx, enrichedItem); err != nil {
		t.Fatalf("enrich media item: %v", err)
	}
	if err := st.Media.AddSource(ctx, enrichedSource); err != nil {
		t.Fatalf("enrich media source: %v", err)
	}

	if _, err := fs.Scan(ctx, nil, "full", nil); err != nil {
		t.Fatalf("second full scan: %v", err)
	}
	gotItem, err := st.Media.Item(ctx, itemID)
	if err != nil {
		t.Fatalf("read media item: %v", err)
	}
	if gotItem.Title != enrichedItem.Title || gotItem.Year != enrichedItem.Year ||
		gotItem.OrigTitle != enrichedItem.OrigTitle || gotItem.TMDBID != enrichedItem.TMDBID ||
		gotItem.Overview != enrichedItem.Overview || gotItem.PosterLocal != enrichedItem.PosterLocal ||
		gotItem.DurationSec != enrichedItem.DurationSec || gotItem.Rating != enrichedItem.Rating ||
		gotItem.GenresJSON != enrichedItem.GenresJSON {
		t.Errorf("full scan erased item metadata: %+v", gotItem)
	}
	gotSource, err := st.Media.Source(ctx, sourceID)
	if err != nil {
		t.Fatalf("read media source: %v", err)
	}
	if gotSource.VCodec != enrichedSource.VCodec || gotSource.ACodec != enrichedSource.ACodec ||
		gotSource.Width != enrichedSource.Width || gotSource.Height != enrichedSource.Height ||
		gotSource.BitrateKbps != enrichedSource.BitrateKbps ||
		gotSource.AudioTracksJSON != enrichedSource.AudioTracksJSON || gotSource.HDR != enrichedSource.HDR {
		t.Errorf("full scan erased source metadata: %+v", gotSource)
	}
	if !gotSource.MTime.Equal(info.ModTime().UTC()) {
		t.Errorf("stored mtime = %s, want exact filesystem mtime %s", gotSource.MTime.Format(time.RFC3339Nano), info.ModTime().UTC().Format(time.RFC3339Nano))
	}

	result, err := fs.Scan(ctx, nil, "incremental", nil)
	if err != nil {
		t.Fatalf("incremental scan: %v", err)
	}
	if result.Unchanged != 1 || result.Sources != 0 {
		t.Errorf("same file should be skipped by incremental scan; got unchanged=%d sources=%d", result.Unchanged, result.Sources)
	}
}
