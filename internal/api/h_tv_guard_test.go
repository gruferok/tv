package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"orc/internal/config"
	"orc/internal/tvctl"
)

func TestCheckBrowserURL(t *testing.T) {
	bad := []string{"", "file:///etc/passwd", "javascript:alert(1)", "ftp://x/y", "http://", "not a url", "http://a/" + strings.Repeat("x", 2048)}
	for _, u := range bad {
		if err := checkBrowserURL(u); err == nil {
			t.Errorf("checkBrowserURL(%q) = nil, want error", u)
		}
	}
	for _, u := range []string{"http://192.168.1.10:8080/", "https://example.com/a?b=c"} {
		if err := checkBrowserURL(u); err != nil {
			t.Errorf("checkBrowserURL(%q) = %v, want ok", u, err)
		}
	}
}

func TestTVRemoteBrowserRejectsBadScheme(t *testing.T) {
	s := &Server{d: &Deps{TVCtl: tvctl.New(config.TV{}, nil, nil)}}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/tv/remote/browser", strings.NewReader(`{"url":"file:///etc/passwd"}`))
	w := httptest.NewRecorder()
	s.handleTVRemoteBrowser(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("статус %d, want 400", w.Code)
	}
}

func TestTVRemoteKeyLimitsRepeats(t *testing.T) {
	s := &Server{d: &Deps{TVCtl: tvctl.New(config.TV{}, nil, nil)}}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/tv/remote/key", strings.NewReader(`{"key":"KEY_VOLUP","times":1000}`))
	w := httptest.NewRecorder()
	s.handleTVRemoteKey(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("статус %d, want 400", w.Code)
	}
}

func TestParseSince(t *testing.T) {
	cases := map[string]bool{"": true, "0": true, "42": true, "abc": false, "-1": false, "1.5": false}
	for raw, ok := range cases {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/tv/commands?since="+raw, nil)
		_, err := parseSince(r)
		if (err == nil) != ok {
			t.Errorf("parseSince(%q): err=%v, want ok=%v", raw, err, ok)
		}
	}
}
