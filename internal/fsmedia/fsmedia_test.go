package fsmedia

import (
	"os"
	"path/filepath"
	"testing"

	"orc/internal/config"

	"orc/internal/store"
	"sync"
)

// contentType решает, с каким Content-Type отдаём файл ТВ. Ошибка здесь — это
// либо отказ плеера, либо попытка скачать вместо показа.
func TestContentType(t *testing.T) {
	cases := []struct{ path, want string }{
		{"D:/m/Дюна.mkv", "video/x-matroska"},
		{"D:/m/Дюна.MKV", "video/x-matroska"},
		{"D:/m/film.mp4", "video/mp4"},
		{"D:/m/film.m4v", "video/mp4"},
		{"D:/m/stream.ts", "video/mp2t"},
		{"D:/m/old.avi", "video/x-msvideo"},
		{"D:/m/clip.mov", "video/quicktime"},
		{"D:/m/subs.srt", "application/x-subrip"},
		{"D:/m/subs.vtt", "text/vtt; charset=utf-8"},
		// Не-медиа и файлы без расширения отдаём потоком байтов: браузер
		// скачает файл, а не попытается его проиграть.
		{"D:/m/notes.txt", "application/octet-stream"},
		{"D:/m/noext", "application/octet-stream"},
		{"", "application/octet-stream"},
	}
	for _, c := range cases {
		if got := contentType(c.path); got != c.want {
			t.Errorf("contentType(%q) = %q, ожидалось %q", c.path, got, c.want)
		}
	}
}

// sortEntries: каталоги всегда выше файлов — с пульта это единственный способ
// не потеряться в списке. Внутри группы — по выбранному полю.
func TestSortEntriesByName(t *testing.T) {
	in := []Entry{
		{Type: "file", Name: "b.mkv"},
		{Type: "dir", Name: "z-dir"},
		{Type: "file", Name: "a.mkv"},
		{Type: "dir", Name: "a-dir"},
	}
	sortEntries(in, "name")
	want := []string{"a-dir", "z-dir", "a.mkv", "b.mkv"}
	for i, w := range want {
		if in[i].Name != w {
			t.Fatalf("позиция %d = %q, ожидалось %q (весь список: %v)", i, in[i].Name, w, names(in))
		}
	}
}

func TestSortEntriesBySizeDesc(t *testing.T) {
	in := []Entry{
		{Type: "file", Name: "small.mkv", Size: 10},
		{Type: "dir", Name: "dir", Size: 1},
		{Type: "file", Name: "big.mkv", Size: 100},
	}
	sortEntries(in, "size")
	// Каталог первый, затем файлы по убыванию размера.
	if in[0].Type != "dir" {
		t.Fatalf("каталог должен быть первым, получили %q", in[0].Name)
	}
	if in[1].Name != "big.mkv" || in[2].Name != "small.mkv" {
		t.Fatalf("порядок по размеру: %v", names(in))
	}
}

func TestSortEntriesByDateDesc(t *testing.T) {
	in := []Entry{
		{Type: "file", Name: "old.mkv", MTime: "2020-01-01T00:00:00Z"},
		{Type: "file", Name: "new.mkv", MTime: "2026-01-01T00:00:00Z"},
	}
	sortEntries(in, "date")
	if in[0].Name != "new.mkv" {
		t.Fatalf("по дате ожидалось «сначала новые», получили %v", names(in))
	}
}

func TestSortEntriesStable(t *testing.T) {
	// Одинаковые имена (бывает на разных дисках) не должны меняться местами
	// между вызовами: sort.SliceStable это гарантирует, проверяем, что не сломано.
	in := []Entry{
		{Type: "file", Name: "same.mkv", Size: 1},
		{Type: "file", Name: "same.mkv", Size: 2},
	}
	sortEntries(in, "size")
	sortEntries(in, "size")
	if in[0].Size != 2 || in[1].Size != 1 {
		t.Fatalf("неустойчивая сортировка: %v", []int64{in[0].Size, in[1].Size})
	}
}

func names(list []Entry) []string {
	out := make([]string, 0, len(list))
	for _, e := range list {
		out = append(out, e.Name)
	}
	return out
}

// TestAllowedRespectsRoots — «полка» отдаёт файлы только внутри разрешённых корней
// (docs/06 §2). Лексическая часть проверки: сам корень и всё под ним — можно,
// «соседний» путь с тем же началом («MoviesOther» при корне «Movies») — нельзя.
func TestAllowedRespectsRoots(t *testing.T) {
	dir := t.TempDir()
	srv := New(config.Files{Roots: []string{dir}}, nil, nil)

	inside := filepath.Join(dir, "фильм.mkv")
	if !srv.Allowed(inside) {
		t.Fatalf("файл внутри корня отклонён: %s", inside)
	}
	if !srv.Allowed(dir) {
		t.Fatalf("сам корень отклонён: %s", dir)
	}
	sibling := dir + "Other"
	if srv.Allowed(filepath.Join(sibling, "x.mkv")) {
		t.Fatalf("путь-сосед принят: %s", sibling)
	}
	if srv.Allowed("") {
		t.Fatal("пустой путь принят")
	}
}

// TestAllowedRejectsSymlinkEscape — симлинк внутри корня не должен выводить за
// корень: иначе достаточно ссылки, чтобы отдать любой файл ПК на ТВ.
func TestAllowedRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.mkv")
	if err := os.WriteFile(secret, []byte("x"), 0o600); err != nil {
		t.Fatalf("не удалось создать файл вне корня: %v", err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("симлинки недоступны в этой среде: %v", err)
	}

	srv := New(config.Files{Roots: []string{root}}, nil, nil)
	if srv.Allowed(filepath.Join(link, "secret.mkv")) {
		t.Fatal("симлинк вывел за пределы разрешённого корня")
	}
}

// TestAllowedAcceptsRootThatIsSymlink — обратный случай: сам разрешённый корень
// может быть ссылкой (типичный junction D:\Movies → E:\Films). Файлы, пришедшие
// уже по физическому пути, обязаны считаться разрешёнными, иначе «полка» опустеет.
func TestAllowedAcceptsRootThatIsSymlink(t *testing.T) {
	real := t.TempDir()
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "movies")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("симлинки недоступны в этой среде: %v", err)
	}

	srv := New(config.Files{Roots: []string{link}}, nil, nil)
	physical := filepath.Join(real, "фильм.mkv")
	if !srv.Allowed(physical) {
		t.Fatalf("физический путь под корнем-ссылкой отклонён: %s", physical)
	}
	viaLink := filepath.Join(link, "фильм.mkv")
	if !srv.Allowed(viaLink) {
		t.Fatalf("путь через корень-ссылку отклонён: %s", viaLink)
	}
}

// TestGlobMatch — files.excludeGlobs раньше сравнивался подстрокой: «**/sample/**»
// исключал «Sample Movie» и «Resample», а шаблон с путём Windows не работал вовсе
// (обратный слэш оставался в пути). Проверяем оба края и «**».
func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		// приватные каталоги с путём Windows в конфиге
		{`D:\Movies\Private\*`, `D:\Movies\Private\film.mkv`, true},
		{`D:\Movies\Private\*`, `D:\Movies\Private\Sub\film.mkv`, false},
		{`D:/Movies/Private/**`, `D:/Movies/Private/Sub/film.mkv`, true},
		{`D:\Movies\Private\**`, `d:/movies/private/film.mkv`, true},
		{`D:\Movies\Private\**`, `D:\Movies\Public\film.mkv`, false},
		// «**/sample/**» — только настоящий каталог sample, а не подстрока в имени
		{`**/sample/**`, `D:/Movies/Sample/x.mkv`, true},
		{`**/sample/**`, `D:/Movies/Dune.Sample.Movie.mkv`, false},
		{`**/sample/**`, `D:/Movies/Resample/x.mkv`, false},
		// одиночный шаблон — про имя файла в любом каталоге
		{`*.tmp`, `D:/Movies/x.tmp`, true},
		{`*.tmp`, `D:/Movies/x.mkv`, false},
		{"*.nfo", "D:/Movies/Sub/readme.nfo", true},
		// шаблон каталога без «**» — сегмент пути, а не подстрока
		{`Private`, `D:/Movies/Private/film.mkv`, true},
		{`Private`, `D:/Movies/MyPrivateFilms/film.mkv`, false},
		// мусор и пустые строки не должны ничего исключать
		{"", `D:/Movies/x.mkv`, false},
		{"   ", `D:/Movies/x.mkv`, false},
		{`[`, `D:/Movies/x.mkv`, false},
	}
	for _, c := range cases {
		if got := globMatch(c.pattern, c.path); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v, ожидалось %v", c.pattern, c.path, got, c.want)
		}
	}
}

// TestMissingSourceIDs — в режиме full скан обязан помечать пропавшие файлы,
// иначе удалённый фильм навсегда висит в «полке» (MarkMissing не вызывался никем).
func TestMissingSourceIDs(t *testing.T) {
	existing := []store.MediaSource{
		{ID: "f_1", Path: `D:\Movies\a.mkv`},                  // на диске есть
		{ID: "f_2", Path: `D:\Movies\gone.mkv`},               // пропал
		{ID: "f_3", Path: `D:\Movies\old.mkv`, Missing: true}, // уже помечен — не трогаем
	}
	seen := map[string]struct{}{"f_1": {}}
	ids := missingSourceIDs(existing, seen)
	if len(ids) != 1 || ids[0] != "f_2" {
		t.Fatalf("missingSourceIDs = %v, ожидалось [f_2]", ids)
	}
	if got := missingSourceIDs(nil, seen); len(got) != 0 {
		t.Errorf("пустой каталог → %v, ожидалось пусто", got)
	}
	if got := missingSourceIDs(existing, map[string]struct{}{"f_1": {}, "f_2": {}, "f_3": {}}); len(got) != 0 {
		t.Errorf("все на месте → %v, ожидалось пусто", got)
	}
}

// TestSetRootsConcurrentWithReaders — корни меняет PUT /api/v1/config, а читают
// их листинг, раздача файлов и скан в других горутинах. Без блокировки это
// гонка на срезе (тест значим под -race).
func TestSetRootsConcurrentWithReaders(t *testing.T) {
	root := t.TempDir()
	fs := New(config.Files{Roots: []string{root}, Extensions: []string{".mkv"}}, nil, nil)

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			fs.SetRoots([]string{root, root + "-2"}, []string{"**/sample/**"}, []string{".mkv", ".mp4"})
			fs.SetRoots([]string{root}, nil, nil)
		}
		close(stop)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = fs.Roots()
			_ = fs.Allowed(filepath.Join(root, "a.mkv"))
			_ = fs.IsMediaFile("a.mkv")
			_, _ = fs.List("", "name")
		}
	}()
	wg.Wait()
}
