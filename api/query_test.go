package api

import (
	"math"
	"net/http/httptest"
	"testing"
)

// A limit too large for an int must stay out of range, so the listings fall
// back to their default, and never wrap round to a small number.
func TestQLimit(t *testing.T) {
	for q, want := range map[string]int{
		"":                               0,
		"limit=25":                       25,
		"limit=-3":                       -3,
		"limit=abc":                      0,
		"limit=99999999999999999999999":  math.MaxInt,
		"limit=-99999999999999999999999": math.MinInt,
	} {
		if got := qLimit(httptest.NewRequest("GET", "/log?"+q, nil)); got != want {
			t.Errorf("qLimit(%q) = %d, want %d", q, got, want)
		}
	}
	// 4294967301 fits an int64 and is 5 in its low 32 bits.
	if got := qLimit(httptest.NewRequest("GET", "/log?limit=4294967301", nil)); got <= 1000 {
		t.Errorf("qLimit(4294967301) = %d, a limit a listing would accept", got)
	}
}
