# Go-тулчейн в этой песочнице: как воспроизвести прогон гейтов

До 06:40 UTC считалось, что Go недоступен. Оказалось — ставится с pypi:

```bash
python3 -m venv /tmp/venv && /tmp/venv/bin/pip install go-bin   # go1.27.3, ~75 МБ
unzip -q /tmp/venv/lib/python*/site-packages/../*.whl -d /tmp/gobinx   # либо python3 -m zipfile -e
chmod -R +x /tmp/gobinx/go/bin /tmp/gobinx/go/pkg/tool
export GOROOT=/tmp/gobinx/go PATH=/tmp/gobinx/go/bin:$PATH
go version   # go version go1.27.3 linux/amd64
```

## Зависимость `modernc.org/sqlite` и почему шим

`proxy.golang.org`, `goproxy.io`, `go.googlesource.com`, `gitlab.com` — недоступны
(`000`/`SSL_ERROR_SYSCALL`). Доступны `github.com`, `codeload.github.com`, `pypi`, `npm`.
Поэтому модуль драйвера не скачать: `GOPROXY=off`, `go.sum` пуст.

`internal/store/store.go` делает только `_ "modernc.org/sqlite"` (регистрация драйвера)
и `sql.Open("sqlite", dsn)`; специфичного API нигде не используется. Значит достаточно
шим-модуля с тем же именем и тем же именем драйвера. Взят CGO-драйвер с GitHub:

```bash
curl -sSL -o sq.tgz https://codeload.github.com/mattn/go-sqlite3/tar.gz/refs/tags/v1.14.24
```

`go.mod`/`sqlite.go` шима — в этом каталоге (регистрирует драйвер `"sqlite"` поверх
`mattn/go-sqlite3`). Подключается **только в одноразовой копии дерева** (`/tmp/run`),
в репозиторий orc не вносится:

```
# в одноразовой копии: go.mod
module orc
go 1.22
require modernc.org/sqlite v1.29.5
require github.com/mattn/go-sqlite3 v1.14.24 // indirect
replace modernc.org/sqlite => /tmp/godeps/sqlite
replace github.com/mattn/go-sqlite3 => /tmp/godeps/go-sqlite3
```

Требуется `gcc` (в песочнице gcc 12.2, CGO работает).

## Чего этот прогон НЕ доказывает

- Драйвер подменён: поведение именно `modernc.org/sqlite` (в т.ч. WAL, `VACUUM INTO`)
  проверено чужим кодом, а не тем, что поедет на Windows;
- Windows-SCM, реальные `.ps1`, Tizen/AVPlay, живой TorrServer — не проверялись;
- Go-версия 1.27.3 против `go 1.22` в `go.mod` — совместимо, но стенд иной.
