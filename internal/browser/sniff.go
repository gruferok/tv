package browser

import (
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// CookieKV хранит имя и значение cookie без вывода значений в диагностические логи.
type CookieKV struct {
	Name   string `json:"name"`
	Value  string `json:"-"`
	Domain string `json:"domain,omitempty"`
}

// StreamCandidate описывает найденный на странице медиапоток (docs/14 P-12).
type StreamCandidate struct {
	URL       string     `json:"url"`
	Kind      string     `json:"kind"` // hls | dash | file
	Quality   string     `json:"quality,omitempty"`
	Bandwidth int        `json:"bandwidth,omitempty"`
	Width     int        `json:"width,omitempty"`
	Height    int        `json:"height,omitempty"`
	Referer   string     `json:"referer,omitempty"`
	UserAgent string     `json:"userAgent,omitempty"`
	Cookies   []CookieKV `json:"cookies,omitempty"`
	FoundAt   time.Time  `json:"foundAt"`
}

// InputHeaders формирует заголовки для передачи в ffmpeg (-headers) без логирования секретов.
func (c StreamCandidate) InputHeaders() []string {
	var out []string
	if strings.TrimSpace(c.Referer) != "" {
		out = append(out, "Referer: "+strings.TrimSpace(c.Referer))
	}
	if strings.TrimSpace(c.UserAgent) != "" {
		out = append(out, "User-Agent: "+strings.TrimSpace(c.UserAgent))
	}
	if len(c.Cookies) > 0 {
		parts := make([]string, 0, len(c.Cookies))
		for _, ck := range c.Cookies {
			if strings.TrimSpace(ck.Name) != "" {
				parts = append(parts, strings.TrimSpace(ck.Name)+"="+ck.Value)
			}
		}
		if len(parts) > 0 {
			out = append(out, "Cookie: "+strings.Join(parts, "; "))
		}
	}
	return out
}

// Extraction описывает состояние поиска потока во вкладке (docs/08 §13).
type Extraction struct {
	State      string            `json:"state"` // pending | ready | drm | failed
	Best       *StreamCandidate  `json:"best,omitempty"`
	Candidates []StreamCandidate `json:"candidates"`
	Quality    string            `json:"quality,omitempty"`
	Recipe     string            `json:"recipe,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// Sniffer компилирует маски один раз и классифицирует сетевые ответы страницы.
type Sniffer struct {
	patterns []*regexp.Regexp
}

// NewSniffer компилирует регулярные выражения из browser.sniffPatterns.
func NewSniffer(patterns []string) (*Sniffer, error) {
	compiled := make([]*regexp.Regexp, 0, len(patterns))
	for _, pat := range patterns {
		p := strings.TrimSpace(pat)
		if p == "" {
			continue
		}
		re, err := regexp.Compile("(?i)" + p)
		if err != nil {
			return nil, err
		}
		compiled = append(compiled, re)
	}
	return &Sniffer{patterns: compiled}, nil
}

// Matches сообщает, подходит ли URL или MIME-тип под правила сниффинга.
func (s *Sniffer) Matches(rawURL, mimeType string) bool {
	u := strings.TrimSpace(rawURL)
	if u == "" || strings.HasPrefix(u, "data:") || strings.HasPrefix(u, "blob:") {
		return false
	}
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	if strings.Contains(mt, "mpegurl") || strings.Contains(mt, "dash+xml") {
		return true
	}
	for _, re := range s.patterns {
		if re.MatchString(u) {
			return true
		}
	}
	return false
}

// ClassifyKind определяет тип потока по адресу и MIME.
func ClassifyKind(rawURL, mimeType string) string {
	lowerURL := strings.ToLower(rawURL)
	if qIdx := strings.IndexByte(lowerURL, '?'); qIdx >= 0 {
		lowerURL = lowerURL[:qIdx]
	}
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	switch {
	case strings.HasSuffix(lowerURL, ".m3u8") || strings.Contains(mt, "mpegurl"):
		return "hls"
	case strings.HasSuffix(lowerURL, ".mpd") || strings.Contains(mt, "dash+xml") || strings.Contains(lowerURL, ".ism/manifest"):
		return "dash"
	default:
		return "file"
	}
}

// DetectManifestDRM проверяет текст HLS/DASH-манифеста на наличие DRM-защиты.
func DetectManifestDRM(body string) bool {
	low := strings.ToLower(body)
	drmMarkers := []string{
		"method=sample-aes",
		"method=sample-aes-ctr",
		"method=sample-aes-cenc",
		"com.widevine.alpha",
		"com.microsoft.playready",
		"com.apple.fps",
		"<contentprotection",
		"cenc:pssh",
		"edef8ba9-79d6-4ace-a3c8-27dcd51d21ed",
	}
	for _, m := range drmMarkers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// VariantInfo описывает один вариант из #EXT-X-STREAM-INF мастер-плейлиста.
type VariantInfo struct {
	URL       string
	Bandwidth int
	Width     int
	Height    int
	Quality   string
}

// ParseMasterM3U8 разбирает мастер-плейлист HLS, проверяет отсутствие DRM и выбирает
// вариант с максимальной полосой/разрешением (иначе последний вариант, docs/14 P-12).
func ParseMasterM3U8(masterURL, body string) (*VariantInfo, error) {
	if DetectManifestDRM(body) {
		return nil, ErrDRMProtected
	}
	base, err := url.Parse(masterURL)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	var variants []VariantInfo

	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "#EXT-X-STREAM-INF:") {
			continue
		}
		attrs := line[len("#EXT-X-STREAM-INF:"):]
		bw := parseIntAttr(attrs, "BANDWIDTH")
		if bw == 0 {
			bw = parseIntAttr(attrs, "AVERAGE-BANDWIDTH")
		}
		w, h := parseResolutionAttr(attrs)

		var targetLine string
		for j := i + 1; j < len(lines); j++ {
			cand := strings.TrimSpace(lines[j])
			if cand == "" {
				continue
			}
			if strings.HasPrefix(cand, "#") {
				continue
			}
			targetLine = cand
			i = j
			break
		}
		if targetLine == "" {
			continue
		}
		resolved := targetLine
		if ref, perr := url.Parse(targetLine); perr == nil {
			resolved = base.ResolveReference(ref).String()
		}
		variants = append(variants, VariantInfo{
			URL:       resolved,
			Bandwidth: bw,
			Width:     w,
			Height:    h,
			Quality:   formatQualityLabel(w, h, bw),
		})
	}

	if len(variants) == 0 {
		return nil, nil
	}

	bestIdx := len(variants) - 1
	bestScore := -1
	bestArea := -1
	hasExplicitMetric := false
	for idx, v := range variants {
		area := v.Width * v.Height
		if v.Bandwidth > 0 || area > 0 {
			hasExplicitMetric = true
		}
		if v.Bandwidth > bestScore || (v.Bandwidth == bestScore && area >= bestArea) {
			bestScore = v.Bandwidth
			bestArea = area
			bestIdx = idx
		}
	}
	if !hasExplicitMetric {
		bestIdx = len(variants) - 1
	}
	chosen := variants[bestIdx]
	return &chosen, nil
}

func parseIntAttr(attrs, key string) int {
	prefix := key + "="
	idx := strings.Index(strings.ToUpper(attrs), prefix)
	if idx < 0 {
		return 0
	}
	rest := attrs[idx+len(prefix):]
	end := 0
	for end < len(rest) && rest[end] >= '0' && rest[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0
	}
	v, _ := strconv.Atoi(rest[:end])
	return v
}

func parseResolutionAttr(attrs string) (int, int) {
	prefix := "RESOLUTION="
	idx := strings.Index(strings.ToUpper(attrs), prefix)
	if idx < 0 {
		return 0, 0
	}
	rest := attrs[idx+len(prefix):]
	if comma := strings.IndexByte(rest, ','); comma >= 0 {
		rest = rest[:comma]
	}
	rest = strings.Trim(rest, `" `)
	parts := strings.SplitN(strings.ToLower(rest), "x", 2)
	if len(parts) != 2 {
		return 0, 0
	}
	w, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
	h, _ := strconv.Atoi(strings.TrimSpace(parts[1]))
	return w, h
}

func formatQualityLabel(w, h, bw int) string {
	if h > 0 {
		return strconv.Itoa(h) + "p"
	}
	if w >= 3840 {
		return "2160p"
	}
	if bw >= 1_000_000 {
		mbps := float64(bw) / 1_000_000.0
		return strconv.FormatFloat(mbps, 'f', 1, 64) + " Mbps"
	}
	if bw > 0 {
		return strconv.Itoa(bw/1000) + " kbps"
	}
	return "auto"
}

// InspectCandidate проверяет перехваченный сетевой ответ, при необходимости читает
// мастер-плейлист и возвращает готового кандидата (либо ErrDRMProtected).
func (s *Sniffer) InspectCandidate(
	ctx context.Context,
	rawURL, mimeType, referer, userAgent string,
	cookies []CookieKV,
	tr Transport,
) (*StreamCandidate, error) {
	if !s.Matches(rawURL, mimeType) {
		return nil, nil
	}
	kind := ClassifyKind(rawURL, mimeType)
	cand := StreamCandidate{
		URL:       rawURL,
		Kind:      kind,
		Quality:   "auto",
		Referer:   referer,
		UserAgent: userAgent,
		Cookies:   cookies,
		FoundAt:   time.Now().UTC(),
	}

	if (kind == "hls" || kind == "dash") && tr.FetchText != nil {
		hdrs := map[string]string{}
		if referer != "" {
			hdrs["Referer"] = referer
		}
		if userAgent != "" {
			hdrs["User-Agent"] = userAgent
		}
		if len(cookies) > 0 {
			parts := make([]string, 0, len(cookies))
			for _, c := range cookies {
				if c.Name != "" {
					parts = append(parts, c.Name+"="+c.Value)
				}
			}
			if len(parts) > 0 {
				hdrs["Cookie"] = strings.Join(parts, "; ")
			}
		}
		bodyBytes, _, err := tr.FetchText(ctx, rawURL, hdrs)
		if err == nil && len(bodyBytes) > 0 {
			body := string(bodyBytes)
			if DetectManifestDRM(body) {
				return nil, ErrDRMProtected
			}
			if kind == "hls" {
				variant, verr := ParseMasterM3U8(rawURL, body)
				if verr != nil {
					return nil, verr
				}
				if variant != nil {
					cand.URL = variant.URL
					cand.Bandwidth = variant.Bandwidth
					cand.Width = variant.Width
					cand.Height = variant.Height
					cand.Quality = variant.Quality
				}
			}
		}
	}
	return &cand, nil
}
