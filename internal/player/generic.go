package player

import (
	"fmt"
	"os"
	"os/exec"

	"lobster/internal/media"
)

// Generic implements the Player interface for players like iina and celluloid
// that accept mpv-compatible arguments.
type Generic struct {
	name      string
	audioLang string
}

func (g *Generic) Name() string { return g.name }

func (g *Generic) Available() bool {
	_, err := exec.LookPath(g.name)
	return err == nil
}

// Play launches the generic player. Position tracking is not supported, so
// every result carries a default position rather than a measurement and is
// marked PositionUnknown and PositionUntracked.
func (g *Generic) Play(stream *media.Stream, title string, startPos float64, subFiles []string) (PlayResult, error) {
	stream, cleanup, err := wrapDeobfuscated(stream)
	if err != nil {
		return untrackedPosition(), err
	}
	defer cleanup()

	args := []string{stream.URL}

	// Both iina and celluloid accept mpv-style flags
	args = append(args, "--force-media-title="+title)
	args = append(args, genericAudioLangArgs(g.name, g.audioLang)...)
	args = append(args, genericHeaderArgs(os.Stderr, g.name, stream)...)

	if startPos > 0 {
		args = append(args, fmt.Sprintf("--start=+%.0f", startPos))
	}

	for _, sf := range subFiles {
		args = append(args, "--sub-file="+sf)
	}

	cmd := exec.Command(g.name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin

	if err := runPlayerCmd(cmd); err != nil {
		if _, ok := err.(*exec.ExitError); ok {
			return untrackedPosition(), nil
		}
		return untrackedPosition(), fmt.Errorf("running %s: %w", g.name, err)
	}

	return untrackedPosition(), nil
}
