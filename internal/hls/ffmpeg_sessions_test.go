package hls

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/execx"
	"orc/internal/playback"
)

// stubFFmpeg создаёт исполняемый скрипт-заглушку ffmpeg: он пишет сегменты и
// master.m3u8 в каталог из -hls_segment_filename, затем живёт, пока его не
// остановят. ORC_STUB_FAIL=1 — «ffmpeg умер, не записав ни сегмента».
func stubFFmpeg(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("скрипт-заглушка ffmpeg пишется под sh")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ffmpeg-stub.sh")
	script := `#!/bin/sh
seg=""
last=""
while [ $# -gt 0 ]; do
  case "$1" in
    -hls_segment_filename) shift; seg="$1" ;;
  esac
  last="$1"
  shift
done
if [ -n "$ORC_STUB_FAIL" ]; then
  echo "stub: нет входного потока" >&2
  exit 1
fi
d=$(dirname "$seg")
mkdir -p "$d"
i=0
while [ $i -lt 3 ]; do
  printf 'segment-%s' "$i" > "$d/$(printf 'seg-%06d.ts' "$i")"
  i=$((i+1))
done
printf '#EXTM3U\n#EXT-X-VERSION:3\n' > "$last"
trap 'exit 0' TERM INT
while :; do sleep 1; done
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("не записать заглушку: %v", err)
	}
	return path
}

func newTestProxy(t *testing.T, ffmpeg string, maxConcurrent, cacheSegments int) *Proxy {
	t.Helper()
	base := t.TempDir()
	cfg := config.Default()
	cfg.Path = filepath.Join(base, "config", "orc.config.json")
	cfg.FFmpeg.Path = ffmpeg
	cfg.FFmpeg.MaxConcurrent = maxConcurrent
	cfg.Playback.PlayTimeoutSec = 10
	cfg.Playback.HLSCacheSegments = cacheSegments
	cfg.Log.Dir = "logs"
	return New(cfg, nil, nil, execx.New(nil), nil, filepath.Join(base, "data", "cache", "hls"))
}

func session(id string) *playback.Session {
	return &playback.Session{ID: id, Mode: playback.ModeRemux, SourceType: "file"}
}

// Две сессии одновременно — это два ffmpeg. Раньше обе запускались с ключом
// "ffmpeg", и вторая получала «ffmpeg уже запущен» (ревью 2026-10-29, C06).
func TestTwoSessionsRunInParallel(t *testing.T) {
	p := newTestProxy(t, stubFFmpeg(t), 2, 12)
	defer p.StopAll()
	src := LocalSource{Path: "/tmp/movie.mkv"}

	s1, s2 := session("s_aaaaaa"), session("s_bbbbbb")
	if err := p.Start(context.Background(), s1, src); err != nil {
		t.Fatalf("первая сессия: %v", err)
	}
	if err := p.Start(context.Background(), s2, src); err != nil {
		t.Fatalf("вторая сессия не должна упираться в ключ ffmpeg: %v", err)
	}
	for _, id := range []string{s1.ID, s2.ID} {
		if proc, ok := p.sup.Get("ffmpeg-" + id); !ok || !proc.Running() {
			t.Fatalf("процесс сессии %s не зарегистрирован под своим ключом", id)
		}
	}
}

// Повторный старт той же сессии не должен плодить второй ffmpeg.
func TestSecondStartSameSessionRejected(t *testing.T) {
	p := newTestProxy(t, stubFFmpeg(t), 2, 12)
	defer p.StopAll()
	s := session("s_cccccc")
	if err := p.Start(context.Background(), s, LocalSource{Path: "/tmp/movie.mkv"}); err != nil {
		t.Fatalf("первый старт: %v", err)
	}
	err := p.Start(context.Background(), s, LocalSource{Path: "/tmp/movie.mkv"})
	if !errors.Is(err, ErrSessionRunning) {
		t.Fatalf("повторный старт: %v, ожидалась ErrSessionRunning", err)
	}
}

// maxConcurrent обязан ограничивать число одновременных потоков.
func TestMaxConcurrentIsEnforced(t *testing.T) {
	p := newTestProxy(t, stubFFmpeg(t), 2, 12)
	defer p.StopAll()
	src := LocalSource{Path: "/tmp/movie.mkv"}
	var ids []string
	for _, id := range []string{"s_111111", "s_222222"} {
		if err := p.Start(context.Background(), session(id), src); err != nil {
			t.Fatalf("старт %s: %v", id, err)
		}
		ids = append(ids, id)
	}
	if err := p.Start(context.Background(), session("s_333333"), src); !errors.Is(err, ErrTooManyStreams) {
		t.Fatalf("третий поток: %v, ожидалась ErrTooManyStreams", err)
	}
	// Освободили слот — третий старт проходит.
	p.Stop(ids[0])
	if err := p.Start(context.Background(), session("s_333333"), src); err != nil {
		t.Fatalf("после Stop старт: %v", err)
	}
}

// Если ffmpeg умер до первых сегментов, Start возвращает ошибку и НЕ оставляет
// ни живой процесс, ни запись в procs (раньше процесс жил до /stop).
func TestFailedStartStopsProcess(t *testing.T) {
	p := newTestProxy(t, stubFFmpeg(t), 2, 12)
	defer p.StopAll()
	t.Setenv("ORC_STUB_FAIL", "1")
	s := session("s_dddddd")
	err := p.Start(context.Background(), s, LocalSource{Path: "/tmp/movie.mkv"})
	if err == nil {
		t.Fatal("ожидалась ошибка старта ffmpeg")
	}
	p.mu.Lock()
	proc, ok := p.procs[s.ID]
	stub, stubOK := p.sup.Get("ffmpeg-" + s.ID)
	p.mu.Unlock()
	if ok {
		t.Fatalf("после неуспешного старта в procs остался процесс %v", proc)
	}
	if stubOK && stub.Running() {
		t.Fatal("после неуспешного старта процесс ffmpeg продолжает работать")
	}
}

// Параметры ffmpeg: окно из hlsCacheSegments и удаление старых сегментов —
// иначе кэш растёт без границы (docs/06 §6, п. 3; находка 08).
func TestFFmpegArgsLimitSegmentCache(t *testing.T) {
	p := newTestProxy(t, "ffmpeg", 2, 12)
	args := strings.Join(p.ffmpegArgs(session("s_eeeeee"), LocalSource{Path: "movie.mkv"}, "/cache/s_eeeeee"), " ")
	for _, want := range []string{"-hls_list_size 12", "delete_segments", "-re -i movie.mkv"} {
		if !strings.Contains(args, want) {
			t.Errorf("в аргументах ffmpeg нет %q:\n%s", want, args)
		}
	}
	if strings.Contains(args, "-hls_playlist_type") {
		t.Errorf("EVENT-плейлист не ограничивает кэш:\n%s", args)
	}
	// Ноль/мусор в конфиге — используем безопасное окно по умолчанию.
	p.cfg.Playback.HLSCacheSegments = 0
	if got := strings.Join(p.ffmpegArgs(session("s_eeeeee"), LocalSource{Path: "movie.mkv"}, "/cache/s_eeeeee"), " "); !strings.Contains(got, "-hls_list_size 12") {
		t.Errorf("при нулевом hlsCacheSegments окно не подставлено:\n%s", got)
	}
}

// Процесс, завершившийся сам, снимает запись о себе: иначе StopAll/лимит
// считают мёртвый процесс живым.
func TestFinishedProcessIsForgotten(t *testing.T) {
	p := newTestProxy(t, stubFFmpeg(t), 2, 12)
	defer p.StopAll()
	s := session("s_ffffff")
	if err := p.Start(context.Background(), s, LocalSource{Path: "/tmp/movie.mkv"}); err != nil {
		t.Fatalf("старт: %v", err)
	}
	if err := p.sup.Stop("ffmpeg-"+s.ID, 3*time.Second); err != nil {
		t.Fatalf("остановка: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		p.mu.Lock()
		_, ok := p.procs[s.ID]
		p.mu.Unlock()
		if !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("запись о завершившемся процессе осталась в procs")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
