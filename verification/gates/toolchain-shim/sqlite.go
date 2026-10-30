// Package sqlite — ТЕСТОВЫЙ ШИМ (вне репозитория orc): регистрирует драйвер с именем
// "sqlite" (как modernc.org/sqlite), но реализован поверх github.com/mattn/go-sqlite3.
// Нужен только чтобы прогнать go test ./... в песочнице, где proxy.golang.org недоступен,
// а CGO/gcc есть. В репозиторий не вносится, приёмку на Windows не заменяет.
package sqlite

import (
	"database/sql"

	sqlite3 "github.com/mattn/go-sqlite3"
)

func init() { sql.Register("sqlite", &sqlite3.SQLiteDriver{}) }
