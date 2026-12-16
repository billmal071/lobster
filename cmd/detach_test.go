package cmd

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"lobster/internal/media"
	"lobster/internal/provider"
)

// containsArg reports whether args contains want as a contiguous, exact
// subsequence. Deliberately not implemented via strings.Join + Contains:
// joining collapses argv into one string, so "play" would also match
// "--replay" or a path component, and "--ref REF123" would match even if
// they landed as one mangled argv entry instead of two adjacent ones.
func containsArg(args []string, want ...string) bool {
	for i := 0; i+len(want) <= len(args); i++ {
		match := true
		for j, w := range want {
			if args[i+j] != w {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// hermeticCacheDir points os.UserCacheDir at a throwaway directory so tests
// never touch (or depend on) the real user cache dir.
func hermeticCacheDir(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("LocalAppData", dir)
	case "darwin":
		t.Setenv("HOME", dir)
	default:
		t.Setenv("XDG_CACHE_HOME", dir)
	}
}

// withInheritedFlags forces the same persistent-flag merge cobra performs
// before RunE during a real Execute() (see (*cobra.Command).mergePersistentFlags),
// the same technique play_test.go's withBaseFlag uses, generalized to any
// flag name a test needs to Set/Changed on playCmd directly rather than
// through Execute(). Restores each flag's Changed bit and value afterward.
func withInheritedFlags(t *testing.T, c *cobra.Command, names ...string) {
	t.Helper()
	c.InheritedFlags() // side effect: merges rootCmd's persistent flags into c.Flags()
	for _, name := range names {
		f := c.Flags().Lookup(name)
		if f == nil {
			t.Fatalf("%s.Flags().Lookup(%q) is nil after merge", c.Name(), name)
		}
		prevChanged, prevVal := f.Changed, f.Value.String()
		t.Cleanup(func() {
			f.Changed = prevChanged
			_ = f.Value.Set(prevVal)
		})
	}
}

// The supervisor must be told to actually play, and must be marked supervised
// so it does not recurse into spawning another supervisor.
func TestSupervisorArgsArePlayableAndNonRecursive(t *testing.T) {
	args := supervisorArgs("/usr/bin/lobster", "REF123", 2, 3, nil)

	if args[0] != "/usr/bin/lobster" || args[1] != "play" {
		t.Fatalf("args %v do not invoke play", args)
	}
	if !containsArg(args, "--ref", "REF123") {
		t.Fatalf("args %v do not carry the ref", args)
	}
	if !containsArg(args, "--season", "2") || !containsArg(args, "--episode", "3") {
		t.Fatalf("args %v lost season/episode", args)
	}
	if !containsArg(args, "--supervised") {
		t.Fatalf("args %v missing --supervised; the child would spawn its own child forever", args)
	}
	if containsArg(args, "--detach") {
		t.Fatalf("args %v still carry --detach; that is the recursion", args)
	}
}

// Season and episode are meaningless for a film and must not be passed as
// zeroes, which the play command would reject.
func TestSupervisorArgsOmitZeroSeasonEpisode(t *testing.T) {
	args := supervisorArgs("/usr/bin/lobster", "REF", 0, 0, nil)
	if containsArg(args, "--season") || containsArg(args, "--episode") {
		t.Fatalf("args %v pass zero season/episode", args)
	}
}

// extra is appended verbatim, exercising the mechanism forwardedArgs relies
// on independent of any particular flag.
func TestSupervisorArgsAppendsExtra(t *testing.T) {
	args := supervisorArgs("/usr/bin/lobster", "REF", 2, 3, []string{"--base", "yts"})
	if !containsArg(args, "--base", "yts") {
		t.Fatalf("args %v do not carry extra", args)
	}
	// Distinct from the zero-season/episode case: season/episode are present
	// here alongside extra, so this is not testing the same thing twice.
	if !containsArg(args, "--season", "2") || !containsArg(args, "--episode", "3") {
		t.Fatalf("args %v lost season/episode alongside extra", args)
	}
}

func TestSupervisorArgsOmitsExtraWhenNil(t *testing.T) {
	args := supervisorArgs("/usr/bin/lobster", "REF", 0, 0, nil)
	if containsArg(args, "--base") {
		t.Fatalf("args %v carry --base though extra was nil", args)
	}
}

// detachChildArgv is the actual decision point: it must read the flag's real
// Changed() state via cmd, not just plumb a value through. An implementation
// that hardcoded "no override" or unconditionally forwarded flagBase would
// pass a test that only exercises supervisorArgs directly — these two tests
// exercise detachChildArgv itself, in both directions, driving Changed()
// through playCmd the same way a real Execute() would.
func TestDetachChildArgvPropagatesExplicitBase(t *testing.T) {
	withInheritedFlags(t, playCmd, "base")
	prevRef, prevS, prevE := flagRef, flagSeason, flagEpisode
	flagRef, flagSeason, flagEpisode = "REF", 0, 0
	t.Cleanup(func() { flagRef, flagSeason, flagEpisode = prevRef, prevS, prevE })

	if err := playCmd.Flags().Set("base", "yts"); err != nil {
		t.Fatalf("Set --base: %v", err)
	}

	got := detachChildArgv(playCmd, "/usr/bin/lobster", "REF")
	if !containsArg(got, "--base", "yts") {
		t.Fatalf("detachChildArgv(...) = %v, want explicit --base forwarded", got)
	}
}

func TestDetachChildArgvOmitsBaseWhenNotExplicit(t *testing.T) {
	withInheritedFlags(t, playCmd, "base")
	prevRef, prevS, prevE := flagRef, flagSeason, flagEpisode
	flagRef, flagSeason, flagEpisode = "REF", 0, 0
	t.Cleanup(func() { flagRef, flagSeason, flagEpisode = prevRef, prevS, prevE })
	// Deliberately do not Set("base", ...): Changed must be false here.

	got := detachChildArgv(playCmd, "/usr/bin/lobster", "REF")
	if containsArg(got, "--base") {
		t.Fatalf("detachChildArgv(...) = %v, forwarded --base though it was not explicit", got)
	}
}

// forwardedArgs is the table-driven mechanism behind detachChildArgv. Cover
// it at its own level: a string flag, a bool flag, and the "nothing passed"
// case, so a change that forwards unconditionally or drops the table entirely
// cannot pass by accident.
func TestForwardedArgsIncludesExplicitStringAndBoolFlags(t *testing.T) {
	withInheritedFlags(t, playCmd, "quality", "no-subs")

	if err := playCmd.Flags().Set("quality", "1080"); err != nil {
		t.Fatalf("Set --quality: %v", err)
	}
	if err := playCmd.Flags().Set("no-subs", "true"); err != nil {
		t.Fatalf("Set --no-subs: %v", err)
	}

	got := forwardedArgs(playCmd)
	if !containsArg(got, "--quality", "1080") {
		t.Fatalf("forwardedArgs(...) = %v, missing explicit --quality", got)
	}
	if !containsArg(got, "--no-subs=true") {
		t.Fatalf("forwardedArgs(...) = %v, missing explicit --no-subs=true", got)
	}
}

// Changed() is also true for an explicit "--flag=false": the caller did pass
// it, they just passed false. A bare "--"+name always means true to cobra,
// so forwarding an explicit --continue=false as a bare --continue would
// invert it — the child would resume from history when the caller explicitly
// asked it not to. The value must travel with the flag.
func TestForwardedArgsPreservesExplicitFalseBool(t *testing.T) {
	withInheritedFlags(t, playCmd, "continue")

	if err := playCmd.Flags().Set("continue", "false"); err != nil {
		t.Fatalf("Set --continue=false: %v", err)
	}

	got := forwardedArgs(playCmd)
	if !containsArg(got, "--continue=false") {
		t.Fatalf("forwardedArgs(...) = %v, missing explicit --continue=false", got)
	}
	if containsArg(got, "--continue") {
		t.Fatalf("forwardedArgs(...) = %v, forwarded a bare --continue for an explicit false (inverts it)", got)
	}
}

func TestForwardedArgsOmitsFlagsNotPassed(t *testing.T) {
	withInheritedFlags(t, playCmd, "player", "provider", "language", "audio-language", "debug", "base")

	got := forwardedArgs(playCmd)
	if len(got) != 0 {
		t.Fatalf("forwardedArgs(...) = %v, want none: nothing was passed explicitly", got)
	}
}

// --download is rejected earlier in playRun and must never reach detach's
// forwarding table, explicit or not.
func TestForwardedArgsNeverForwardsDownload(t *testing.T) {
	for _, f := range forwardedStringFlags {
		if f.name == "download" {
			t.Fatalf("forwardedStringFlags carries --download; it must never be forwarded")
		}
	}
	for _, f := range forwardedBoolFlags {
		if f.name == "download" {
			t.Fatalf("forwardedBoolFlags carries --download; it must never be forwarded")
		}
	}
}

// flagContinue is read inside playStream (cmd/search.go:560) to load history
// and set the resume position. Without forwarding it, `lobster play --ref R
// --continue --detach` would silently start from the beginning despite the
// caller explicitly asking to resume — the same bug class as the other
// seven flags.
func TestForwardedArgsIncludesExplicitContinue(t *testing.T) {
	withInheritedFlags(t, playCmd, "continue")

	if err := playCmd.Flags().Set("continue", "true"); err != nil {
		t.Fatalf("Set --continue: %v", err)
	}

	got := forwardedArgs(playCmd)
	if !containsArg(got, "--continue=true") {
		t.Fatalf("forwardedArgs(...) = %v, missing explicit --continue=true", got)
	}
}

// flagJSON is read inside playStream (cmd/search.go:470), where it prints
// stream metadata and returns *before playing*. Forwarding it to the
// supervised child would make the child print JSON into its log and exit
// without ever starting playback, while the parent had already reported
// "status":"started" — so omitting it is a deliberate decision, not a gap.
// This test pins that decision so a later "make forwarding exhaustive"
// change does not silently turn it back into a bug.
func TestForwardedArgsNeverForwardsJSON(t *testing.T) {
	withInheritedFlags(t, playCmd, "json")

	if err := playCmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("Set --json: %v", err)
	}

	got := forwardedArgs(playCmd)
	if containsArg(got, "--json") {
		t.Fatalf("forwardedArgs(...) = %v, forwarded --json; the child would print metadata and never play", got)
	}
}

// createDetachLog must hand back distinct files on repeated calls (no reuse
// or truncation of a previous run's log) without needing to know any pid up
// front.
func TestCreateDetachLogIsUnique(t *testing.T) {
	hermeticCacheDir(t)

	f1, err := createDetachLog()
	if err != nil {
		t.Fatalf("createDetachLog: %v", err)
	}
	defer f1.Close()
	f2, err := createDetachLog()
	if err != nil {
		t.Fatalf("createDetachLog: %v", err)
	}
	defer f2.Close()

	if f1.Name() == f2.Name() {
		t.Fatalf("createDetachLog returned the same path twice: %q", f1.Name())
	}
}

// waitLiveness must reap the child via Wait, not merely poll its pid: an
// unwaited child becomes a zombie on Unix (kill(pid,0) still succeeds) and
// holds an open handle on Windows (reserving the pid) — either way a
// pid-only check always reports "alive". These tests drive a real child
// process (this same test binary, re-exec'd as a disposable helper via
// LOBSTER_TEST_HELPER_EXIT_CODE — see TestMain in fallback_providers_test.go)
// so the reap is exercised for real, not asserted by reading the source.
func TestWaitLivenessDetectsImmediateExit(t *testing.T) {
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(), "LOBSTER_TEST_HELPER_EXIT_CODE=1")
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// The window must outlast child *startup*, not just its exit: on a cold
	// Windows CI runner, spawning the test binary alone can exceed 200ms, so a
	// tight window sees a child that hasn't exited yet and correctly — but
	// uselessly — reports it alive. Wait returns the moment the child exits,
	// so a generous window costs nothing when the test passes.
	if alive, err := waitLiveness(c, 10*time.Second); alive {
		t.Fatal("waitLiveness reported alive for a process that already exited")
	} else if err == nil {
		t.Fatal("waitLiveness lost the child's nonzero exit status")
	}
}

func TestWaitLivenessReportsSuccessfulEarlyExit(t *testing.T) {
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(), "LOBSTER_TEST_HELPER_EXIT_CODE=0")
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if alive, err := waitLiveness(c, 10*time.Second); alive || err != nil {
		t.Fatalf("waitLiveness = alive %v, err %v; want successful early exit", alive, err)
	}
}

func TestWaitLivenessReportsAliveWhileChildStillRunning(t *testing.T) {
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(),
		"LOBSTER_TEST_HELPER_EXIT_CODE=0",
		"LOBSTER_TEST_HELPER_SLEEP_MS=5000",
	)
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = c.Process.Kill() })

	if alive, err := waitLiveness(c, 100*time.Millisecond); !alive || err != nil {
		t.Fatal("waitLiveness reported dead for a process still running")
	}
}

func TestDetachedBrowserHandoffRequiresDedicatedExitStatus(t *testing.T) {
	handoffCmd := exec.Command(os.Args[0], "-test.run=TestHelperProcess")
	handoffCmd.Env = append(os.Environ(), "LOBSTER_TEST_HELPER_EXIT_CODE=70")
	handoffErr := handoffCmd.Run()
	failureCmd := exec.Command(os.Args[0], "-test.run=TestHelperProcess")
	failureCmd.Env = append(os.Environ(), "LOBSTER_TEST_HELPER_EXIT_CODE=1")
	failureErr := failureCmd.Run()
	cases := []struct {
		name  string
		alive bool
		err   error
		want  bool
	}{
		{name: "still running", alive: true, want: false},
		{name: "generic successful exit", want: false},
		{name: "failed child", err: failureErr, want: false},
		{name: "browser handoff", err: handoffErr, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := detachedBrowserHandoff(tc.alive, tc.err); got != tc.want {
				t.Fatalf("detachedBrowserHandoff = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWaitBrowserOutcomeWaitsPastMediaLivenessForBrowserLaunch(t *testing.T) {
	modeFile := filepath.Join(t.TempDir(), "mode.signal")
	c := exec.Command(os.Args[0])
	c.Env = append(os.Environ(),
		"LOBSTER_TEST_HELPER_EXIT_CODE=70",
		"LOBSTER_TEST_HELPER_SLEEP_MS=1100",
		"LOBSTER_TEST_HELPER_MODE_FILE="+modeFile,
		"LOBSTER_TEST_HELPER_MODE=browser",
	)
	if err := c.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	mode, alive, err := waitBrowserOutcome(c, modeFile, 3*time.Second)
	if mode != "browser" || alive || detachedExitCode(err) != exitBrowserHandoff {
		t.Fatalf("waitBrowserOutcome = mode %q, alive %v, exit %d; want completed browser handoff", mode, alive, detachedExitCode(err))
	}
}

// A supervised process must play, not spawn another supervisor. Without this
// guard --detach forks forever.
func TestSupervisedPlayDoesNotDetachAgain(t *testing.T) {
	hostileEnv(t)
	captureAgentOut(t)

	prevProv := agentProvider
	agentProvider = func() provider.Provider { return &stubProvider{} }
	t.Cleanup(func() { agentProvider = prevProv })

	called := false
	prevPlay := agentResolveAndPlay
	agentResolveAndPlay = func(provider.Provider, media.SearchResult, int, int) error {
		called = true
		return nil
	}
	t.Cleanup(func() { agentResolveAndPlay = prevPlay })

	ref, err := encodeRef(playRef{ID: "movie/x", Title: "X", Type: "movie"})
	if err != nil {
		t.Fatalf("encodeRef: %v", err)
	}
	prevRef, prevD, prevS := flagRef, flagDetach, flagSupervised
	flagRef, flagDetach, flagSupervised = ref, true, true
	t.Cleanup(func() { flagRef, flagDetach, flagSupervised = prevRef, prevD, prevS })

	if err := playRun(playCmd, nil); err != nil {
		t.Fatalf("playRun: %v", err)
	}
	if !called {
		t.Fatal("supervised play did not reach playback; it re-detached instead")
	}
}

// The player-availability precondition must run before the --detach
// dispatch, not after: otherwise a detached invocation would fork a
// supervisor that fails silently into its own log file, leaving the caller
// with a misleading "status":"started"-or-hang instead of an immediate
// exit-4 report. This test drives playRun with flagDetach=true and an
// unavailable player and asserts it never reaches playDetached: if it did,
// os.Executable()/exec.Command would run for real (no seam exists for
// playDetached itself), which would either fail loudly in a way distinct
// from exitPlayerUnavailable or spawn a real child process — neither of
// which this test permits.
func TestPlayDetachedUnavailablePlayerExitsFourBeforeSpawning(t *testing.T) {
	hostileEnv(t)
	captureAgentOut(t)

	prevCheck := agentPlayerCheck
	agentPlayerCheck = func() (bool, string) { return false, "vlc" }
	t.Cleanup(func() { agentPlayerCheck = prevCheck })

	ref, err := encodeRef(playRef{ID: "movie/x", Title: "X", Type: "movie"})
	if err != nil {
		t.Fatalf("encodeRef: %v", err)
	}
	prevRef, prevD, prevS := flagRef, flagDetach, flagSupervised
	flagRef, flagDetach, flagSupervised = ref, true, false
	t.Cleanup(func() { flagRef, flagDetach, flagSupervised = prevRef, prevD, prevS })

	err = playRun(playCmd, nil)
	var ee *exitError
	if !errors.As(err, &ee) {
		t.Fatalf("playRun returned %T (%v), want *exitError", err, err)
	}
	if ee.code != exitPlayerUnavailable {
		t.Fatalf("exit code = %d, want %d", ee.code, exitPlayerUnavailable)
	}
}

// The parent waits detachLiveness (one second) before declaring success, but
// provider search and stream extraction routinely take five to thirty
// seconds, so the common failure lands after the parent has already exited 0.
// Claiming "playing" at that point is a claim the parent cannot support; all
// it knows is that a player process started. The agent is told to read "log"
// when the user reports nothing happened, so that key is part of the contract
// too.
func TestDetachPayloadReportsStartedNotPlaying(t *testing.T) {
	got := detachPayload(4242, "Some Show", "/tmp/play-x.log")

	if got["status"] != "started" {
		t.Fatalf("status = %v, want \"started\" (a one-second liveness window cannot prove playback)", got["status"])
	}
	if got["log"] != "/tmp/play-x.log" {
		t.Fatalf("log = %v, want the log path; it is the agent's only way to see what happened after the parent exited", got["log"])
	}
	if got["pid"] != 4242 {
		t.Fatalf("pid = %v, want 4242", got["pid"])
	}
	if got["title"] != "Some Show" {
		t.Fatalf("title = %v, want Some Show", got["title"])
	}
}

func TestBrowserDetachPayloadDoesNotReportDeadPIDOrResumeTracking(t *testing.T) {
	got := browserHandoffPayload("Example Match", "/tmp/play-x.log")
	if got["status"] != "opened" {
		t.Fatalf("status = %v, want opened", got["status"])
	}
	if _, ok := got["pid"]; ok {
		t.Fatalf("browser handoff reports a dead supervisor PID: %#v", got["pid"])
	}
	if got["resume_tracking"] != false {
		t.Fatalf("resume_tracking = %v, want false for a browser handoff", got["resume_tracking"])
	}
}
