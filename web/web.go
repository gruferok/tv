// Package web — статика веб-морды orc (админка с ПК/телефона), вшитая в бинарник.
//
// Вшивание через embed.FS даёт важное свойство: orc.exe можно скопировать одним файлом,
// без каталога web/ рядом (docs/05 §5).
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.js tv.js style.css
var files embed.FS

// FS — файловая система со статикой (index.html в корне).
func FS() fs.FS { return files }
