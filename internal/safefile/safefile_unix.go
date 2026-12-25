//go:build unix

package safefile

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
)

var devFD = "/dev/fd"

func childPath(cmd *exec.Cmd, f *os.File) string {
	if !devFDNames(f) {
		return f.Name()
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	return devFD + "/" + strconv.Itoa(2+len(cmd.ExtraFiles))
}

func devFDNames(f *os.File) bool {
	want, err := f.Stat()
	if err != nil {
		return false
	}
	probe, err := os.OpenFile(devFD+"/"+strconv.FormatUint(uint64(f.Fd()), 10), os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	defer probe.Close()
	got, err := probe.Stat()
	return err == nil && os.SameFile(want, got)
}

const existingNoFollow = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func linkCount(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 0
}

func refuseSymlink(err error) error {
	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("%w: %w", ErrNotRegular, err)
	}
	return err
}

var groupOf = func(fi os.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Gid, true
}

var chownGroup = func(f *os.File, gid uint32) error { return f.Chown(-1, int(gid)) }

func keepReaders(f *os.File, old os.FileInfo, perm os.FileMode) error {
	oldGid, oldKnown := groupOf(old)
	cur, err := f.Stat()
	if err != nil {
		return err
	}
	if gid, ok := groupOf(cur); !(oldKnown && ok && gid == oldGid) {
		if !oldKnown || chownGroup(f, oldGid) != nil {
			return nil
		}
	}
	bits := umaskAllows(filepath.Dir(f.Name()), perm&0o070)
	if bits == 0 {
		return nil
	}
	return f.Chmod(cur.Mode().Perm() | bits)
}

var probeSeq atomic.Uint64

// umaskAllows returns the bits of want that a plain create would keep under
// the process umask. Chmod ignores the umask, so the bits are read off a
// probe file created with want. Any failure yields no bits.
func umaskAllows(dir string, want os.FileMode) os.FileMode {
	if want == 0 {
		return 0
	}
	name := filepath.Join(dir, fmt.Sprintf(".umask-probe-%d-%d", os.Getpid(), probeSeq.Add(1)))
	p, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, want)
	if err != nil {
		return 0
	}
	defer os.Remove(name)
	defer p.Close()
	fi, err := p.Stat()
	if err != nil {
		return 0
	}
	return fi.Mode().Perm() & want
}
