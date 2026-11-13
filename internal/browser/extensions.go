package browser

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"orc/internal/log"
)

// Chrome137ExtensionWarning — предупреждение про отказ от --load-extension в branded Chrome 137+ (docs/12 §7).
const Chrome137ExtensionWarning = "в стандартных (branded) сборках Chrome начиная с версии 137 флаг --load-extension отключён; orc подключает распакованные MV3-расширения через CDP Extensions.loadUnpacked (docs/12 §7)"

// ExtensionInfo описывает успешно проверенное и подключённое MV3-расширение.
type ExtensionInfo struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Path    string `json:"path"`
}

// ExtensionFailure описывает отклонённое при проверке/загрузке расширение.
type ExtensionFailure struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ReloadReport — сводка перечитывания каталога config/extensions/.
type ReloadReport struct {
	Loaded   []ExtensionInfo    `json:"loaded"`
	Failed   []ExtensionFailure `json:"failed"`
	Warnings []string           `json:"warnings,omitempty"`
}

type rawManifest struct {
	ManifestVersion int    `json:"manifest_version"`
	Name            string `json:"name"`
	Version         string `json:"version"`
}

// ScanExtensions читает подкаталоги extensionsDir и отбирает валидные распакованные MV3-расширения.
func ScanExtensions(dir string) ([]ExtensionInfo, []ExtensionFailure, []string) {
	loaded := make([]ExtensionInfo, 0)
	failed := make([]ExtensionFailure, 0)
	var warnings []string

	if strings.TrimSpace(dir) == "" {
		return loaded, failed, warnings
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return loaded, failed, warnings
	}

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		warnings = append(warnings, Chrome137ExtensionWarning)
	}

	for _, folder := range names {
		extDir := filepath.Join(dir, folder)
		absDir, aerr := filepath.Abs(extDir)
		if aerr == nil {
			extDir = absDir
		}
		manifestPath := filepath.Join(extDir, "manifest.json")
		raw, rerr := os.ReadFile(manifestPath)
		if rerr != nil {
			failed = append(failed, ExtensionFailure{
				Name:   folder,
				Path:   extDir,
				Reason: "отсутствует manifest.json",
			})
			continue
		}
		var mf rawManifest
		if uerr := json.Unmarshal(raw, &mf); uerr != nil {
			failed = append(failed, ExtensionFailure{
				Name:   folder,
				Path:   extDir,
				Reason: "битый JSON в manifest.json",
			})
			continue
		}
		dispName := strings.TrimSpace(mf.Name)
		if dispName == "" {
			dispName = folder
		}
		switch mf.ManifestVersion {
		case 3:
			loaded = append(loaded, ExtensionInfo{
				ID:      "mv3_" + folder,
				Name:    dispName,
				Version: strings.TrimSpace(mf.Version),
				Path:    extDir,
			})
		case 2:
			failed = append(failed, ExtensionFailure{
				Name:   dispName,
				Path:   extDir,
				Reason: "Manifest V2 отключён в Chrome 138+; установите распакованную MV3-сборку (docs/12 §7)",
			})
		default:
			failed = append(failed, ExtensionFailure{
				Name:   dispName,
				Path:   extDir,
				Reason: "поддерживаются только распакованные расширения Manifest V3 (manifest_version: 3)",
			})
		}
	}
	return loaded, failed, warnings
}

// LoadExtensionsViaCDP загружает отобранные MV3-расширения через CDP Extensions.loadUnpacked
// и пишет подробный отчёт в лог.
func LoadExtensionsViaCDP(ctx context.Context, cdp *CDPClient, dir string, lg *log.Logger) ReloadReport {
	candidates, failed, warnings := ScanExtensions(dir)
	loaded := make([]ExtensionInfo, 0, len(candidates))

	if len(warnings) > 0 && lg != nil {
		lg.Info("загрузка расширений фонового браузера", "note", Chrome137ExtensionWarning)
	}

	for _, cand := range candidates {
		if cdp == nil {
			loaded = append(loaded, cand)
			continue
		}
		var res struct {
			ID string `json:"id"`
		}
		err := cdp.Call(ctx, "", "Extensions.loadUnpacked", map[string]any{"path": cand.Path}, &res)
		if err != nil {
			failed = append(failed, ExtensionFailure{
				Name:   cand.Name,
				Path:   cand.Path,
				Reason: "CDP Extensions.loadUnpacked: " + err.Error(),
			})
			if lg != nil {
				lg.Warn("расширение браузера отклонено CDP", "name", cand.Name, "reason", err.Error())
			}
			continue
		}
		if res.ID != "" {
			cand.ID = res.ID
		}
		loaded = append(loaded, cand)
		if lg != nil {
			lg.Info("расширение браузера подключено", "id", cand.ID, "name", cand.Name, "version", cand.Version)
		}
	}

	for _, f := range failed {
		if lg != nil && !strings.HasPrefix(f.Reason, "CDP ") {
			lg.Warn("расширение браузера пропущено", "name", f.Name, "reason", f.Reason)
		}
	}

	return ReloadReport{
		Loaded:   loaded,
		Failed:   failed,
		Warnings: warnings,
	}
}
