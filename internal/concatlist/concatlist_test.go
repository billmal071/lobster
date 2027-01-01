package concatlist

import "testing"

func TestEntryQuotesAPathForTheConcatDemuxer(t *testing.T) {
	cases := map[string]string{
		`/dl/Film.mkv.dpart`:          `file '/dl/Film.mkv.dpart'`,
		`seg_00001.ts`:                `file 'seg_00001.ts'`,
		`/dl/Schindler's List.mkv`:    `file '/dl/Schindler'\''s List.mkv'`,
		`/dl/'Tis the 'Season'.mkv`:   `file '/dl/'\''Tis the '\''Season'\''.mkv'`,
		`'`:                           `file ''\'''`,
		`''`:                          `file ''\'''\'''`,
		`/dl/trailing'`:               `file '/dl/trailing'\'''`,
		`/dl/two  spaces and	tab.mkv`: `file '/dl/two  spaces and	tab.mkv'`,
		`C:\dl\Film.mkv`:              `file 'C:\dl\Film.mkv'`,
		`/dl/back\'slash.mkv`:         `file '/dl/back\'\''slash.mkv'`,
		`/dl/# not a comment.mkv`:     `file '/dl/# not a comment.mkv'`,
		``:                            `file ''`,
	}
	for path, want := range cases {
		got, err := Entry(path)
		if err != nil || got != want {
			t.Errorf("Entry(%q) = %q, %v, want %q", path, got, err, want)
		}
	}
}

func TestEntryRefusesAPathThatCannotBeWrittenOnOneLine(t *testing.T) {
	for _, path := range []string{"/dl/two\nlines.mkv", "/dl/carriage\rreturn.mkv", "/dl/nul\x00byte.mkv", "\n"} {
		if got, err := Entry(path); err == nil {
			t.Errorf("Entry(%q) = %q, want an error", path, got)
		}
	}
}
