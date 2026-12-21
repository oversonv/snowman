package cli

import (
	"fmt"
	"github.com/oversonv/snowman/internal/app"
	"io"
	"math/rand"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type downloadEntryState struct {
	name  string
	done  int64
	total int64
}

type operationProgress struct {
	mu          sync.Mutex
	label       string
	started     time.Time
	interactive bool
	colored     bool
	// quiet (flags lane F3): --quiet progress object — no draws, no
	// cursor/ESC sequences, no logged narration; only the keep lines
	// passed to completeWithOutput (the final result) are printed.
	quiet  bool
	snow   *snowField
	log    []string
	live   []string
	paused bool
	closed bool

	phase          string
	resolveDetail  string
	downloads      map[string]*downloadEntryState
	downloadOrder  []string
	downloadStart  time.Time
	downloadLogged bool
	installVerb    string
	installDone    int
	installTotal   int

	stop       chan struct{}
	done       chan struct{}
	stopOnce   sync.Once
	drawnLines int

	// out receives live-screen writes; nil means os.Stdout. Tests inject a
	// counting writer (PERF-12 render-coalescing harness).
	out io.Writer
	// lastFrame holds the truncated lines of the last frame actually
	// written, for identical-frame coalescing in drawLinesLocked.
	lastFrame []string
	// termWidthCache/termWidthAt cache terminalColumns() for
	// progressWidthCacheTTL so ticks don't ioctl per frame (PERF-12).
	termWidthCache int
	termWidthAt    time.Time
}

func (p *operationProgress) stdout() io.Writer {
	if p.out != nil {
		return p.out
	}
	return os.Stdout
}

// terminalWidthLocked returns the cached terminal width, re-querying at
// most once per progressWidthCacheTTL. Caller must hold p.mu.
func (p *operationProgress) terminalWidthLocked() int {
	now := time.Now()
	if p.termWidthCache > 0 && now.Sub(p.termWidthAt) < progressWidthCacheTTL {
		return p.termWidthCache
	}
	p.termWidthCache = terminalColumns()
	p.termWidthAt = now
	return p.termWidthCache
}

func (p *operationProgress) progressLineWidthLocked() int {
	width := p.terminalWidthLocked()
	if width <= 1 {
		return 1
	}
	return width - 1
}

func progressCompletionLabel(label string) string {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "install":
		return "Installation"
	case "remove":
		return "Removal"
	case "updates":
		return "Update"
	case "checking channel":
		return "Channel Check"
	default:
		return label
	}
}

func progressCompletionText(label string, success bool) string {
	text := progressCompletionLabel(label)
	if success {
		return text + " Complete"
	}
	return text + " Failed"
}

func progressActiveLabel(label string) string {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "install":
		return "Installing"
	case "remove":
		return "Removing"
	case "updates":
		return "Updating"
	case "resolving":
		return "Resolving dependencies..."
	case "searching":
		return "Searching packages..."
	case "fetching":
		return "Fetching package info..."
	case "checking channel":
		return "Checking channel..."
	default:
		return label
	}
}

func progressLine(marker, message string) string {
	if marker == "" {
		return message
	}
	return marker + " " + message
}

func spinGlyph(started time.Time, colored bool) string {
	idx := int(time.Since(started)/spinnerFrameInterval) % len(progressFrames)
	frame := progressFrames[idx]
	if colored {
		return "\033[" + colorProgressWhite + "m" + frame + resetColor
	}
	return frame
}

func startOperationProgress(label string) *operationProgress {
	return startLiveScreen(label, "")
}

func startLiveScreen(label, title string) *operationProgress {
	if outputQuiet {
		// Flags lane F3: a quiet progress object (even on a pipe) so
		// callers' non-TTY fallback narration ("Resolving...") is
		// suppressed too; draws are no-ops and only final-result
		// keep lines print. See closeWithLines.
		p := &operationProgress{
			label:     label,
			started:   time.Now(),
			quiet:     true,
			downloads: map[string]*downloadEntryState{},
			stop:      make(chan struct{}),
			done:      make(chan struct{}),
		}
		go p.loop()
		return p
	}
	info, err := os.Stdout.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return nil
	}
	colored := uvColorsEnabled()
	var initialLog []string
	if title != "" {
		if colored {
			initialLog = []string{"\033[2m" + title + resetColor}
		} else {
			initialLog = []string{title}
		}
	}
	p := &operationProgress{
		label:       label,
		started:     time.Now(),
		interactive: true,
		colored:     colored,
		snow:        newSnowField(),
		log:         initialLog,
		phase:       "spinner",
		downloads:   map[string]*downloadEntryState{},
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
	}
	fmt.Fprint(os.Stdout, "\033[?25l")
	go p.loop()
	return p
}

func (p *operationProgress) loop() {
	defer close(p.done)
	if p.quiet {
		<-p.stop
		return
	}
	ticker := time.NewTicker(progressTickInterval)
	defer ticker.Stop()
	p.mu.Lock()
	p.drawLocked()
	p.mu.Unlock()
	for {
		select {
		case <-p.stop:
			return
		case <-ticker.C:
			p.mu.Lock()
			if !p.paused && !p.closed {
				p.drawLocked()
			}
			p.mu.Unlock()
		}
	}
}

// progressLineWidthLocked (above) returns the terminal width available for
// a single-line progress display from the per-instance cache. Keeping the
// live display to one physical row avoids cursor-up redraws, which are
// unreliable in some Android terminal setups.

func truncateProgressLine(value string, maxColumns int) string {
	if maxColumns <= 0 {
		return ""
	}
	var out strings.Builder
	visible := 0
	for i := 0; i < len(value); {
		if value[i] == '\033' && i+1 < len(value) && value[i+1] == '[' {
			j := i + 2
			for j < len(value) {
				c := value[j]
				j++
				if c >= 0x40 && c <= 0x7e {
					break
				}
			}
			out.WriteString(value[i:j])
			i = j
			continue
		}
		r, size := utf8.DecodeRuneInString(value[i:])
		if r == utf8.RuneError && size == 1 {
			r = rune(value[i])
		}
		if visible >= maxColumns {
			break
		}
		out.WriteRune(r)
		visible++
		i += size
	}
	if visible == maxColumns {
		out.WriteString("\033[0m")
	}
	return out.String()
}

func (p *operationProgress) buildLiveLinesLocked() []string {
	spin := spinGlyph(p.started, p.colored)
	switch p.phase {
	case "resolving":
		msg := p.resolveDetail
		if msg == "" {
			msg = "Resolving dependencies..."
		}
		if p.colored {
			msg = "\033[2m" + msg + resetColor
		}
		return []string{progressLine(spin, msg)}
	case "preparing":
		totalCount := len(p.downloadOrder)
		active := make([]*downloadEntryState, 0, totalCount)
		maxLabel := 1
		for _, name := range p.downloadOrder {
			entry := p.downloads[name]
			if entry == nil {
				continue
			}
			if len(entry.name) > maxLabel {
				maxLabel = len(entry.name)
			}
			if entry.total <= 0 || entry.done < entry.total {
				active = append(active, entry)
			}
		}
		doneCount := totalCount - len(active)
		headerText := "Preparing packages..."
		if p.colored {
			headerText = "\033[2m" + headerText + resetColor
		}
		header := fmt.Sprintf("%s %s (%d/%d)", spin, headerText, doneCount, totalCount)
		lines := make([]string, 0, 1+len(active))
		lines = append(lines, header)
		width := p.terminalWidthLocked()
		for _, entry := range active {
			lines = append(lines, formatDownloadLine(entry.name, entry.done, entry.total, maxLabel, width, p.colored))
		}
		return lines
	case "installing":
		verb := p.installVerb
		if verb == "" {
			verb = "Installing"
		}
		return []string{formatInstallBar(spin, verb, p.installDone, p.installTotal, p.colored)}
	default:
		msg := progressActiveLabel(p.label)
		if p.colored {
			msg = "\033[2m" + msg + resetColor
		}
		return []string{progressLine(spin, msg)}
	}
}

func formatDownloadLine(name string, done, total int64, labelWidth, termWidth int, colored bool) string {
	if termWidth < 45 {
		termWidth = 45
	}
	var tail string
	if total <= 0 {
		tail = formatHumanBytes(done)
	} else if total >= 1024*1024 {
		doneMiB := float64(done) / (1024 * 1024)
		totalMiB := float64(total) / (1024 * 1024)
		if termWidth < 70 {
			tail = fmt.Sprintf("%3.1f/%3.1fM", doneMiB, totalMiB)
		} else {
			current := "0 B"
			if done >= 1024*1024 {
				current = fmt.Sprintf("%.2f MiB", doneMiB)
			} else if done >= 1024 {
				current = fmt.Sprintf("%.2f KiB", float64(done)/1024)
			}
			tail = fmt.Sprintf("%10s/%6.2f MiB", current, totalMiB)
		}
	} else {
		doneKiB := float64(done) / 1024
		totalKiB := float64(total) / 1024
		if termWidth < 70 {
			tail = fmt.Sprintf("%3.0f/%3.0fK", doneKiB, totalKiB)
		} else {
			current := "0 B"
			if done >= 1024 {
				current = fmt.Sprintf("%.2f KiB", doneKiB)
			}
			tail = fmt.Sprintf("%10s/%6.2f KiB", current, totalKiB)
		}
	}
	barSize := termWidth - labelWidth - len(tail) - 3
	if barSize > 30 {
		barSize = 30
	}
	if barSize < 4 {
		barSize = 4
	}
	filled := 0
	if total > 0 {
		filled = int(float64(done) / float64(total) * float64(barSize))
		if filled > barSize {
			filled = barSize
		}
		if filled < 0 {
			filled = 0
		}
	}
	empty := barSize - filled
	// Label padding decision (#15): paddedName alignment is kept in
	// BOTH paths so the label column stays aligned across lines;
	// only the glyphs change. The plain fallback uses the same
	// unicode bar glyphs as the colored path, uncolored.
	paddedName := fmt.Sprintf("%-*s", labelWidth, name)
	if colored {
		return fmt.Sprintf("\033[2m%s\033[0m \033[%sm%s\033[%sm%s\033[0m %s",
			paddedName, colorProgressWhite, strings.Repeat("━", filled), colorTrackMuted, strings.Repeat("─", empty), tail)
	}
	return fmt.Sprintf("%s [%s%s] %s", paddedName, strings.Repeat("━", filled), strings.Repeat("─", empty), tail)
}

func formatInstallBar(spin, verb string, count, total int, colored bool) string {
	const barWidth = 20
	filled := 0
	if total > 0 {
		filled = barWidth * count / total
		if filled > barWidth {
			filled = barWidth
		}
		if filled < 0 {
			filled = 0
		}
	}
	empty := barWidth - filled
	if colored {
		return fmt.Sprintf("%s \033[2m%s\033[0m \033[%sm%s\033[%sm%s\033[0m %d/%d",
			spin, verb, colorProgressWhite, strings.Repeat("━", filled), colorTrackMuted, strings.Repeat("─", empty), count, total)
	}
	return fmt.Sprintf("%s %s [%s%s] %d/%d", spin, verb, strings.Repeat("━", filled), strings.Repeat("─", empty), count, total)
}

func progressFrameOutput(line string) string {
	return "\r\033[2K" + line
}

func (p *operationProgress) drawLocked() {
	if p.quiet {
		return
	}
	snowLabel := "Snowflake Build"
	if p.colored {
		snowLabel = "\033[2m" + snowLabel + resetColor
	}
	lines := append([]string{fmt.Sprintf("%s %s", p.snow.render(p.colored), snowLabel)}, p.buildLiveLinesLocked()...)
	p.drawLinesLocked(lines)
}

// drawLinesLocked writes one live frame unless its truncated lines are
// identical to the last frame written (PERF-12 render coalescing). The
// 80ms ticker, 80ms spinner and 180ms snow step mean many ticks produce
// byte-identical frames; skipping those removes redundant terminal writes
// without changing cadence or content. A width change alters the truncated
// lines, so resizes still redraw. Reports whether a frame was written.
// Caller must hold p.mu.
func (p *operationProgress) drawLinesLocked(lines []string) bool {
	if p.quiet {
		return false
	}
	width := p.progressLineWidthLocked()
	truncated := make([]string, len(lines))
	for i := range lines {
		truncated[i] = truncateProgressLine(lines[i], width)
	}
	if equalStringSlices(truncated, p.lastFrame) {
		return false
	}
	var b strings.Builder
	if p.drawnLines > 1 {
		fmt.Fprintf(&b, "\033[%dA", p.drawnLines-1)
	}
	for i, line := range truncated {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString("\r\033[2K")
		b.WriteString(line)
	}
	extra := p.drawnLines - len(truncated)
	for i := 0; i < extra; i++ {
		b.WriteString("\r\n\033[2K")
	}
	if extra > 0 {
		fmt.Fprintf(&b, "\033[%dA", extra)
	}
	p.drawnLines = len(truncated)
	fmt.Fprint(p.stdout(), b.String())
	p.lastFrame = truncated
	return true
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (p *operationProgress) clearDrawnLocked() string {
	var b strings.Builder
	if p.drawnLines > 1 {
		fmt.Fprintf(&b, "\033[%dA", p.drawnLines-1)
	}
	for i := 0; i < p.drawnLines; i++ {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString("\r\033[2K")
	}
	if p.drawnLines > 1 {
		fmt.Fprintf(&b, "\033[%dA", p.drawnLines-1)
	}
	p.drawnLines = 0
	p.lastFrame = nil
	return b.String()
}

func (p *operationProgress) setResolving(detail string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phase = "resolving"
	p.resolveDetail = detail
	// No immediate draw: OnResolveStep fires per dependency, so this is a
	// high-frequency detail update coalesced by the ticker (PERF-12), not
	// a once-per-operation phase transition like startPreparing/
	// startInstalling below.
}

func (p *operationProgress) addLog(lines ...string) {
	if p == nil || len(lines) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, line := range lines {
		if line != "" {
			p.log = append(p.log, line)
		}
	}
}

func (p *operationProgress) startPreparing(items []app.DownloadProgressItem) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused {
		p.paused = false
		fmt.Fprint(p.stdout(), "\033[?25l")
	}
	p.phase = "preparing"
	p.downloadStart = time.Now()
	p.downloadLogged = false
	p.downloads = make(map[string]*downloadEntryState, len(items))
	p.downloadOrder = make([]string, 0, len(items))
	for _, item := range items {
		p.downloads[item.Name] = &downloadEntryState{name: item.Name, total: item.Total}
		p.downloadOrder = append(p.downloadOrder, item.Name)
	}
	if !p.paused && !p.closed {
		p.drawLocked()
	}
}

func (p *operationProgress) updateDownload(name string, done, total int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.downloads[name]
	if !ok {
		entry = &downloadEntryState{name: name}
		p.downloads[name] = entry
		p.downloadOrder = append(p.downloadOrder, name)
	}
	// PERF-12: per-32KiB callbacks only mutate state (rendering is
	// ticker-driven and coalesced in drawLinesLocked); an unchanged
	// update is a no-op. The latest done/total always win otherwise.
	if entry.done == done && (total <= 0 || entry.total == total) {
		return
	}
	entry.done = done
	if total > 0 {
		entry.total = total
	}
}

func (p *operationProgress) startInstalling(verb string, total int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused {
		p.paused = false
		fmt.Fprint(p.stdout(), "\033[?25l")
	}
	if p.phase == "preparing" && !p.downloadLogged && len(p.downloadOrder) > 0 {
		p.log = append(p.log, formatSummaryLine("Prepared", len(p.downloadOrder), time.Since(p.downloadStart)))
		p.downloadLogged = true
	}
	p.phase = "installing"
	p.installVerb = verb
	p.installDone = 0
	p.installTotal = total
	if !p.paused && !p.closed {
		p.drawLocked()
	}
}

func (p *operationProgress) updateInstall(done, total int) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.installDone = done
	if total > 0 {
		p.installTotal = total
	}
}

func (p *operationProgress) pause() {
	if p == nil || p.quiet {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused || p.closed {
		return
	}
	p.paused = true
	var b strings.Builder
	b.WriteString(p.clearDrawnLocked())
	for _, line := range p.log {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteString("\033[?25h")
	fmt.Fprint(p.stdout(), b.String())
	p.log = nil
}

func (p *operationProgress) finish() {
	p.closeWithLines()
}

func (p *operationProgress) abort() {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() {
		close(p.stop)
	})
	<-p.done

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	if p.quiet {
		return
	}
	var b strings.Builder
	b.WriteString(p.clearDrawnLocked())
	b.WriteString("\n")
	b.WriteString("\033[?25h")
	fmt.Fprint(p.stdout(), b.String())
}

func (p *operationProgress) complete() {
	p.closeWithLines()
}

func (p *operationProgress) completeWithOutput(output string) {
	trimmed := strings.TrimSuffix(output, "\n")
	if trimmed == "" {
		p.closeWithLines()
		return
	}
	p.closeWithLines(strings.Split(trimmed, "\n")...)
}

func (p *operationProgress) closeWithLines(keep ...string) {
	if p == nil {
		return
	}
	p.stopOnce.Do(func() {
		close(p.stop)
	})
	<-p.done

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	if p.quiet {
		// Flags lane F3: print only the final-result keep lines, plain
		// (no clear-draw/cursor sequences, no logged narration such as
		// the title or the "Resolved/Prepared" summaries).
		for _, line := range keep {
			if line != "" {
				fmt.Fprintln(p.stdout(), line)
			}
		}
		return
	}
	if p.phase == "preparing" && !p.downloadLogged && len(p.downloadOrder) > 0 {
		p.log = append(p.log, formatSummaryLine("Prepared", len(p.downloadOrder), time.Since(p.downloadStart)))
		p.downloadLogged = true
	}
	for _, line := range keep {
		if line != "" {
			p.log = append(p.log, line)
		}
	}
	var b strings.Builder
	b.WriteString(p.clearDrawnLocked())
	for _, line := range p.log {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteString("\033[?25h")
	fmt.Fprint(p.stdout(), b.String())
}

var progressFrames = [...]string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

var snowDots = [4][2]int{
	{1, 8},
	{2, 16},
	{4, 32},
	{64, 128},
}

// snowShades is a truecolor gray ramp derived from the canonical
// installer uiGray (154,165,177) at 0.45/0.65/0.82/1.0 scale — same
// visual intent as the old 256-color 240-255 grays, canonical form.
// Flakes store an index into this ramp (brighter = higher index).
var snowShades = [4]uiColor{{69, 74, 80}, {100, 107, 115}, {126, 135, 145}, {154, 165, 177}}

type snowFlake struct {
	x     int
	y     int
	shade int
}

type snowField struct {
	columns int
	flakes  []snowFlake
	tick    int
	last    time.Time
	rng     *rand.Rand
}

func newSnowField() *snowField {
	s := &snowField{
		columns: snowWidth * 2,
		rng:     rand.New(rand.NewSource(time.Now().UnixNano())),
	}
	for i := 0; i < 4; i++ {
		s.step()
	}
	s.last = time.Now()
	return s
}

func (s *snowField) distance(a, b int) int {
	d1 := ((a-b)%s.columns + s.columns) % s.columns
	d2 := ((b-a)%s.columns + s.columns) % s.columns
	if d1 < d2 {
		return d1
	}
	return d2
}

func (s *snowField) step() {
	drift := 0
	if s.tick%2 == 0 {
		drift = 1
	}
	next := make([]snowFlake, 0, len(s.flakes)+1)
	recent := make([]int, 0, len(s.flakes))
	for _, f := range s.flakes {
		if f.y < 3 {
			nx := (f.x + drift) % s.columns
			ny := f.y + 1
			next = append(next, snowFlake{x: nx, y: ny, shade: f.shade})
			if ny < 2 {
				recent = append(recent, nx)
			}
		}
	}
	free := make([]int, 0, s.columns)
	for c := 0; c < s.columns; c++ {
		ok := true
		for _, rx := range recent {
			if s.distance(c, rx) <= 2 {
				ok = false
				break
			}
		}
		if ok {
			free = append(free, c)
		}
	}
	col := 0
	if len(free) > 0 {
		col = free[s.rng.Intn(len(free))]
	} else {
		col = s.rng.Intn(s.columns)
	}
	shade := s.rng.Intn(len(snowShades))
	next = append(next, snowFlake{x: col, y: 0, shade: shade})
	s.flakes = next
	s.tick++
}

func (s *snowField) render(colored bool) string {
	if time.Since(s.last) >= snowDelay {
		s.step()
		s.last = time.Now()
	}
	var cells [snowWidth]int
	shades := [snowWidth]int{0, 0, 0, 0, 0}
	for _, f := range s.flakes {
		cellIdx := f.x / 2
		if cellIdx >= 0 && cellIdx < snowWidth && f.y >= 0 && f.y < 4 {
			cells[cellIdx] |= snowDots[f.y][f.x%2]
			if f.shade > shades[cellIdx] {
				shades[cellIdx] = f.shade
			}
		}
	}
	var b strings.Builder
	for i := 0; i < snowWidth; i++ {
		ch := rune(0x2800 + cells[i])
		if colored {
			c := snowShades[shades[i]]
			fmt.Fprintf(&b, "\033[38;2;%d;%d;%dm%c", c.r, c.g, c.b, ch)
		} else {
			b.WriteRune(ch)
		}
	}
	if colored {
		b.WriteString(resetColor)
	}
	return b.String()
}
