//go:build unix

package safefile

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
)

func legacyChildPath(cmd *exec.Cmd, f *os.File) string {
	if !devFDNames(f) {
		return f.Name()
	}
	cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	return devFD + "/" + strconv.Itoa(2+len(cmd.ExtraFiles))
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
