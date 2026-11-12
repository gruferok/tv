// Команда orc — сервер «тонкого клиента» для Samsung Tizen TV (docs/05 §2).
//
// Флаги (docs/06 §2):
//
//	--config <path>      путь к orc.config.json (по умолчанию config/orc.config.json)
//	--migrate            применить миграции БД и выйти
//	--debug              уровень debug + дублировать логи в консоль
//	--gen-token          сгенерировать/показать токен доступа и выйти
//	--install-service    установить orc как службу Windows (использует tools/install-services.ps1)
//	--version            показать версию
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"orc/internal/api"
	"orc/internal/config"
	"orc/internal/execx"
	"orc/internal/fsmedia"
	"orc/internal/hls"
	"orc/internal/jobs"
	"orc/internal/log"
	"orc/internal/playback"
	"orc/internal/store"
	"orc/internal/torrent"
	"orc/internal/tvctl"
	"orc/internal/tvlink"
	"orc/internal/version"
)

func main() {
	var (
		configPath  = flag.String("config", filepath.Join("config", "orc.config.json"), "путь к orc.config.json")
		doMigrate   = flag.Bool("migrate", false, "применить миграции БД и выйти")
		debugMode   = flag.Bool("debug", false, "подробные логи (debug) и вывод в консоль")
		genToken    = flag.Bool("gen-token", false, "показать токен доступа и выйти")
		installSvc  = flag.Bool("install-service", false, "установить orc как службу Windows и выйти")
		showVersion = flag.Bool("version", false, "показать версию и выйти")
	)
	flag.Parse()

	if *showVersion {
		fmt.Println(version.String())
		return
	}
	if *installSvc {
		if err := installService(); err != nil {
			fmt.Fprintln(os.Stderr, "не удалось установить службу:", err)
			os.Exit(1)
		}
		return
	}

	// 1. Конфиг. При первом запуске файла может не быть — создаём дефолтный с токеном.
	if _, err := os.Stat(*configPath); errors.Is(err, os.ErrNotExist) {
		if err := bootstrapConfig(*configPath); err != nil {
			fmt.Fprintln(os.Stderr, "не удалось создать конфиг:", err)
			os.Exit(1)
		}
	}
	cfg, warnings, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "конфиг:", err)
		os.Exit(1)
	}
	if len(warnings) > 0 {
		fmt.Fprintln(os.Stderr, "предупреждение: неизвестные поля конфига:", warnings)
	}
	if _, err := cfg.EnsureToken(); err != nil {
		fmt.Fprintln(os.Stderr, "не удалось подготовить токен:", err)
		os.Exit(1)
	}
	if *genToken {
		fmt.Println(cfg.Token())
		return
	}
	if *debugMode {
		cfg.Log.Level = "debug"
	}

	// 2. Логи.
	lg, err := log.New(log.Options{
		Level: cfg.Log.Level, Dir: cfg.Resolve(cfg.Log.Dir), KeepDays: cfg.Log.KeepDays,
		ToStderr: *debugMode || isInteractive(),
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "не удалось открыть лог:", err)
		os.Exit(1)
	}
	defer func() { _ = lg.Close() }()

	lg.Info("orc запускается",
		"version", version.String(), "os", runtime.GOOS, "arch", runtime.GOARCH, "config", cfg.Path)
	if len(warnings) > 0 {
		lg.Warn("в конфиге есть неизвестные поля", "fields", warnings)
	}

	// 3. БД.
	st, err := store.Open(cfg.Resolve(filepath.Join("data", "library.db")))
	if err != nil {
		lg.Error("не удалось открыть базу", "err", err.Error())
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()
	lg.Info("база готова", "path", st.Path, "schemaVersion", store.SchemaVersion)
	if *doMigrate {
		fmt.Println("миграции применены:", store.SchemaVersion)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 4. Менеджер задач + супервизор процессов.
	jobMgr := jobs.NewManager(st, lg, 2)
	jobMgr.Start(ctx)
	defer jobMgr.Stop()
	sup := execx.New(lg)

	// 5. Раздатчик файлов («полка»).
	files := fsmedia.New(cfg.Files, st, lg)

	// 6. Торрент-мотор (TorrServer). Если бинарника/сервиса нет — orc всё равно стартует:
	// без торрентов останутся локальные файлы, а /health покажет torrserver: down.
	engine, terr := torrent.New(cfg.TorrServer, lg)
	if terr != nil {
		lg.Warn("торрент-мотор недоступен", "err", terr.Error())
	}
	var engineIface torrent.Engine
	if engine != nil {
		engineIface = engine
	}

	// 7. Профиль ТВ, resolver, HLS-прокси, реестр сессий.
	tvProfile := config.DefaultTVProfile(cfg)
	resolver := playback.NewResolver(cfg, tvProfile, engineIface, lg)
	registry := playback.NewRegistry(lg)
	hlsProxy := hls.New(cfg, engineIface, registry, sup, lg, cfg.Resolve(filepath.Join("data", "cache", "hls")))
	defer hlsProxy.StopAll()

	// 8. Канал «панель ↔ приложение» и ТВ как устройство (docs/12 §5).
	// Оба необязательны: если tv.ip не заполнен, orc работает как раньше,
	// а /api/v1/tv/remote/* честно отвечает 503 UPSTREAM_DOWN.
	link := tvlink.New(lg, time.Duration(cfg.TVLink.CommandTtlSec)*time.Second, 200)
	// Токен паринга WS-remote приходит от ТВ один раз («Разрешить» на экране) —
	// сразу пишем его в конфиг, иначе после перезапуска orc париться заново.
	cfgPath := cfg.Path
	tvClient := tvctl.New(cfg.TV, lg, func(token string) {
		if err := cfg.SaveTVToken(token); err != nil {
			lg.Warn("не удалось сохранить токен ТВ в конфиг", "err", err.Error())
			return
		}
		lg.Info("ТВ: токен паринга сохранён в конфиг", "config", cfgPath)
	})
	defer tvClient.Close()

	// 9. HTTP.
	srv := api.New(&api.Deps{
		Cfg: cfg, Store: st, Log: lg, Jobs: jobMgr, Files: files,
		Torrent: engineIface, Registry: registry, Resolver: resolver, HLS: hlsProxy,
		TV: tvProfile, Link: link, TVCtl: tvClient, Started: time.Now().UTC(),
	})
	if err := srv.Start(); err != nil {
		lg.Error("не удалось поднять HTTP-серверы", "err", err.Error())
		os.Exit(1)
	}

	// 10. Домохозяйство: закрываем сессии без heartbeat, чистим кэш HLS.
	go housekeeping(ctx, registry, hlsProxy, st, lg)

	// 11. Ожидание сигнала и корректное выключение.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	lg.Info("останавливаюсь по сигналу")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	srv.Shutdown(shutdownCtx)
	hlsProxy.StopAll()
	sup.StopAll(3 * time.Second)
	// Небольшая пауза, чтобы фоновые записи в БД успели завершиться.
	time.Sleep(300 * time.Millisecond)
}

// housekeeping — периодические фоновые действия orc.
func housekeeping(ctx context.Context, reg *playback.Registry, hlsProxy *hls.Proxy, st *store.Store, lg *log.Logger) {
	sessionTick := time.NewTicker(15 * time.Second)
	cleanTick := time.NewTicker(6 * time.Hour)
	defer sessionTick.Stop()
	defer cleanTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sessionTick.C:
			// 30 с без heartbeat — сессия мертва (телевизор выключили, сеть пропала).
			for _, id := range reg.Reap(30 * time.Second) {
				hlsProxy.Stop(id)
				// Запись прогресса должна быть закрыта: иначе она навсегда
				// остаётся «идущей» и портит историю (ревью 2026-10-29, C10).
				if st != nil {
					if err := st.Playback.Finish(context.WithoutCancel(ctx), id, 0, 0); err != nil {
						lg.Warn("не удалось закрыть сессию прогресса", "session", id, "err", err.Error())
					}
				}
			}
		case <-cleanTick.C:
			if n, err := hlsProxy.CleanupCache(14 * 24 * time.Hour); err != nil {
				lg.Warn("не удалось почистить кэш HLS", "err", err.Error())
			} else if n > 0 {
				lg.Info("кэш HLS почищен", "removed", n)
			}
			// «Сиротские» записи прогресса (без записи каталога) старше 30 дней
			// больше не нужны; история реальных просмотров не удаляется.
			if st != nil {
				if n, err := st.Playback.PruneOrphans(context.WithoutCancel(ctx), time.Now().AddDate(0, 0, -30)); err != nil {
					lg.Warn("не удалось почистить записи прогресса", "err", err.Error())
				} else if n > 0 {
					lg.Info("удалены устаревшие записи прогресса", "removed", n)
				}
			}
		}
	}
}

// bootstrapConfig создаёт конфиг по умолчанию с уже сгенерированным токеном.
func bootstrapConfig(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	cfg := config.Default()
	cfg.Path = path
	if _, err := cfg.EnsureToken(); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "создан новый конфиг: %s\n", path)
	fmt.Fprintf(os.Stderr, "токен доступа (введите на ТВ в «Настройки → Сервер»): %s\n", cfg.Token())
	return nil
}

// isInteractive — запущены ли мы из консоли (служба Windows — нет).
func isInteractive() bool {
	st, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}
