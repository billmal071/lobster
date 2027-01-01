package download

import (
	"strings"
	"testing"
)

func TestInputLogReadsALineHoweverItIsWritten(t *testing.T) {
	const line = "[http @ 0x1] Stream ends prematurely at 10, should be 30"
	for name, writes := range map[string][]string{
		"in one write":             {line + "\n"},
		"a byte at a time":         strings.Split(line+"\n", ""),
		"after a carriage return":  {"frame=1\r" + line + "\r\n"},
		"after an oversized line":  {strings.Repeat("x", 3*maxLogLineBytes), "y\n" + line + "\n"},
		"with empty lines between": {"\n\n", line, "\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			l := &inputLog{}
			for _, w := range writes {
				if n, err := l.Write([]byte(w)); n != len(w) || err != nil {
					t.Fatalf("Write = %d, %v, want %d", n, err, len(w))
				}
				if len(l.line) > maxLogLineBytes {
					t.Fatalf("holds %d bytes of one line", len(l.line))
				}
			}
			if !l.short {
				t.Fatal("the line was not read")
			}
		})
	}
}
