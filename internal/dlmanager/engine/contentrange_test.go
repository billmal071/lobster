package engine

import "testing"

func TestParseContentRange(t *testing.T) {
	cases := []struct {
		in           string
		start, total int64
	}{
		{"bytes 10-13/14", 10, 14},
		{"Bytes 10-13/14", 10, 14},
		{"bytes 0-0/1", 0, 1},
		{"bytes 10-13/*", 10, 0},
		{"", -1, 0},
		{"bytes", -1, 0},
		{"items 10-13/14", -1, 0},
		{"10-13/14", -1, 0},
		{"bytes 10-13", -1, 0},
		{"bytes 10-13/", -1, 0},
		{"bytes 10-13/x", -1, 0},
		{"bytes 10-13/99999999999999999999", -1, 0},
		{"bytes x-13/14", -1, 0},
		{"bytes -13/14", -1, 0},
		{"bytes 99999999999999999999-13/14", -1, 0},
		{"bytes 0-x/14", -1, 0},
		{"bytes 10-/14", -1, 0},
		{"bytes 10-5/14", -1, 0},
		{"bytes 10-13/12", -1, 0},
		{"bytes 10-13/13", -1, 0},
		{"bytes */14", -1, 0},
		{"bytes 10-13/14/15", -1, 0},
	}
	for _, c := range cases {
		start, total := parseContentRange(c.in)
		if start != c.start || total != c.total {
			t.Errorf("parseContentRange(%q) = %d, %d, want %d, %d", c.in, start, total, c.start, c.total)
		}
	}
}
