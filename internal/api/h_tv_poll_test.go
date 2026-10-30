package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"orc/internal/config"
	"orc/internal/tvlink"
)

func TestParseTVSinceUsesBoundedInt64Cursor(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  int64
		bad   bool
	}{
		{query: "", want: 0},
		{query: "since=42", want: 42},
		{query: "since=1000000", want: tvlink.MaxCommandCursor},
		{query: "since=-1", bad: true},
		{query: "since=1000001", bad: true},
		{query: "since=999999999999999999999", bad: true},
		{query: "since=1.5", bad: true},
	} {
		r := httptest.NewRequest("GET", "/api/v1/tv/commands?"+tc.query, nil)
		got, apiErr := parseTVSince(r)
		if (apiErr != nil) != tc.bad || got != tc.want {
			t.Errorf("parseTVSince(%q) = %d, %v; want %d, bad=%v", tc.query, got, apiErr, tc.want, tc.bad)
		}
	}
}

func TestTVCommandsPollReportsCurrentServerSequence(t *testing.T) {
	link := tvlink.New(nil, time.Minute, 10)
	if _, err := link.PushKey("enter", 0); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.TVLink.LongPollSec = 1
	s := &Server{d: &Deps{Link: link, Cfg: cfg}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/v1/tv/commands?since=0", nil)
	s.handleTVCommandsPoll(w, r)
	if w.Code != 200 {
		t.Fatalf("status = %d, body=%s", w.Code, w.Body.String())
	}
	var result struct {
		Commands []tvlink.Command `json:"commands"`
		Seq      int64            `json:"seq"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Commands) != 1 || result.Commands[0].Seq != 1 || result.Seq != 1 {
		t.Fatalf("poll result = %+v", result)
	}
}

func TestTVCommandsPollRejectsInvalidCursor(t *testing.T) {
	cfg := config.Default()
	s := &Server{d: &Deps{Link: tvlink.New(nil, time.Minute, 10), Cfg: cfg}}
	for _, query := range []string{"since=-1", "since=1000001", "since=not-an-int"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/v1/tv/commands?"+query, nil)
		s.handleTVCommandsPoll(w, r)
		if w.Code != 400 {
			t.Errorf("%s: status=%d body=%s", query, w.Code, w.Body.String())
		}
	}
}
