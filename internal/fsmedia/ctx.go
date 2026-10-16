package fsmedia

import (
	"context"
	"net/http"
)

// ctxTODO — контекст для вызовов из не-HTTP контекста (листинг по запросу задачи).
func ctxTODO() context.Context { return context.Background() }

// ctxOf — контекст запроса (для отмены запросов к БД при разрыве соединения с ТВ).
func ctxOf(r *http.Request) context.Context {
	if r == nil {
		return context.Background()
	}
	return r.Context()
}
