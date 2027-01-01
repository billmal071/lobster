package safefile

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	lockHelperEnv  = "LOBSTER_TEST_LOCK_OUTPUT"
	lockContendEnv = "LOBSTER_TEST_CONTEND"
)

func TestLockHelperProcess(t *testing.T) {
	dest := os.Getenv(lockHelperEnv)
	if dest == "" {
		t.Skip("run by the tests that need a second process")
	}
	if os.Getenv(lockContendEnv) != "" {
		if err := lockRepeatedly(dest); err != nil {
			fmt.Println("helper:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if _, err := LockOutput(dest); err != nil {
		fmt.Println("helper:", err)
		os.Exit(1)
	}
	fmt.Println("helper: locked")
	io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func lockRepeatedly(dest string) error {
	for taken := 0; taken < 300; {
		l, err := LockOutput(dest)
		if errors.Is(err, ErrInUse) {
			continue
		}
		if err != nil {
			return err
		}
		marker, err := os.OpenFile(dest+".holder", os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("another process holds the lock too: %w", err)
		}
		marker.Close()
		if err := os.Remove(marker.Name()); err != nil {
			return err
		}
		l.Unlock()
		taken++
	}
	return nil
}

func TestLockOutputHasOneHolderAtATimeAcrossProcesses(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
			cmd.Env = append(os.Environ(), lockHelperEnv+"="+dest, lockContendEnv+"=1")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v: %s", err, out)
			}
		})
	}
	wg.Wait()
}

func lockInAnotherProcess(t *testing.T, dest string) (kill func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelperProcess$")
	cmd.Env = append(os.Environ(), lockHelperEnv+"="+dest)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	kill = func() {
		once.Do(func() {
			cmd.Process.Kill()
			cmd.Wait()
			stdin.Close()
		})
	}
	t.Cleanup(kill)
	lines := bufio.NewScanner(stdout)
	for lines.Scan() {
		if line, ok := strings.CutPrefix(lines.Text(), "helper: "); ok {
			if line != "locked" {
				t.Fatalf("other process: %s", line)
			}
			return kill
		}
	}
	t.Fatal("other process ended before it held the lock")
	return nil
}

func mustLock(t *testing.T, dest string) *OutputLock {
	t.Helper()
	l, err := LockOutput(dest)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func assertInUse(t *testing.T, dest string) {
	t.Helper()
	l, err := LockOutput(dest)
	if err == nil {
		l.Unlock()
	}
	if !errors.Is(err, ErrInUse) {
		t.Fatalf("lock of a held output = %v, want ErrInUse", err)
	}
}

func assertNoFile(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: %v, want it gone", filepath.Base(name), err)
	}
}

func TestLockOutputRefusesASecondHolderUntilTheFirstUnlocks(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	first := mustLock(t, dest)
	assertInUse(t, dest)
	assertInUse(t, dest)
	first.Unlock()
	assertNoFile(t, dest+".lock")
	mustLock(t, dest).Unlock()
	assertNoFile(t, dest+".lock")
	assertNoFile(t, dest)
}

func TestLockOutputLocksEachOutputSeparately(t *testing.T) {
	dir := t.TempDir()
	defer mustLock(t, filepath.Join(dir, "a.mkv")).Unlock()
	defer mustLock(t, filepath.Join(dir, "b.mkv")).Unlock()
	assertInUse(t, filepath.Join(dir, "a.mkv"))
}

func TestLockOutputSeesTheSameOutputThroughASymlinkedDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	defer mustLock(t, filepath.Join(dir, "real", "out.mkv")).Unlock()
	assertInUse(t, filepath.Join(dir, "link", "out.mkv"))
}

func TestLockOutputRefusesAnOutputAnotherProcessHoldsAndTakesItOnceThatIsKilled(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	kill := lockInAnotherProcess(t, dest)
	assertInUse(t, dest)
	kill()
	if _, err := os.Lstat(dest + ".lock"); err != nil {
		t.Fatalf("lock file of a killed process: %v, want it left behind", err)
	}
	mustLock(t, dest).Unlock()
	assertNoFile(t, dest+".lock")
}

func TestLockOutputTakesOverALeftoverItCanOnlyRead(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(dest+".lock", nil, 0o444); err != nil {
		t.Fatal(err)
	}
	l := mustLock(t, dest)
	assertInUse(t, dest)
	l.Unlock()
	assertNoFile(t, dest+".lock")
}

func TestLockOutputWorksForANameWithNoRoomForTheSuffix(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, strings.Repeat("a", 251)+".mkv")
	l := mustLock(t, dest)
	assertInUse(t, dest)
	l.Unlock()
	assertNoFile(t, WorkName(dest, ".lock"))
}

func TestLockOutputRefusesALockNameThatIsNotARegularFile(t *testing.T) {
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, dir, name string)
	}{
		{"directory", func(t *testing.T, _, name string) {
			if err := os.Mkdir(name, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink", func(t *testing.T, dir, name string) {
			victim := filepath.Join(dir, "victim")
			if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(victim, name); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dest := filepath.Join(dir, "out.mkv")
			tc.plant(t, dir, dest+".lock")
			if _, err := LockOutput(dest); !errors.Is(err, ErrNotRegular) {
				t.Fatalf("lock = %v, want ErrNotRegular", err)
			}
			if _, err := os.Lstat(dest + ".lock"); err != nil {
				t.Fatalf("what was at the lock name: %v, want it left alone", err)
			}
		})
	}
}

func TestLockOutputFailsWithoutItsDirectory(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "missing", "out.mkv")
	if _, err := LockOutput(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lock in a missing directory = %v, want ErrNotExist", err)
	}
}

func replaceLockFile(t *testing.T, fn func(*os.File) error) {
	t.Helper()
	old := lockFile
	t.Cleanup(func() { lockFile = old })
	lockFile = fn
}

func TestLockOutputStillExcludesThisProcessWhereFilesCannotBeLocked(t *testing.T) {
	replaceLockFile(t, func(*os.File) error { return errLockUnsupported })
	dest := filepath.Join(t.TempDir(), "out.mkv")
	l := mustLock(t, dest)
	assertInUse(t, dest)
	l.Unlock()
	mustLock(t, dest).Unlock()
	assertNoFile(t, dest+".lock")
}

func TestLockOutputReportsAFailedLockAndLeavesTheOutputFree(t *testing.T) {
	broken := errors.New("disk on fire")
	replaceLockFile(t, func(*os.File) error { return broken })
	dest := filepath.Join(t.TempDir(), "out.mkv")
	if _, err := LockOutput(dest); !errors.Is(err, broken) {
		t.Fatalf("lock = %v, want the lock's own error", err)
	}
	replaceLockFile(t, func(*os.File) error { return nil })
	mustLock(t, dest).Unlock()
}

func TestLockOutputTriesAgainWhenTheFileItLockedWasRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file cannot be removed on Windows")
	}
	dest := filepath.Join(t.TempDir(), "out.mkv")
	real, calls := lockFile, 0
	replaceLockFile(t, func(f *os.File) error {
		if calls++; calls == 1 {
			if err := os.Remove(f.Name()); err != nil {
				t.Fatal(err)
			}
		}
		return real(f)
	})
	l := mustLock(t, dest)
	defer l.Unlock()
	if calls != 2 {
		t.Fatalf("%d locks taken, want a second one on the file now at the name", calls)
	}
	assertInUse(t, dest)
}

func TestLockOutputGivesUpWhenItsFileKeepsBeingRemoved(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file cannot be removed on Windows")
	}
	dest := filepath.Join(t.TempDir(), "out.mkv")
	replaceLockFile(t, func(f *os.File) error { return os.Remove(f.Name()) })
	assertInUse(t, dest)
}

func TestUnlockLeavesALockFileThatIsNotItsOwn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("an open file cannot be removed on Windows")
	}
	dest := filepath.Join(t.TempDir(), "out.mkv")
	first := mustLock(t, dest)
	if err := os.Remove(dest + ".lock"); err != nil {
		t.Fatal(err)
	}
	second := mustLock(t, dest)
	defer second.Unlock()
	first.Unlock()
	assertInUse(t, dest)
}

func TestLockOutputHasOneHolderAtATimeUnderContention(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	var holders, taken atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				l, err := LockOutput(dest)
				if errors.Is(err, ErrInUse) {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				if n := holders.Add(1); n != 1 {
					t.Errorf("%d holders at once", n)
				}
				taken.Add(1)
				runtime.Gosched()
				holders.Add(-1)
				l.Unlock()
			}
		})
	}
	wg.Wait()
	if taken.Load() == 0 {
		t.Fatal("nobody took the lock")
	}
}

func TestLockOutputRefusesAFileWithContentAtItsNameAndKeepsIt(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	if err := os.WriteFile(dest+".lock", []byte("someone's notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := LockOutput(dest)
	if err == nil {
		l.Unlock()
	}
	if !errors.Is(err, ErrNotLockFile) {
		t.Errorf("lock = %v, want ErrNotLockFile", err)
	}
	if err == nil || !strings.Contains(err.Error(), dest+".lock") {
		t.Errorf("error = %v, want it to name the file in the way", err)
	}
	if got := readFile(t, dest+".lock"); got != "someone's notes" {
		t.Errorf("file = %q, want it untouched", got)
	}
}

func TestUnlockKeepsALockFileThatWasWrittenTo(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "out.mkv")
	l := mustLock(t, dest)
	if _, err := l.f.WriteString("someone's notes"); err != nil {
		t.Fatal(err)
	}
	l.Unlock()
	if got := readFile(t, dest+".lock"); got != "someone's notes" {
		t.Errorf("file = %q, want it untouched", got)
	}
}

func TestLockCoversOnlyOtherNamesOfItsOutput(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "video.mkv")
	l, err := LockOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Unlock()
	defer mustLock(t, filepath.Join(dir, "running.mkv")).Unlock()
	for dest, want := range map[string]bool{
		filepath.Join(dir, "running.mkv"):       false,
		out:                                     true,
		dir + "/./video.mkv":                    true,
		filepath.Join(dir, "other.mkv"):         false,
		filepath.Join(dir, "none", "video.mkv"): false,
	} {
		if got, err := l.Covers(dest); err != nil || got != want {
			t.Errorf("Covers(%s) = %v, %v, want %v", dest, got, err, want)
		}
	}
	if _, err := l.Covers(filepath.Join(dir, "bad\x00name")); err == nil {
		t.Error("a name that cannot be looked up was judged")
	}
}

func TestLockCoversFailsOnceItsFileIsGone(t *testing.T) {
	out := filepath.Join(t.TempDir(), "video.mkv")
	l, err := LockOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Unlock()
	if err := os.Remove(out + ".lock"); err != nil {
		t.Skipf("the lock file cannot be removed while open: %v", err)
	}
	if _, err := l.Covers(out); !errors.Is(err, ErrChanged) {
		t.Errorf("err %v, want ErrChanged", err)
	}
}
