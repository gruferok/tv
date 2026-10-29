package api

import (
	"net/http/httptest"
	"testing"
)

// TestQuerySeqKeepsLargeValues — счётчик команд не должен превращаться в 0.
//
// Регрессия (ревью 7/9/10, rev/2.md X-18): общий parsePositiveInt отбрасывал
// значения больше 1 000 000, и since превращался в 0 — клиент получал всю
// очередь заново и повторял команды («назад», «домой», «выход»).
func TestQuerySeqKeepsLargeValues(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
	}{
		{"0", 0},
		{"42", 42},
		{"1000000", 1000000},
		{"1000001", 1000001},
		{"9007199254740991", 9007199254740991},
		{"", 7},
		{"-5", 7},
		{"abc", 7},
		{"1.5", 7},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/api/v1/tv/commands?since="+c.raw, nil)
		if got := querySeq(r, 7); got != c.want {
			t.Errorf("querySeq(since=%q) = %d, ожидалось %d", c.raw, got, c.want)
		}
	}
}
