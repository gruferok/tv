package hls

import (
	"strings"
	"testing"

	"orc/internal/playback"
)

// Внешний URI из плейлиста не должен получать токен orc ни в каком написании:
// плейлист приходит из торрент-контента, то есть из недоверенных данных.
// Регрессия находки C07: раньше распознавались только префиксы в нижнем регистре.
func TestIsAbsoluteURICaseInsensitive(t *testing.T) {
	external := []string{
		"https://attacker.example/k",
		"HTTPS://attacker.example/k",
		"HtTpS://attacker.example/k",
		"http://attacker.example/k",
		"ftp://attacker.example/k",
		"ws://attacker.example/k",
		"rtmp://attacker.example/k",
		"data:text/plain,x",
		"//attacker.example/k",
		" http://attacker.example/k",
	}
	for _, uri := range external {
		if !isAbsoluteURI(uri) {
			t.Errorf("isAbsoluteURI(%q) = false, ожидалось true: внешний URI получил бы токен", uri)
		}
	}
	local := []string{
		"seg/init.mp4",
		"seg/00001.ts",
		"../seg/00001.ts",
		"s_1a2b3c4d/master.m3u8",
		"",
	}
	for _, uri := range local {
		if isAbsoluteURI(uri) {
			t.Errorf("isAbsoluteURI(%q) = true, ожидалось false: локальный сегмент остался бы без токена", uri)
		}
	}
}

// TestRewriteAttrURIsExternalNoToken — граница, из-за которой токен уходил чужому
// хосту: строка #EXT-X-KEY с внешним URI проходит через rewriteAttrURIs (тот самый
// путь, что и в rewritePlaylist при baseDir=""), и внешний адрес обязан остаться
// ПОВАЙТНО прежним. Локальные URI обязаны получить токен, иначе AVPlay ловит 401.
func TestRewriteAttrURIsExternalNoToken(t *testing.T) {
	p := proxyWithToken("abc")
	s := &playback.Session{ID: "s_1a2b3c4d", Hash: "ABCDEF012345"}
	cases := []struct{ in, want string }{
		{`#EXT-X-KEY:METHOD=AES-128,URI="https://attacker.example/k"`,
			`#EXT-X-KEY:METHOD=AES-128,URI="https://attacker.example/k"`},
		{`#EXT-X-KEY:METHOD=AES-128,URI="HTTPS://attacker.example/k"`,
			`#EXT-X-KEY:METHOD=AES-128,URI="HTTPS://attacker.example/k"`},
		{`#EXT-X-KEY:METHOD=AES-128,URI="ftp://attacker.example/k"`,
			`#EXT-X-KEY:METHOD=AES-128,URI="ftp://attacker.example/k"`},
		{`#EXT-X-KEY:METHOD=AES-128,URI="//attacker.example/k"`,
			`#EXT-X-KEY:METHOD=AES-128,URI="//attacker.example/k"`},
		{`#EXT-X-MAP:URI="init.mp4",BYTERANGE="100@0"`,
			`#EXT-X-MAP:URI="init.mp4?token=abc",BYTERANGE="100@0"`},
		{`#EXT-X-KEY:METHOD=AES-128,URI="key.bin"`,
			`#EXT-X-KEY:METHOD=AES-128,URI="key.bin?token=abc"`},
	}
	for _, c := range cases {
		got := p.rewriteAttrURIs(c.in, s, "")
		if got != c.want {
			t.Errorf("rewriteAttrURIs(%q) = %q, ожидалось %q", c.in, got, c.want)
		}
		if strings.Contains(c.in, "attacker.example") && strings.Contains(got, "token=") {
			t.Errorf("ТОКЕН УТЁК внешнему хосту: %q → %q", c.in, got)
		}
	}
}
