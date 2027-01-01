package player

import (
	"fmt"
	"os"
	"os/exec"

	"lobster/internal/media"
)

// VLC implements the Player interface for VLC media player.
type VLC struct{ audioLang string }

func (v *VLC) Name() string { return "vlc" }

func (v *VLC) Available() bool {
	bin := vlcBinaryName()
	_, err := exec.LookPath(bin)
	if err != nil {
		// vlcBinaryName may return a full path on Windows
		_, err = os.Stat(bin)
	}
	return err == nil
}

// Play launches VLC. VLC has no position tracking here, so every result it
// returns carries a default position rather than a measurement and is marked
// PositionUnknown and PositionUntracked.
func (v *VLC) Play(stream *media.Stream, title string, startPos float64, subFiles []string) (PlayResult, error) {
	warnVLCOrigin(os.Stderr, stream)
	stream, cleanup, err := wrapDeobfuscated(stream)
	if err != nil {
		return untrackedPosition(), err
	}
	defer cleanup()

	args := []string{
		stream.URL,
		"--meta-title", title,
		"--play-and-exit",
	}

	args = append(args, vlcAudioLangArgs(v.audioLang)...)
	args = append(args, vlcHeaderArgs(stream)...)

	if startPos > 0 {
		args = append(args, fmt.Sprintf("--start-time=%.0f", startPos))
	}

	if len(subFiles) > 0 {
		args = append(args, "--sub-file", subFiles[0])
	}

	cmd := exec.Command(vlcBinaryName(), args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	if err := runPlayerCmd(cmd); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			_ = exitErr // VLC exits non-zero on user close
			return untrackedPosition(), nil
		}
		return untrackedPosition(), fmt.Errorf("running vlc: %w", err)
	}

	return untrackedPosition(), nil
}
