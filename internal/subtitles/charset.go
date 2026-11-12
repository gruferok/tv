// Package subtitles — обнаружение внешних и встроенных субтитров, декодирование
// кодировок (UTF-8/UTF-16/CP1251/CP1252), конвертация SRT и ASS/SSA в WebVTT,
// кэширование в data/subtitles/<hash>.vtt и оконная выборка (docs/06 §11, P-26).
package subtitles

import (
	"bytes"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// NormalizeLang приводит языковой тег или сегмент URL к каноническому коду
// дорожки (rus/ru/russian/ru.vtt -> "ru", eng/english -> "en", пусто/unknown -> "und"),
// сохраняя осмысленные суффиксы нескольких дорожек одного языка (ru-forced, ru-sdh, ru-2).
func NormalizeLang(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	for _, ext := range []string{".vtt", ".json", ".srt", ".ass", ".ssa"} {
		if strings.HasSuffix(s, ext) {
			s = strings.TrimSuffix(s, ext)
			break
		}
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "und"
	}
	if strings.ContainsAny(s, `/\`) || strings.Contains(s, "..") {
		return "und"
	}

	// Заменяем разделители '.' и '_' на '-' для составных меток вроде "rus.forced" / "ru_RU".
	normSep := strings.NewReplacer("_", "-", ".", "-").Replace(s)
	parts := strings.Split(normSep, "-")
	var tokens []string
	for _, p := range parts {
		if p != "" {
			tokens = append(tokens, p)
		}
	}
	if len(tokens) == 0 {
		return "und"
	}

	base := mapBaseLang(tokens[0])
	if len(tokens) == 1 {
		return base
	}

	// Отбрасываем чисто региональные подтеги (ru-ru -> ru, en-us/en-gb -> en, pt-br -> pt, zh-cn/zh-hans -> zh),
	// но сохраняем суффиксы дорожек: forced, sdh, signs, full, а также числовые индексы (ru-2, ru-3).
	var suffixes []string
	for _, tok := range tokens[1:] {
		if isRegionSubtag(base, tok) {
			continue
		}
		switch tok {
		case "forced", "force":
			suffixes = append(suffixes, "forced")
		case "sdh", "cc", "hi":
			suffixes = append(suffixes, "sdh")
		case "signs", "songs":
			suffixes = append(suffixes, "signs")
		default:
			if n, err := strconv.Atoi(tok); err == nil && n >= 2 && n <= 99 {
				suffixes = append(suffixes, strconv.Itoa(n))
			} else if base == "und" {
				if cand := mapBaseLang(tok); cand != "und" {
					base = cand
				}
			}
		}
	}
	if len(suffixes) == 0 {
		return base
	}
	return base + "-" + strings.Join(suffixes, "-")
}

// BaseLang отрезает суффикс дорожки ("ru-forced" -> "ru", "ru-2" -> "ru").
func BaseLang(lang string) string {
	n := NormalizeLang(lang)
	if i := strings.IndexByte(n, '-'); i > 0 {
		return n[:i]
	}
	return n
}

func mapBaseLang(code string) string {
	switch code {
	case "ru", "rus", "russian", "рус", "русский":
		return "ru"
	case "en", "eng", "english":
		return "en"
	case "uk", "ukr", "ukrainian", "укр":
		return "uk"
	case "de", "ger", "deu", "german", "deutsch":
		return "de"
	case "fr", "fre", "fra", "french", "francais":
		return "fr"
	case "es", "spa", "spanish", "espanol":
		return "es"
	case "it", "ita", "italian", "italiano":
		return "it"
	case "ja", "jpn", "japanese", "jp":
		return "ja"
	case "ko", "kor", "korean", "kr":
		return "ko"
	case "zh", "chi", "zho", "chinese", "chs", "cht":
		return "zh"
	case "pt", "por", "portuguese":
		return "pt"
	case "pl", "pol", "polish":
		return "pl"
	case "tr", "tur", "turkish":
		return "tr"
	case "ar", "ara", "arabic":
		return "ar"
	case "und", "unk", "unknown", "none", "mul", "zxx", "":
		return "und"
	default:
		if len(code) >= 2 && len(code) <= 3 && isASCIIAlpha(code) {
			return code
		}
		return "und"
	}
}

func isRegionSubtag(base, sub string) bool {
	switch base {
	case "ru":
		return sub == "ru" || sub == "by" || sub == "kz"
	case "en":
		return sub == "us" || sub == "gb" || sub == "uk" || sub == "au" || sub == "ca"
	case "uk":
		return sub == "ua"
	case "de":
		return sub == "de" || sub == "at" || sub == "ch"
	case "fr":
		return sub == "fr" || sub == "ca" || sub == "be" || sub == "ch"
	case "es":
		return sub == "es" || sub == "mx" || sub == "419" || sub == "ar" || sub == "la"
	case "it":
		return sub == "it"
	case "ja":
		return sub == "jp"
	case "ko":
		return sub == "kr"
	case "zh":
		return sub == "cn" || sub == "tw" || sub == "hk" || sub == "hans" || sub == "hant"
	case "pt":
		return sub == "br" || sub == "pt"
	}
	return false
}

func isASCIIAlpha(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return len(s) > 0
}

// LangTitle формирует понятную подпись дорожки для интерфейса ТВ и веб-морды.
func LangTitle(lang, rawTitle, format string, external, forced bool) string {
	base := BaseLang(lang)
	name := humanLangName(base)
	var notes []string
	if cleanTitle := cleanTrackTitle(rawTitle); cleanTitle != "" && !strings.EqualFold(cleanTitle, name) && !strings.EqualFold(cleanTitle, base) {
		notes = append(notes, cleanTitle)
	}
	if forced && !containsWordFold(rawTitle, "forced") && !containsWordFold(rawTitle, "форс") {
		notes = append(notes, "форсированные")
	}
	if external {
		notes = append(notes, "внешние")
	}
	if format == "ass" || format == "ssa" {
		notes = append(notes, "упрощённое оформление")
	}
	if len(notes) == 0 {
		return name
	}
	return name + " (" + strings.Join(notes, ", ") + ")"
}

func cleanTrackTitle(s string) string {
	t := strings.TrimSpace(s)
	switch strings.ToLower(t) {
	case "", "subtitlehandler", "videohandler", "soundhandler", "subtitles", "subtitle":
		return ""
	}
	return t
}

func containsWordFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

func humanLangName(base string) string {
	switch base {
	case "ru":
		return "Русский"
	case "en":
		return "English"
	case "uk":
		return "Українська"
	case "de":
		return "Deutsch"
	case "fr":
		return "Français"
	case "es":
		return "Español"
	case "it":
		return "Italiano"
	case "ja":
		return "日本語"
	case "ko":
		return "한국어"
	case "zh":
		return "中文"
	case "pt":
		return "Português"
	case "pl":
		return "Polski"
	case "tr":
		return "Türkçe"
	case "ar":
		return "العربية"
	case "und":
		return "Субтитры"
	default:
		return strings.ToUpper(base)
	}
}

// DetectTextLang эвристически определяет язык текста, если в имени файла его не было:
// при наличии кириллицы возвращает "ru", иначе "und".
func DetectTextLang(text string) string {
	cyr, lat := 0, 0
	for _, r := range text {
		if unicode.Is(unicode.Cyrillic, r) {
			cyr++
		} else if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			lat++
		}
	}
	if cyr >= 3 && cyr*4 >= lat {
		return "ru"
	}
	return "und"
}

// ToUTF8 снимает BOM (UTF-8 / UTF-16 LE / UTF-16 BE), декодирует однобайтовые
// кодировки Windows-1251 и Windows-1252 в валидный UTF-8 и приводит переводы строк к "\n".
func ToUTF8(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	// UTF-8 BOM.
	if bytes.HasPrefix(raw, []byte{0xEF, 0xBB, 0xBF}) {
		raw = raw[3:]
	} else if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		return normalizeNewlines(decodeUTF16(raw[2:], true))
	} else if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		return normalizeNewlines(decodeUTF16(raw[2:], false))
	}

	if utf8.Valid(raw) {
		return normalizeNewlines(strings.TrimPrefix(string(raw), "\uFEFF"))
	}

	table := &cp1252Table
	if looksLikeCP1251(raw) {
		table = &cp1251Table
	}
	var b strings.Builder
	b.Grow(len(raw) * 2)
	for _, c := range raw {
		if c == 0 {
			continue
		}
		if c < 0x80 {
			b.WriteByte(c)
			continue
		}
		r := table[c-0x80]
		if r == 0 {
			r = rune(c)
		}
		b.WriteRune(r)
	}
	return normalizeNewlines(b.String())
}

func decodeUTF16(b []byte, littleEndian bool) string {
	n := len(b) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		if littleEndian {
			u16[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
		} else {
			u16[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
		}
	}
	runes := utf16.Decode(u16)
	var out strings.Builder
	out.Grow(len(runes))
	for _, r := range runes {
		if r != 0 && r != '\uFEFF' {
			out.WriteRune(r)
		}
	}
	return out.String()
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return s
}

func isCP1251Letter(b byte) bool {
	return b >= 0xC0 || b == 0xA8 || b == 0xB8
}

func isASCIILatin(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

// looksLikeCP1251 отличает кириллицу в Windows-1251 от западноевропейского текста в Windows-1252.
// В русском тексте слова состоят целиком из байтов 0xC0..0xFF (плюс Ё/ё 0xA8/0xB8), давая цепочки
// соседних старших байтов, тогда как во французском/немецком/испанском диакритика (é, ü, ñ)
// стоит внутри латинских ASCII-слов.
func looksLikeCP1251(raw []byte) bool {
	cyrCount := 0
	cyrPairs := 0
	latinAdj := 0
	cp1252Punct := 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c >= 0x80 && c < 0xA0 && c != 0x85 && c != 0x93 && c != 0x94 && c != 0x96 && c != 0x97 {
			// Символы вроде ’ (0x92) часто встречаются в английском CP1252 ("don’t").
			if c == 0x91 || c == 0x92 {
				cp1252Punct++
			}
		}
		if isCP1251Letter(c) {
			cyrCount++
			if i+1 < len(raw) && isCP1251Letter(raw[i+1]) {
				cyrPairs++
			}
			if (i > 0 && isASCIILatin(raw[i-1])) || (i+1 < len(raw) && isASCIILatin(raw[i+1])) {
				latinAdj++
			}
		}
	}
	if cyrCount == 0 {
		return false
	}
	if cyrPairs > latinAdj {
		return true
	}
	return latinAdj == 0 && cp1252Punct == 0
}

// Таблица декодирования Windows-1251 для байтов 0x80..0xFF.
var cp1251Table = [128]rune{
	0x0402, 0x0403, 0x201A, 0x0453, 0x201E, 0x2026, 0x2020, 0x2021,
	0x20AC, 0x2030, 0x0409, 0x2039, 0x040A, 0x040C, 0x040B, 0x040F,
	0x0452, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0xFFFD, 0x2122, 0x0459, 0x203A, 0x045A, 0x045C, 0x045B, 0x045F,
	0x00A0, 0x040E, 0x045E, 0x0408, 0x00A4, 0x0490, 0x00A6, 0x00A7,
	0x0401, 0x00A9, 0x0404, 0x00AB, 0x00AC, 0x00AD, 0x00AE, 0x0407,
	0x00B0, 0x00B1, 0x0406, 0x0456, 0x0491, 0x00B5, 0x00B6, 0x00B7,
	0x0451, 0x2116, 0x0454, 0x00BB, 0x0458, 0x0405, 0x0455, 0x0457,
	0x0410, 0x0411, 0x0412, 0x0413, 0x0414, 0x0415, 0x0416, 0x0417,
	0x0418, 0x0419, 0x041A, 0x041B, 0x041C, 0x041D, 0x041E, 0x041F,
	0x0420, 0x0421, 0x0422, 0x0423, 0x0424, 0x0425, 0x0426, 0x0427,
	0x0428, 0x0429, 0x042A, 0x042B, 0x042C, 0x042D, 0x042E, 0x042F,
	0x0430, 0x0431, 0x0432, 0x0433, 0x0434, 0x0435, 0x0436, 0x0437,
	0x0438, 0x0439, 0x043A, 0x043B, 0x043C, 0x043D, 0x043E, 0x043F,
	0x0440, 0x0441, 0x0442, 0x0443, 0x0444, 0x0445, 0x0446, 0x0447,
	0x0448, 0x0449, 0x044A, 0x044B, 0x044C, 0x044D, 0x044E, 0x044F,
}

// Таблица декодирования Windows-1252 / Latin-1 для байтов 0x80..0xFF.
var cp1252Table = [128]rune{
	0x20AC, 0x0081, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021,
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x008D, 0x017D, 0x008F,
	0x0090, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x009D, 0x017E, 0x0178,
	0x00A0, 0x00A1, 0x00A2, 0x00A3, 0x00A4, 0x00A5, 0x00A6, 0x00A7,
	0x00A8, 0x00A9, 0x00AA, 0x00AB, 0x00AC, 0x00AD, 0x00AE, 0x00AF,
	0x00B0, 0x00B1, 0x00B2, 0x00B3, 0x00B4, 0x00B5, 0x00B6, 0x00B7,
	0x00B8, 0x00B9, 0x00BA, 0x00BB, 0x00BC, 0x00BD, 0x00BE, 0x00BF,
	0x00C0, 0x00C1, 0x00C2, 0x00C3, 0x00C4, 0x00C5, 0x00C6, 0x00C7,
	0x00C8, 0x00C9, 0x00CA, 0x00CB, 0x00CC, 0x00CD, 0x00CE, 0x00CF,
	0x00D0, 0x00D1, 0x00D2, 0x00D3, 0x00D4, 0x00D5, 0x00D6, 0x00D7,
	0x00D8, 0x00D9, 0x00DA, 0x00DB, 0x00DC, 0x00DD, 0x00DE, 0x00DF,
	0x00E0, 0x00E1, 0x00E2, 0x00E3, 0x00E4, 0x00E5, 0x00E6, 0x00E7,
	0x00E8, 0x00E9, 0x00EA, 0x00EB, 0x00EC, 0x00ED, 0x00EE, 0x00EF,
	0x00F0, 0x00F1, 0x00F2, 0x00F3, 0x00F4, 0x00F5, 0x00F6, 0x00F7,
	0x00F8, 0x00F9, 0x00FA, 0x00FB, 0x00FC, 0x00FD, 0x00FE, 0x00FF,
}
