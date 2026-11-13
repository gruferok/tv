package catalog

import (
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// ParsedName — результат разбора имени файла или раздачи:
// название, год, разрешение (2160p/1080p/720p/480p), сезон/серия и вид карточки (movie|tv).
type ParsedName struct {
	Title      string   `json:"title"`
	Year       int      `json:"year,omitempty"`
	Resolution string   `json:"resolution,omitempty"`
	Season     int      `json:"season,omitempty"`
	Episode    int      `json:"episode,omitempty"`
	Audio      []string `json:"audio,omitempty"`
	Kind       string   `json:"kind"` // movie | tv
}

var (
	reBrackets   = regexp.MustCompile(`\[[^\]]*\]|\{[^}]*\}`)
	reSeasonEpSE = regexp.MustCompile(`(?i)(?:^|[\s._\-\(])s(\d{1,2})[\s._\-]*e(\d{1,3})(?:$|[\s._\-\)])`)
	reSeasonEpX  = regexp.MustCompile(`(?i)(?:^|[\s._\-\(])(\d{1,2})x(\d{2,3})(?:$|[\s._\-\)])`)
	reSeasonOnly = regexp.MustCompile(`(?i)(?:^|[\s._\-\(])(?:s(\d{1,2})|season[\s._\-]*(\d{1,2})|сезон[\s._\-]*(\d{1,2}))(?:$|[\s._\-\)])`)
	reEpisodeRus = regexp.MustCompile(`(?i)(?:серия|ep|episode)[\s._\-]*(\d{1,3})`)
	reRes        = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4k|uhd)\b`)
	reYear       = regexp.MustCompile(`\b((?:19|20)\d{2})\b`)
	reTechTag    = regexp.MustCompile(`(?i)\b(web[\-\s.]?dl|webrip|bdrip|brrip|bluray|blu[\-\s.]?ray|remux|hdrip|dvdrip|hdtv|sdr|hdr10\+?|hdr|dv|dovi|dolby[\s.]?vision|hevc|x265|h[\s.]?265|x264|h[\s.]?264|avc|av1|10bit|8bit|ddp5[\s.]?1|dd5[\s.]?1|eac3|ac3|aac|dts[\-\s.]?hd|dts|truehd|atmos|flac|mp3|dub|sub|rus|eng|mvo|dvo|avt|proper|repack|hybrid|imax|extended|unrated|directors[\s.]?cut)\b.*$`)
	reMultiSpace = regexp.MustCompile(`\s+`)
)

// knownMediaExts — видео-расширения, которые отрезаются перед разбором имени.
var knownMediaExts = map[string]bool{
	".mkv": true, ".mp4": true, ".avi": true, ".ts": true,
	".m4v": true, ".mov": true, ".webm": true, ".m2ts": true,
}

// ParseFilename разбирает имя медиафайла или торрент-раздачи в карточку-кандидат.
func ParseFilename(raw string) ParsedName {
	base := strings.TrimSpace(raw)
	if base == "" {
		return ParsedName{Kind: "movie"}
	}
	// Нормализуем разделители путей (Windows `\` и POSIX `/`) и берём имя последнего сегмента.
	norm := strings.ReplaceAll(base, `\`, `/`)
	base = path.Base(norm)
	ext := strings.ToLower(filepath.Ext(base))
	if knownMediaExts[ext] {
		base = strings.TrimSuffix(base, filepath.Ext(base))
	}

	out := ParsedName{Kind: "movie"}
	out.Audio = detectAudioTags(base)

	// Нормализуем точки/подчёркивания в пробелы перед поиском года/сезона/разрешения,
	// чтобы \b срабатывал на границах сегментов (в RE2 `_` входит в \w).
	work := strings.NewReplacer(".", " ", "_", " ").Replace(reBrackets.ReplaceAllString(base, " "))

	// 1. Разрешение (2160p / 4K / 1080p / 720p / 480p).
	if m := reRes.FindStringSubmatchIndex(work); m != nil {
		tok := strings.ToLower(work[m[2]:m[3]])
		if tok == "4k" || tok == "uhd" {
			out.Resolution = "2160p"
		} else {
			out.Resolution = tok
		}
	}

	// 2. Сезон/серия: S01E03, 1x03 или «Сезон 1 Серия 3».
	cutAt := len(work)
	if m := reSeasonEpSE.FindStringSubmatchIndex(work); m != nil {
		out.Season, _ = strconv.Atoi(work[m[2]:m[3]])
		out.Episode, _ = strconv.Atoi(work[m[4]:m[5]])
		out.Kind = "tv"
		if m[0] > 0 && m[0] < cutAt {
			cutAt = m[0]
		}
	} else if m := reSeasonEpX.FindStringSubmatchIndex(work); m != nil {
		out.Season, _ = strconv.Atoi(work[m[2]:m[3]])
		out.Episode, _ = strconv.Atoi(work[m[4]:m[5]])
		out.Kind = "tv"
		if m[0] > 0 && m[0] < cutAt {
			cutAt = m[0]
		}
	} else if m := reSeasonOnly.FindStringSubmatchIndex(work); m != nil {
		for g := 2; g+1 < len(m); g += 2 {
			if m[g] >= 0 {
				out.Season, _ = strconv.Atoi(work[m[g]:m[g+1]])
				break
			}
		}
		if em := reEpisodeRus.FindStringSubmatch(work); len(em) == 2 {
			out.Episode, _ = strconv.Atoi(em[1])
		}
		if out.Season > 0 {
			out.Kind = "tv"
			if m[0] > 0 && m[0] < cutAt {
				cutAt = m[0]
			}
		}
	}

	// 3. Год (берём последнее валидное вхождение в префиксе или во всей строке, чтобы «2001 A Space Odyssey 1968» дал 1968).
	if matches := reYear.FindAllStringSubmatchIndex(work, -1); len(matches) > 0 {
		pick := matches[len(matches)-1]
		if yr, err := strconv.Atoi(work[pick[2]:pick[3]]); err == nil && yr >= 1900 && yr <= 2099 {
			out.Year = yr
			if pick[0] > 0 && pick[0] < cutAt {
				cutAt = pick[0]
			}
		}
	}

	// 4. Заголовок: отрезаем хвост после года/сезона и релизные метки (WEB-DL, Remux, HEVC…).
	titlePart := work[:cutAt]
	titlePart = strings.NewReplacer(".", " ", "_", " ").Replace(titlePart)
	if m := reRes.FindStringIndex(titlePart); m != nil && m[0] > 0 {
		titlePart = titlePart[:m[0]]
	}
	titlePart = reTechTag.ReplaceAllString(titlePart, "")
	titlePart = strings.Trim(titlePart, " -–—()[]")
	titlePart = reMultiSpace.ReplaceAllString(strings.TrimSpace(titlePart), " ")
	if titlePart == "" {
		// Если вся строка состояла из числа/года (например, фильм «1917.mkv»), сохраняем основу имени.
		fallback := strings.NewReplacer(".", " ", "_", " ").Replace(base)
		fallback = reTechTag.ReplaceAllString(fallback, "")
		titlePart = reMultiSpace.ReplaceAllString(strings.TrimSpace(fallback), " ")
	}
	out.Title = titlePart
	return out
}

func detectAudioTags(s string) []string {
	low := strings.ToLower(s)
	type pair struct {
		needle string
		tag    string
	}
	checks := []pair{
		{"eac3", "eac3"}, {"ddp", "eac3"}, {"ac3", "ac3"}, {"dd5", "ac3"},
		{"dts", "dts"}, {"truehd", "truehd"}, {"flac", "flac"}, {"aac", "aac"}, {"mp3", "mp3"},
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range checks {
		if strings.Contains(low, c.needle) && !seen[c.tag] {
			seen[c.tag] = true
			out = append(out, c.tag)
		}
	}
	return out
}

// NormalizeTitle приводит название к ключу сопоставления без учёта регистра и знаков препинания.
func NormalizeTitle(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r >= 'а' && r <= 'я') || r == 'ё' {
			if r == 'ё' {
				r = 'е'
			}
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace && b.Len() > 0 {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}
