module orc

go 1.22

// Единственная внешняя зависимость — чистый Go-драйвер SQLite (без CGO: важно для
// одиночного .exe на Windows). После клонирования: `go mod tidy` (скачает драйвер и создаст go.sum).
require modernc.org/sqlite v1.29.5
