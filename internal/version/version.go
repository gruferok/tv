// Package version хранит сведения о сборке (заполняется флагами -ldflags при сборке).
package version

import "fmt"

var (
	// Version — версия приложения, подставляется при сборке: -X orc/internal/version.Version=0.1.0
	Version = "0.1.0-dev"
	// Commit — git-хэш сборки.
	Commit = "unknown"
	// Date — дата сборки (RFC3339).
	Date = "unknown"
)

// String возвращает строку вида "0.1.0-dev (abc1234, 2026-10-15T10:00:00Z)".
func String() string {
	return fmt.Sprintf("%s (%s, %s)", Version, Commit, Date)
}

// UserAgent используется в исходящих HTTP-запросах (TMDB, torznab).
func UserAgent() string {
	return "orc/" + Version + " (+local media server for Samsung Tizen TV)"
}
