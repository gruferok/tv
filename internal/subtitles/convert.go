package subtitles

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Cue — одна реплика субтитров в абсолютной шкале времени фильма (docs/08 §5).
type Cue struct {
	StartSec float64 `json:"start"`
	EndSec   float64 `json:"end"`
	Text     string  `json:"text"`
}

var (
	srtVttTimingRE = regexp.MustCompile(`^\s*((?:\d{1,3}:)?\d{1,2}:\d{2}[.,]\d{1,3})\s*-->\s*((?:\d{1,3}:)?\d{1,2}:\d{2}[.,]\d{1,3})(?:\s|$)`)
	assDrawingRE   = regexp.MustCompile(`\\p[1-9]\d*`)
	assDrawingOff  = regexp.MustCompile(`\\p0\b`)
	assItalicOn    = regexp.MustCompile(`\\i1\b`)
	assItalicOff   = regexp.MustCompile(`\\i0\b`)
	assBoldOn      = regexp.MustCompile(`\\b(?:1|[5-9]\d\d)\b`)
	assBoldOff     = regexp.MustCompile(`\\b0\b`)
	assUnderOn     = regexp.MustCompile(`\\u1\b`)
	assUnderOff    = regexp.MustCompile(`\\u0\b`)
	htmlTagRE      = regexp.MustCompile(`<[^>]*>`)
	braceTagRE     = regexp.MustCompile(`\{[^}]*\}`)
)

// ConvertToCues декодирует байты в UTF-8 и разбирает реплики SRT, ASS/SSA или WebVTT.
func ConvertToCues(format string, raw []byte) []Cue {
	text := ToUTF8(raw)
	if strings.TrimSpace(text) == "" {
		return []Cue{}
	}
	fmtLow := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(format)), ".")
	var cues []Cue
	switch fmtLow {
	case "ass", "ssa":
		cues = ParseASS(text)
	case "vtt", "webvtt":
		cues = ParseVTT(text)
	case "srt", "subrip", "mov_text", "text":
		cues = ParseSRT(text)
	default:
		trimmed := strings.TrimSpace(text)
		switch {
		case strings.HasPrefix(trimmed, "WEBVTT"):
			cues = ParseVTT(text)
		case containsASSSection(text):
			cues = ParseASS(text)
		default:
			cues = ParseSRT(text)
		}
	}
	if len(cues) == 0 {
		return []Cue{}
	}
	sort.SliceStable(cues, func(i, j int) bool {
		if cues[i].StartSec != cues[j].StartSec {
			return cues[i].StartSec < cues[j].StartSec
		}
		return cues[i].EndSec < cues[j].EndSec
	})
	return cues
}

// ConvertToVTT декодирует входной файл/поток субтитров и собирает канонический WebVTT.
func ConvertToVTT(format string, raw []byte) (string, []Cue) {
	cues := ConvertToCues(format, raw)
	return RenderVTT(cues), cues
}

func containsASSSection(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "[events]") && strings.Contains(low, "dialogue:")
}

// ParseSRT разбирает SubRip (.srt) в срез реплик.
func ParseSRT(text string) []Cue {
	text = normalizeNewlines(strings.TrimPrefix(text, "\uFEFF"))
	blocks := splitCueBlocks(text)
	out := make([]Cue, 0, len(blocks))
	for _, blk := range blocks {
		lines := strings.Split(blk, "\n")
		for i, line := range lines {
			m := srtVttTimingRE.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			start, ok1 := parseTimestamp(m[1])
			end, ok2 := parseTimestamp(m[2])
			if !ok1 || !ok2 || end < start {
				break
			}
			body := cleanCueLines(lines[i+1:])
			if body != "" {
				out = append(out, Cue{StartSec: start, EndSec: end, Text: body})
			}
			break
		}
	}
	return out
}

// ParseVTT разбирает WebVTT (.vtt) в срез реплик, пропуская шапку и NOTE/STYLE/REGION.
func ParseVTT(text string) []Cue {
	text = normalizeNewlines(strings.TrimPrefix(text, "\uFEFF"))
	blocks := splitCueBlocks(text)
	out := make([]Cue, 0, len(blocks))
	for bi, blk := range blocks {
		trimmed := strings.TrimSpace(blk)
		if trimmed == "" {
			continue
		}
		if bi == 0 && strings.HasPrefix(trimmed, "WEBVTT") {
			// Если таймкод случайно отделён одним переводом строки от шапки WEBVTT, не теряем его.
			idx := strings.IndexByte(trimmed, '\n')
			if idx < 0 {
				continue
			}
			rest := strings.TrimSpace(trimmed[idx+1:])
			if !srtVttTimingRE.MatchString(firstLine(rest)) {
				continue
			}
			blk = rest
		}
		head := firstLine(trimmed)
		if strings.HasPrefix(head, "NOTE") || strings.HasPrefix(head, "STYLE") || strings.HasPrefix(head, "REGION") {
			continue
		}
		lines := strings.Split(blk, "\n")
		for i, line := range lines {
			m := srtVttTimingRE.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			start, ok1 := parseTimestamp(m[1])
			end, ok2 := parseTimestamp(m[2])
			if !ok1 || !ok2 || end < start {
				break
			}
			body := cleanCueLines(lines[i+1:])
			if body != "" {
				out = append(out, Cue{StartSec: start, EndSec: end, Text: body})
			}
			break
		}
	}
	return out
}

// ParseASS разбирает секцию [Events] форматов SubStation Alpha (.ass / .ssa).
func ParseASS(text string) []Cue {
	text = normalizeNewlines(strings.TrimPrefix(text, "\uFEFF"))
	lines := strings.Split(text, "\n")

	inEvents := false
	startIdx, endIdx, textIdx, numCols := 1, 2, 9, 10
	out := make([]Cue, 0, 64)

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inEvents = strings.EqualFold(line, "[Events]")
			continue
		}
		if !inEvents {
			continue
		}
		if len(line) >= 7 && strings.EqualFold(line[:7], "Format:") {
			cols := strings.Split(line[7:], ",")
			if len(cols) >= 3 {
				sCol, eCol, tCol := -1, -1, -1
				for idx, c := range cols {
					switch strings.ToLower(strings.TrimSpace(c)) {
					case "start":
						sCol = idx
					case "end":
						eCol = idx
					case "text":
						tCol = idx
					}
				}
				if sCol >= 0 && eCol >= 0 && tCol >= 0 {
					startIdx, endIdx, textIdx, numCols = sCol, eCol, tCol, len(cols)
				}
			}
			continue
		}
		if len(line) >= 9 && strings.EqualFold(line[:9], "Dialogue:") {
			rest := strings.TrimLeft(line[9:], " \t")
			fields := strings.SplitN(rest, ",", numCols)
			if len(fields) <= textIdx || len(fields) <= startIdx || len(fields) <= endIdx {
				continue
			}
			start, ok1 := parseTimestamp(strings.TrimSpace(fields[startIdx]))
			end, ok2 := parseTimestamp(strings.TrimSpace(fields[endIdx]))
			if !ok1 || !ok2 || end < start {
				continue
			}
			cleaned := cleanASSText(fields[textIdx])
			if cleaned != "" {
				out = append(out, Cue{StartSec: start, EndSec: end, Text: cleaned})
			}
		}
	}
	return out
}

func cleanASSText(raw string) string {
	// Обрабатываем override-блоки {...}: векторные рисунки (\p1..\p9) вырезаем
	// вместе с координатами полигонов до \p0 или конца строки, а базовые стили
	// (\i1/\i0, \b1/\b0, \u1/\u0) превращаем в WebVTT-теги.
	var b strings.Builder
	b.Grow(len(raw))
	drawing := false
	italic, bold, under := false, false, false

	i := 0
	for i < len(raw) {
		openIdx := strings.IndexByte(raw[i:], '{')
		if openIdx < 0 {
			if !drawing {
				b.WriteString(raw[i:])
			}
			break
		}
		if !drawing && openIdx > 0 {
			b.WriteString(raw[i : i+openIdx])
		}
		tagStart := i + openIdx
		closeRel := strings.IndexByte(raw[tagStart:], '}')
		if closeRel < 0 {
			if !drawing {
				b.WriteString(raw[tagStart:])
			}
			break
		}
		tagBody := raw[tagStart+1 : tagStart+closeRel]
		i = tagStart + closeRel + 1

		if assDrawingRE.MatchString(tagBody) {
			drawing = true
			continue
		}
		if assDrawingOff.MatchString(tagBody) {
			drawing = false
		}
		if drawing {
			continue
		}
		if assItalicOn.MatchString(tagBody) && !italic {
			b.WriteString("<i>")
			italic = true
		} else if assItalicOff.MatchString(tagBody) && italic {
			b.WriteString("</i>")
			italic = false
		}
		if assBoldOn.MatchString(tagBody) && !bold {
			b.WriteString("<b>")
			bold = true
		} else if assBoldOff.MatchString(tagBody) && bold {
			b.WriteString("</b>")
			bold = false
		}
		if assUnderOn.MatchString(tagBody) && !under {
			b.WriteString("<u>")
			under = true
		} else if assUnderOff.MatchString(tagBody) && under {
			b.WriteString("</u>")
			under = false
		}
	}
	if under {
		b.WriteString("</u>")
	}
	if bold {
		b.WriteString("</b>")
	}
	if italic {
		b.WriteString("</i>")
	}

	s := b.String()
	s = strings.ReplaceAll(s, `\N`, "\n")
	s = strings.ReplaceAll(s, `\n`, "\n")
	s = strings.ReplaceAll(s, `\h`, " ")
	return cleanCueLines(strings.Split(s, "\n"))
}

func cleanCueLines(lines []string) string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		c := braceTagRE.ReplaceAllString(l, "")
		c = sanitizeInlineTags(c)
		c = collapseSpaces(c)
		if c != "" {
			out = append(out, c)
		}
	}
	return strings.Join(out, "\n")
}

func sanitizeInlineTags(s string) string {
	replaced := htmlTagRE.ReplaceAllStringFunc(s, func(tag string) string {
		low := strings.ToLower(strings.TrimSpace(tag))
		switch low {
		case "<i>", "</i>", "<b>", "</b>", "<u>", "</u>":
			return low
		default:
			return ""
		}
	})
	for _, empty := range []string{"<i></i>", "<b></b>", "<u></u>"} {
		replaced = strings.ReplaceAll(replaced, empty, "")
	}
	return replaced
}

func collapseSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\u00A0' {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func splitCueBlocks(text string) []string {
	var blocks []string
	var cur []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			if len(cur) > 0 {
				blocks = append(blocks, strings.Join(cur, "\n"))
				cur = cur[:0]
			}
			continue
		}
		cur = append(cur, line)
	}
	if len(cur) > 0 {
		blocks = append(blocks, strings.Join(cur, "\n"))
	}
	return blocks
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// parseTimestamp разбирает таймкод вида [HH:]MM:SS[.,]f{1,3} (SRT, VTT, ASS/SSA).
func parseTimestamp(raw string) (float64, bool) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, ",", "."))
	dot := strings.IndexByte(s, '.')
	if dot < 0 {
		return 0, false
	}
	hms := s[:dot]
	fracStr := s[dot+1:]
	if len(fracStr) == 0 {
		return 0, false
	}
	if len(fracStr) > 3 {
		fracStr = fracStr[:3]
	}
	for len(fracStr) < 3 {
		fracStr += "0"
	}
	ms, err := strconv.Atoi(fracStr)
	if err != nil || ms < 0 {
		return 0, false
	}

	parts := strings.Split(hms, ":")
	var hours, mins, secs int
	switch len(parts) {
	case 2:
		mins, err = strconv.Atoi(parts[0])
		if err != nil {
			return 0, false
		}
		secs, err = strconv.Atoi(parts[1])
		if err != nil {
			return 0, false
		}
	case 3:
		hours, err = strconv.Atoi(parts[0])
		if err != nil {
			return 0, false
		}
		mins, err = strconv.Atoi(parts[1])
		if err != nil {
			return 0, false
		}
		secs, err = strconv.Atoi(parts[2])
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	if hours < 0 || mins < 0 || mins >= 60 || secs < 0 || secs >= 60 {
		return 0, false
	}
	total := float64(hours*3600+mins*60+secs) + float64(ms)/1000.0
	return total, true
}

// FormatTimestampVTT форматирует секунды в канонический вид HH:MM:SS.mmm.
func FormatTimestampVTT(sec float64) string {
	if sec < 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		sec = 0
	}
	totalMs := int64(math.Round(sec * 1000))
	ms := totalMs % 1000
	totalSec := totalMs / 1000
	s := totalSec % 60
	m := (totalSec / 60) % 60
	h := totalSec / 3600
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, ms)
}

// RenderVTT собирает валидный документ WebVTT из среза реплик.
func RenderVTT(cues []Cue) string {
	var b strings.Builder
	b.Grow(16 + len(cues)*64)
	b.WriteString("WEBVTT\n\n")
	for _, c := range cues {
		if strings.TrimSpace(c.Text) == "" {
			continue
		}
		b.WriteString(FormatTimestampVTT(c.StartSec))
		b.WriteString(" --> ")
		end := c.EndSec
		if end < c.StartSec {
			end = c.StartSec
		}
		b.WriteString(FormatTimestampVTT(end))
		b.WriteByte('\n')
		b.WriteString(c.Text)
		b.WriteString("\n\n")
	}
	return b.String()
}

// FilterWindow отбирает реплики, пересекающиеся с интервалом [fromSec, toSec]
// в абсолютной шкале времени фильма (cue.EndSec >= fromSec && cue.StartSec <= toSec).
func FilterWindow(cues []Cue, fromSec, toSec float64) []Cue {
	if len(cues) == 0 {
		return []Cue{}
	}
	out := make([]Cue, 0, len(cues))
	for _, c := range cues {
		if c.EndSec >= fromSec && c.StartSec <= toSec {
			out = append(out, c)
		}
	}
	return out
}
