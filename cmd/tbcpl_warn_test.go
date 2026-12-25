package cmd

import (
	"bytes"
	"testing"
)

func TestTBCPLWarnfWritesOneWarningLine(t *testing.T) {
	var buf bytes.Buffer
	old := tbcplWarnOut
	tbcplWarnOut = &buf
	t.Cleanup(func() { tbcplWarnOut = old })

	tbcplWarnf("TBCPL list is %d days old", 40)

	if got, want := buf.String(), "warning: TBCPL list is 40 days old\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
