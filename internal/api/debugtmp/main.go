package main

import (
"fmt"
"net/http"
"net/http/httptest"
"os"
"path/filepath"
"strings"

"orc/internal/api"
"orc/internal/config"
"orc/internal/fsmedia"
)

func main() {
base, _ := os.MkdirTemp("", "dbg")
oldRoot := filepath.Join(base, "Movies")
newRoot := filepath.Join(base, "Films")
os.MkdirAll(oldRoot, 0o755)
os.MkdirAll(newRoot, 0o755)
cfg := config.Default()
cfg.Auth.Disabled = true
cfg.Files.Roots = []string{oldRoot}
readOnly := filepath.Join(base, "ro")
os.MkdirAll(readOnly, 0o755)
cfg.Path = filepath.Join(readOnly, "orc.config.json")
os.Chmod(readOnly, 0o500)
srv := api.New(&api.Deps{Cfg: cfg, Files: fsmedia.New(cfg.Files, nil, nil), TV: config.DefaultTVProfile(cfg)})
req := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"files":{"roots":["`+newRoot+`"]}}`))
rec := httptest.NewRecorder()
srv.Mux().ServeHTTP(rec, req)
fmt.Println("code:", rec.Code)
b := rec.Body.String()
if len(b) > 300 { b = b[:300] }
fmt.Println("body:", b)
fmt.Println("runtime roots:", cfg.Files.Roots)
}
