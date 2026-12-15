package cli

import (
	"fmt"
	"io"
	"os"
	"time"
)

// Unified installer UI API shared by install.sh and `self-update`.
// Ported from the demo installer prototype (main.py): same truecolor
// palette, same braille spinner / shimmer animations, same step
// wording. In install.sh the primitives are step_begin/step_end and
// shimmer_begin/shimmer_end wrapped around real shell phases; here
// Spinner/Shimmer take the work function directly. Colors are enabled
// only on a terminal stdout without NO_COLOR (demo: sys.stdout.isatty()
// and "NO_COLOR" not in env); otherwise the finished label is printed
// plain, exactly like the demo's non-color path.

type uiColor struct{ r, g, b int }

var (
	uiWhite = uiColor{255, 255, 255}
	uiBlue  = uiColor{138, 178, 204}
	uiGray  = uiColor{154, 165, 177}
)

const resetSeq = "\033[0m"

var brailleFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// installerUIPause mirrors the demo: 0.07s per frame, 0.02s with --fast.
const installerUIPause = 70 * time.Millisecond

// minSpinnerFrames keeps the demo's theatrical floor (two full braille
// cycles) when the underlying work finishes almost instantly.
const minSpinnerFrames = 20

type installerUI struct {
	out   io.Writer
	color bool
	pause time.Duration
}

func stdoutIsTTY(out io.Writer) bool {
	f, ok := out.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func newInstallerUI(out io.Writer) *installerUI {
	_, noColor := os.LookupEnv("NO_COLOR")
	return &installerUI{
		out:   out,
		color: stdoutIsTTY(out) && !noColor,
		pause: installerUIPause,
	}
}

// paint applies a truecolor foreground (demo paint()).
func (ui *installerUI) paint(text string, c uiColor) string {
	if !ui.color {
		return text
	}
	return fmt.Sprintf("\033[38;2;%d;%d;%dm%s%s", c.r, c.g, c.b, text, resetSeq)
}

func (ui *installerUI) draw(line string) {
	fmt.Fprintf(ui.out, "\r\033[K%s%s", line, resetSeq)
}

func (ui *installerUI) finish(line string) {
	fmt.Fprintf(ui.out, "\r\033[K%s%s\n", line, resetSeq)
}

// Begin hides the cursor (demo main); End restores it. Callers must
// pair them, including on error paths.
func (ui *installerUI) Begin() {
	if ui.color {
		fmt.Fprint(ui.out, "\033[?25l")
	}
}

func (ui *installerUI) End() {
	if ui.color {
		fmt.Fprint(ui.out, "\033[?25h")
	}
}

func (ui *installerUI) doneOr(label, done string) string {
	if done != "" {
		return done
	}
	return label
}

// Spinner runs work while animating the braille spinner (demo
// spinner()). The finished line is done (or label) in white.
func (ui *installerUI) Spinner(label, done string, work func() error) error {
	if !ui.color {
		err := work()
		if err != nil {
			// Honest failure: ✗ + step label, never the success
			// text (e.g. "Catalogs Snowman are built").
			fmt.Fprintf(ui.out, "✗ %s\n", label)
			return err
		}
		fmt.Fprintln(ui.out, ui.doneOr(label, done))
		return err
	}
	errCh := make(chan error, 1)
	go func() { errCh <- work() }()
	frames := 0
	for {
		select {
		case err := <-errCh:
			if err != nil {
				// Error: finish immediately (no frame floor) with
				// a gray ✗ marker; the done success text is never
				// shown.
				ui.finish(ui.paint("✗ ", uiGray) + ui.paint(label, uiWhite))
				return err
			}
			// Work finished: keep animating until the two-cycle
			// floor, then finish. (err is already consumed, so
			// loop termination must not re-read errCh.)
			for ; frames < minSpinnerFrames; frames++ {
				ui.drawSpinnerFrame(label, frames)
				time.Sleep(ui.pause)
			}
			ui.finish(ui.paint(ui.doneOr(label, done), uiWhite))
			return err
		default:
		}
		ui.drawSpinnerFrame(label, frames)
		time.Sleep(ui.pause)
		frames++
	}
}

func (ui *installerUI) drawSpinnerFrame(label string, frame int) {
	f := brailleFrames[frame%len(brailleFrames)]
	// Spinner frame on the LEFT of the label.
	ui.draw(fmt.Sprintf("%s %s", ui.paint(f, uiGray), ui.paint(label, uiWhite)))
}

// Shimmer sweeps a white highlight across word left-to-right while work
// runs (demo shimmer()), finishing with the whole word in blue.
func (ui *installerUI) Shimmer(label, word string, work func() error) error {
	if !ui.color {
		err := work()
		if err != nil {
			fmt.Fprintf(ui.out, "✗ %s%s\n", label, word)
			return err
		}
		fmt.Fprintf(ui.out, "%s%s\n", label, word)
		return err
	}
	// (color path below likewise finishes with the fully swept word;
	// the caller reports any error right after)
	errCh := make(chan error, 1)
	go func() { errCh <- work() }()
	runes := []rune(word)
	swept := false
	for {
		select {
		case err := <-errCh:
			if err != nil {
				// Error: gray ✗ + white label + gray word; never
				// the fully-swept blue success word, and no
				// success sweep is drawn.
				ui.finish(ui.paint("✗ ", uiGray) + ui.paint(label, uiWhite) + ui.paint(word, uiGray))
				return err
			}
			if !swept && len(runes) > 0 {
				ui.drawShimmerSweep(label, runes, 0)
				time.Sleep(ui.pause)
			}
			ui.finish(fmt.Sprintf("%s%s", ui.paint(label, uiWhite), ui.paint(word, uiBlue)))
			return err
		default:
		}
		for pos := range runes {
			ui.drawShimmerSweep(label, runes, pos)
			time.Sleep(ui.pause)
		}
		swept = true
	}
}

func (ui *installerUI) drawShimmerSweep(label string, runes []rune, pos int) {
	var line string
	for i, ch := range runes {
		c := uiBlue
		if i == pos {
			c = uiWhite
		}
		line += ui.paint(string(ch), c)
	}
	ui.draw(ui.paint(label, uiWhite) + line)
}

// PrintVersionLine mirrors the demo's "Version:" line (blue label).
func (ui *installerUI) PrintVersionLine(version string) {
	fmt.Fprintf(ui.out, "%s %s\n", ui.paint("Version:", uiBlue), version)
}

// PrintReady mirrors the demo's closing line.
func (ui *installerUI) PrintReady() {
	fmt.Fprintf(ui.out, "%s%s%s\n",
		ui.paint("Snowman is ready", uiWhite),
		ui.paint(" — run ", uiGray),
		ui.paint("snowman --help", uiBlue))
}
