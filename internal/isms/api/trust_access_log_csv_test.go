package api

import (
	"bytes"
	"encoding/csv"
	"testing"
)

// The formula guard puts a single quote before a cell a spreadsheet would run as
// a formula, and encoding/csv still quotes what needs it.
func TestTrustCSVCell(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"=1+1", "'=1+1"}, {"+1", "'+1"}, {"-1", "'-1"}, {"@SUM(A1)", "'@SUM(A1)"},
		{"\tx", "'\tx"}, {"\rx", "'\rx"},
		{"plain", "plain"}, {"", ""}, {"a=b", "a=b"}, {"2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z"},
		{"'=already", "'=already"},
	} {
		if got := trustCSVCell(c.in); got != c.want {
			t.Errorf("trustCSVCell(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// A value with a comma, quote and newline survives a round trip.
	in := "Acme, \"Inc\"\nLtd"
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{trustCSVCell(in), trustCSVCell("=x,y")})
	w.Flush()
	rec, err := csv.NewReader(&buf).Read()
	if err != nil || len(rec) != 2 || rec[0] != in || rec[1] != "'=x,y" {
		t.Errorf("round trip = %q, %v", rec, err)
	}
}
