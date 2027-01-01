package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type checkedContext struct {
	context.Context
	err func() error
}

func (c checkedContext) Err() error { return c.err() }

func stageSize(t *testing.T, dir string) int64 {
	t.Helper()
	stages, err := filepath.Glob(filepath.Join(dir, ".*.stage"))
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) != 1 {
		t.Fatalf("stages = %v, want one", stages)
	}
	f, err := os.Open(stages[0])
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		t.Fatal(err)
	}
	return size
}

func TestHLSJoinStopsInTheMiddleOfASegmentWhenCancelled(t *testing.T) {
	dir := t.TempDir()
	partsDir, out := filepath.Join(dir, "parts"), filepath.Join(dir, "out.mkv")
	if err := os.Mkdir(partsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	segment := bytes.Repeat([]byte("0123456789abcdef"), 3<<20)
	segPath := filepath.Join(partsDir, "seg_00000.ts")
	if err := os.WriteFile(segPath, segment, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte("previous"), 0o644); err != nil {
		t.Fatal(err)
	}
	var copied int64
	ctx := checkedContext{context.Background(), func() error {
		if copied == 0 {
			copied = stageSize(t, dir)
		}
		if copied > 0 {
			return context.Canceled
		}
		return nil
	}}

	e := &HLSEngine{}
	if err := e.concatDirect(ctx, partsDir, out, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("join = %v, want context.Canceled", err)
	}
	if copied >= int64(len(segment)) {
		t.Errorf("the join copied all %d bytes before it looked at the cancel", copied)
	}
	assertOutput(t, out, "previous")
	if left, _ := filepath.Glob(filepath.Join(dir, ".*.stage")); len(left) != 0 {
		t.Errorf("%v left behind", left)
	}

	if err := e.concatDirect(context.Background(), partsDir, out, 1); err != nil {
		t.Fatalf("join after a cancelled one = %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, segment) {
		t.Error("the join after a cancelled one is not the whole segment")
	}
}
