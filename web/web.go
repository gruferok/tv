// Package web — статика веб-морды orc (админка с ПК/телефона), вшитая в бинарник.
//
// Вшивание через embed.FS даёт важное свойство: orc.exe можно скопировать одним файлом,
// без каталога web/ рядом (docs/05 §5).
package web

import (
	"embed"
	"io/fs"
)

// index.html, app.js, tv.js, style.css и fonts/ — всё, что нужно морде.
// Шрифты лежат рядом (self-hosted): морда обязана работать offline,
// без обращений к внешним CDN (tools/check-ui.py это проверяет).
//
//go:embed index.html app.js tv.js style.css fonts
var files embed.FS

// FS — файловая система со статикой (index.html в корне).
func FS() fs.FS { return files }
