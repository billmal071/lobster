package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
)

// agentSchema versions the machine-readable contract. A skill written against a
// different lobster can detect the mismatch instead of silently misparsing.
const agentSchema = 1

// Exit codes for the agent-facing commands. 2 and 3 are deliberately distinct:
// "no such title" and "the title exists but every source is down" call for
// completely different advice, and on this repo the latter is the common one.
const (
	// exitUsage covers everything the caller could have got right by
	// invoking the command differently: a bad ref, a missing argument, an
	// unknown flag, an invalid configuration value.
	exitUsage             = 1
	exitNoResults         = 2
	exitProvidersFailed   = 3
	exitPlayerUnavailable = 4
	// exitBrowserHandoff signals that a supervised child opened a browser URL
	// successfully and has no playback process left to supervise.
	exitBrowserHandoff = 70
	// exitStaleLiveRef is a supervised child's bad_ref refusal of an unkeyed live ref; playDetached reports it as exitUsage.
	exitStaleLiveRef = 71
	// exitLiveNotConfigured is a supervised child's not_configured refusal of a live ref; playDetached reports it as exitUsage.
	exitLiveNotConfigured = 72
)

// agentOut is where JSON payloads go. A package var so tests can capture them
// without touching the real stdout.
var agentOut io.Writer = os.Stdout

// exitError carries a process exit code up to Execute. The JSON envelope has
// already been written by the time this is returned, so Execute must not print
// it again.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

// emitJSON writes one payload to stdout with the schema marker attached.
func emitJSON(payload map[string]any) error {
	out := make(map[string]any, len(payload)+1)
	for k, v := range payload {
		out[k] = v
	}
	// Set after the copy so a caller-supplied "schema" key can never win;
	// the envelope's schema marker must always be authoritative.
	out["schema"] = agentSchema
	enc := json.NewEncoder(agentOut)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// emitErr writes the error envelope and returns an *exitError carrying the
// process exit code.
func emitErr(code string, exit int, format string, a ...any) error {
	return emitErrDetail(code, exit, nil, format, a...)
}

// emitErrDetail is emitErr with extra machine-readable fields merged into the
// error object, for a failure whose cause does not fit in one sentence.
//
// The caller it exists for is a failed stream resolution: nine to eleven
// providers each gave their own reason, and a message long enough to carry all
// of them is a message nobody reads — while dropping them loses the only
// information that says what to do next. So the message stays one line and the
// detail goes in a sibling field the caller can iterate.
//
// Additive, and deliberately so. agentSchema is documented as a shape-compat
// marker ("a skill written against a different lobster can detect the
// mismatch"), not a closed field set, and every existing consumer reads
// error.code and error.message by name — neither of which this can displace,
// because both are written after the merge.
func emitErrDetail(code string, exit int, detail map[string]any, format string, a ...any) error {
	msg := fmt.Sprintf(format, a...)
	e := make(map[string]any, len(detail)+2)
	for k, v := range detail {
		e[k] = v
	}
	// After the copy, so a detail key can never shadow the two fields the
	// envelope contract guarantees.
	e["code"] = code
	e["message"] = msg
	_ = emitJSON(map[string]any{"error": e})
	return &exitError{code: exit, err: fmt.Errorf("%s: %s", code, msg)}
}

// agentCommands is the set of commands that speak the JSON envelope contract.
// It is consulted by loadConfig, which is registered on the *root* command and
// therefore runs for interactive and agent invocations alike; the root's
// human-facing "Error: ..." on stderr must not change.
var agentCommands = map[*cobra.Command]bool{}

// markAgentCommand makes cmd's every failure mode machine-readable.
//
// RunE failures already emit an envelope, because every return path inside the
// agent RunE funcs goes through emitErr. But cobra can fail a command before
// RunE is ever called — ParseFlags rejects an unknown flag, ValidateArgs
// rejects the wrong argument count, PersistentPreRunE (loadConfig) rejects an
// invalid --quality. Those three paths returned a bare error which
// SilenceErrors then swallowed, so `lobster find` exited 1 having written
// nothing at all to either stream — while SKILL.md tells the agent that errors
// are JSON on stdout and to parse unconditionally.
//
// Both hooks are installed here rather than on each command literal so the
// three commands cannot drift apart, and so adding a fourth agent command is a
// single call.
func markAgentCommand(cmd *cobra.Command) {
	agentCommands[cmd] = true

	// Cobra would otherwise print the error and the usage block on stderr,
	// which is noise for a caller parsing stdout; the envelope carries the
	// same information in a form it can branch on.
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true

	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return emitErr("usage", exitUsage, "%v", err)
	})

	inner := cmd.Args
	if inner == nil {
		inner = cobra.ArbitraryArgs
	}
	cmd.Args = func(c *cobra.Command, args []string) error {
		if err := inner(c, args); err != nil {
			return emitErr("usage", exitUsage, "%v", err)
		}
		return nil
	}
}

// isAgentCommand reports whether cmd speaks the JSON envelope contract.
func isAgentCommand(cmd *cobra.Command) bool {
	return cmd != nil && agentCommands[cmd]
}
