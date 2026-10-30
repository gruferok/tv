package fsmedia

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"orc/internal/config"
)

// newScanServer собирает «полку» с одним разрешённым корнем (s.st == nil —
// «сухой» прогон, БД в этом пакете не поднимаем: драйвер здесь не нужен).
func newScanServer(t *testing.T, roots ...string) *Server {
	t.Helper()
	return New(config.Files{Roots: roots}, nil, nil)
}

// makeTree создаёт временное дерево: фильм, вложенную папку, не-медиа файл
// и скрытый каталог. Возвращает корень.
func makeTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dirs := []string{filepath.Join(root, "Фильмы")}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	files := map[string]string{
		filepath.Join(root, "Дюна.2021.1080p.mkv"):         "a",
		filepath.Join(root, "Фильмы", "Матрица.1999.mp4"):  "b",
		filepath.Join(root, "Фильмы", "readme.txt"):        "c",
		filepath.Join(root, ".hidden", "Скрытый.2001.mkv"): "d",
		filepath.Join(root, "subs", "Дюна.2021.1080p.srt"): "e",
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	return root
}

// TestScanDryRun перечисляет ровно медиа-файлы: скрытый каталог и .srt не в счёт.
// Именно от этого списка зависит, попадут ли файлы в каталог и появятся ли они
// на «Главной» — раньше скан только считал файлы и ничего не записывал.
func TestScanDryRun(t *testing.T) {
	root := makeTree(t)
	fs := newScanServer(t, root)

	res, err := fs.Scan(context.Background(), nil, "", nil)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if !res.DryRun {
		t.Fatalf("без хранилища ожидался сухой прогон, получено DryRun=false")
	}
	if res.Files != 2 {
		t.Errorf("медиа-файлов = %d, ожидалось 2 (Дюна.mkv + Матрица.mp4)", res.Files)
	}
	if res.Sources != 2 || res.Items != 2 {
		t.Errorf("источников = %d, записей = %d, ожидалось 2 и 2", res.Sources, res.Items)
	}
	if len(res.Roots) != 1 {
		t.Errorf("корней пройдено = %d, ожидался 1: %v", len(res.Roots), res.Roots)
	}
	if res.Skipped < 2 {
		t.Errorf("пропущено = %d, ожидалось минимум 2 (.txt и .srt)", res.Skipped)
	}
}

// TestScanNoRoots: пустой список корней обязан быть ошибкой, а не «успешно
// найдено 0 файлов» — иначе на ТВ это выглядит как пустая «Главная» без причины.
func TestScanNoRoots(t *testing.T) {
	fs := newScanServer(t)
	if _, err := fs.Scan(context.Background(), nil, "", nil); err != ErrNoRoots {
		t.Fatalf("Scan без корней = %v, ожидалась ErrNoRoots", err)
	}
}

// TestScanOutsideRoots: путь вне разрешённых корней не обходим, но и не валим
// весь скан — просто предупреждение (запрос мог прийти из веб-морды).
func TestScanOutsideRoots(t *testing.T) {
	root := makeTree(t)
	fs := newScanServer(t, root)
	other := t.TempDir()

	res, err := fs.Scan(context.Background(), []string{other}, "", nil)
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if res.Files != 0 {
		t.Errorf("файлов вне корня = %d, ожидалось 0", res.Files)
	}
	if len(res.Warnings) == 0 {
		t.Errorf("ожидалось предупреждение о корне вне разрешённых")
	}
}

// TestScanCancelled: отмена (перезапуск задачи из морды) не должна зависать.
func TestScanCancelled(t *testing.T) {
	root := makeTree(t)
	fs := newScanServer(t, root)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fs.Scan(ctx, nil, "", nil); err == nil {
		t.Fatalf("ожидалась ошибка отмены")
	}
}

// TestIDsAreStableAndCaseInsensitive: повторный скан на Windows не должен
// плодить дубликаты. «D:\Movies» и «d:/movies» — один и тот же файл.
func TestIDsAreStableAndCaseInsensitive(t *testing.T) {
	a := SourceIDFor(`D:\Movies\Дюна.2021.mkv`)
	b := SourceIDFor(`d:/movies/Дюна.2021.mkv`)
	if a != b {
		t.Errorf("id источника зависит от регистра/разделителей: %q != %q", a, b)
	}
	if a != SourceIDFor(`D:\Movies\Дюна.2021.mkv`) {
		t.Errorf("id источника нестабилен между вызовами")
	}
	if len(a) < 4 || a[:2] != "f_" {
		t.Errorf("id источника = %q, ожидался префикс f_", a)
	}
	if ItemIDFor(`D:\Movies\Дюна.2021.mkv`) == a {
		t.Errorf("id записи каталога совпал с id источника — разные сущности")
	}
	if HashID("t", "torrent|abc|1") != HashID("t", "torrent|abc|1") {
		t.Errorf("HashID нестабилен: история раздачи теряла бы связь с источником")
	}
	if SourceIDFor("/media/Film.mkv") == SourceIDFor("/media/film.mkv") {
		t.Errorf("POSIX-пути с разным регистром ошибочно схлопнулись в один id")
	}
}

// TestParseName — имена файлов превращаются в названия для экрана.
func TestParseName(t *testing.T) {
	cases := []struct {
		in    string
		title string
		year  int
	}{
		{`D:\Movies\Дюна.2021.2160p.WEB-DL.mkv`, "Дюна", 2021},
		{`Матрица (1999) [1080p].mkv`, "Матрица", 1999},
		{`Фильм_2020_1080p.mp4`, "Фильм", 2020},
		// «1917» и «2012» — названия фильмов, а не годы выпуска.
		{`1917.mkv`, "1917", 0},
		{`2012.mkv`, "2012", 0},
		// Год без названия перед ним не вырезаем.
		{`2021.1080p.mkv`, "2021 1080p", 0},
		{`Просто фильм.mkv`, "Просто фильм", 0},
	}
	for _, c := range cases {
		title, year := ParseName(c.in)
		if title != c.title || year != c.year {
			t.Errorf("ParseName(%q) = (%q, %d), ожидалось (%q, %d)", c.in, title, year, c.title, c.year)
		}
	}
}
