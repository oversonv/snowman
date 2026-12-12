package snowman

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/oversonv/snowman/internal/domain"
	apperrors "github.com/oversonv/snowman/internal/errors"
)

const resetColor = "\033[0m"

const (
	colorProgressWhite   = "37"
	colorUsageBlue       = "38;5;75"
	colorUsageBlueBold   = "1;38;5;75"
	colorUsageWhiteBold  = "1"
	colorUsageLightGray  = "2"
	colorTrackMuted      = "30;2"
	colorResetFg         = "\033[39m"
	progressTickInterval = 40 * time.Millisecond
	spinnerFrameInterval = 80 * time.Millisecond
	snowWidth            = 5
	snowDelay            = 180 * time.Millisecond
)

var progressFrames = [...]string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

var snowDots = [4][2]int{
	{1, 8},
	{2, 16},
	{4, 32},
	{64, 128},
}

var snowShades = [4]int{240, 245, 250, 255}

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
	shade := snowShades[s.rng.Intn(len(snowShades))]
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
	shades := [snowWidth]int{snowShades[0], snowShades[0], snowShades[0], snowShades[0], snowShades[0]}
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
			fmt.Fprintf(&b, "\033[38;5;%dm%c", shades[i], ch)
		} else {
			b.WriteRune(ch)
		}
	}
	if colored {
		b.WriteString(resetColor)
	}
	return b.String()
}

func terminalColumns() int {
	if cols, _, ok := queryTerminalSize(os.Stdout); ok && cols > 0 {
		return cols
	}
	if raw := strings.TrimSpace(os.Getenv("COLUMNS")); raw != "" {
		if cols, err := strconv.Atoi(raw); err == nil && cols > 0 {
			return cols
		}
	}
	return 80
}

func terminalLines() int {
	if _, lines, ok := queryTerminalSize(os.Stdout); ok && lines > 0 {
		return lines
	}
	if raw := strings.TrimSpace(os.Getenv("LINES")); raw != "" {
		if lines, err := strconv.Atoi(raw); err == nil && lines > 0 {
			return lines
		}
	}
	return 24
}

func uvColorsEnabled() bool {
	return terminalColorsEnabled(os.Stdout)
}

func terminalColorsEnabled(file *os.File) bool {
	if file == nil || os.Getenv("NO_COLOR") != "" {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func uvText(value string) string   { return value }
func uvAccent(value string) string { return styleUsage(value, colorUsageBlue, uvColorsEnabled()) }
func uvBold(value string) string   { return styleUsage(value, colorUsageWhiteBold, uvColorsEnabled()) }

func uvDim(value string) string {
	return styleUsage(value, colorUsageLightGray, uvColorsEnabled())
}

func uvPackageRef(name, version string) string {
	return fmt.Sprintf("%s%s", uvBold(name), uvDim("=="+version))
}

func uvPackageChange(action string, pkg InstalledPackage) string {
	marker, color := "+", colorUsageBlue
	switch action {
	case "Update", "Reinstall":
		marker, color = "~", "38;5;114"
	case "Downgrade":
		marker, color = "~", "33"
	case "Remove":
		marker, color = "-", "38;5;203"
	}
	if uvColorsEnabled() {
		return fmt.Sprintf(" \033[%sm%s%s %s", color, marker, colorResetFg, uvPackageRef(pkg.Name, pkg.Version))
	}
	return fmt.Sprintf(" %s %s==%s", marker, pkg.Name, pkg.Version)
}

func formatOperationDuration(duration time.Duration) string {
	if duration < time.Second {
		return fmt.Sprintf("%dms", duration.Round(time.Millisecond).Milliseconds())
	}
	return fmt.Sprintf("%.2fs", duration.Seconds())
}

func packageCountLabel(count int) string {
	if count == 1 {
		return "1 package"
	}
	return fmt.Sprintf("%d packages", count)
}

func formatSummaryLine(verb string, count int, duration time.Duration) string {
	spent := formatOperationDuration(duration)
	label := packageCountLabel(count)
	if uvColorsEnabled() {
		return fmt.Sprintf("\033[2m%s \033[1m%s\033[0m \033[2min %s\033[0m\033[0m", verb, label, spent)
	}
	return fmt.Sprintf("%s %s in %s", verb, label, spent)
}

func uvErrorLabel(value string) string {
	if uvColorsEnabled() {
		return "\033[38;5;203m" + value + resetColor
	}
	return value
}

func uvStatusLabel(value string) string {
	if uvColorsEnabled() {
		return "\033[38;5;114m" + value + resetColor
	}
	return value
}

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
	snow        *snowField
	log         []string
	live        []string
	paused      bool
	closed      bool

	phase          string
	resolveDetail  string
	downloads      map[string]*downloadEntryState
	downloadOrder  []string
	downloadStart  time.Time
	downloadLogged bool
	installVerb    string
	installDone    int
	installTotal   int

	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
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

// progressLineWidth returns the terminal width available for a single-line
// progress display. Keeping the live display to one physical row avoids
// cursor-up redraws, which are unreliable in some Android terminal setups.
func progressLineWidth() int {
	width := terminalColumns()
	if width <= 1 {
		return 1
	}
	return width - 1
}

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
		width := terminalColumns()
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
	paddedName := fmt.Sprintf("%-*s", labelWidth, name)
	if colored {
		return fmt.Sprintf("\033[2m%s\033[0m \033[%sm%s\033[%sm%s\033[0m %s",
			paddedName, colorUsageBlue, strings.Repeat("-", filled), colorTrackMuted, strings.Repeat("-", empty), tail)
	}
	return fmt.Sprintf("%s [%s%s] %s", paddedName, strings.Repeat("#", filled), strings.Repeat("-", empty), tail)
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
			spin, verb, colorUsageBlue, strings.Repeat("━", filled), colorTrackMuted, strings.Repeat("─", empty), count, total)
	}
	return fmt.Sprintf("%s %s [%s%s] %d/%d", spin, verb, strings.Repeat("#", filled), strings.Repeat("-", empty), count, total)
}

func progressFrameOutput(line string) string {
	return "\r\033[2K" + line
}

func (p *operationProgress) drawLocked() {
	live := strings.Join(p.buildLiveLinesLocked(), " | ")
	line := fmt.Sprintf("%s %s", p.snow.render(p.colored), live)
	line = truncateProgressLine(line, progressLineWidth())
	// A single carriage-returned row is much more portable than repainting a
	// multi-line screen with CSI cursor-up sequences (notably in Termux).
	fmt.Fprint(os.Stdout, progressFrameOutput(line))
}

func (p *operationProgress) setResolving(detail string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phase = "resolving"
	p.resolveDetail = detail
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

func (p *operationProgress) startPreparing(items []DownloadProgressItem) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused {
		p.paused = false
		fmt.Fprint(os.Stdout, "\033[?25l")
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
		fmt.Fprint(os.Stdout, "\033[?25l")
	}
	if p.phase == "preparing" && !p.downloadLogged && len(p.downloadOrder) > 0 {
		p.log = append(p.log, formatSummaryLine("Prepared", len(p.downloadOrder), time.Since(p.downloadStart)))
		p.downloadLogged = true
	}
	p.phase = "installing"
	p.installVerb = verb
	p.installDone = 0
	p.installTotal = total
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

func (p *operationProgress) flushPreparedLog() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.phase == "preparing" && !p.downloadLogged && len(p.downloadOrder) > 0 {
		p.log = append(p.log, formatSummaryLine("Prepared", len(p.downloadOrder), time.Since(p.downloadStart)))
		p.downloadLogged = true
	}
}

func (p *operationProgress) pause() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.paused || p.closed {
		return
	}
	p.paused = true
	var b strings.Builder
	b.WriteString("\r\033[2K")
	for _, line := range p.log {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteString("\033[?25h")
	fmt.Fprint(os.Stdout, b.String())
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
	var b strings.Builder
	b.WriteString("\r\033[2K\n")
	b.WriteString("\033[?25h")
	fmt.Fprint(os.Stdout, b.String())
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
	b.WriteString("\r\033[2K")
	for _, line := range p.log {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteString("\033[?25h")
	fmt.Fprint(os.Stdout, b.String())
}

type PackageTransactionItem = domain.PackageTransactionItem

func renderResolved(count int, elapsed time.Duration) {
	renderResolvedTo(os.Stdout, count, elapsed)
}

func renderResolvedTo(writer io.Writer, count int, elapsed time.Duration) {
	if count == 0 {
		fmt.Fprintln(writer, uvDim("No packages to resolve."))
		return
	}
	fmt.Fprintln(writer, formatSummaryLine("Resolved", count, elapsed))
}

func renderPackageChanges(packages []PackageTransactionItem, elapsed time.Duration) {
	renderPackageChangesTo(os.Stdout, packages, elapsed)
}

func renderDryRunChangesTo(writer io.Writer, packages []PackageTransactionItem) {
	if len(packages) == 0 {
		return
	}
	ordered := append([]PackageTransactionItem(nil), packages...)
	sort.Slice(ordered, func(i, j int) bool {
		return strings.ToLower(ordered[i].Package.Name) < strings.ToLower(ordered[j].Package.Name)
	})
	fmt.Fprintf(writer, "%s %s:\n", uvDim("Would apply changes to"), uvBold(packageCountLabel(len(ordered))))
	for _, item := range ordered {
		fmt.Fprintln(writer, uvPackageChange(item.Action, item.Package))
		renderMaintainerScriptWarningTo(writer, item)
	}
	if dl := totalDownloadSize(ordered); dl > 0 {
		fmt.Fprintf(writer, "%s %s\n", uvDim("Download size:"), uvBold(formatHumanBytes(dl)))
	}
}

func renderPackageChangesTo(writer io.Writer, packages []PackageTransactionItem, elapsed time.Duration) {
	if len(packages) == 0 {
		return
	}
	ordered := append([]PackageTransactionItem(nil), packages...)
	sort.Slice(ordered, func(i, j int) bool {
		return strings.ToLower(ordered[i].Package.Name) < strings.ToLower(ordered[j].Package.Name)
	})
	verb := map[string]string{
		"Install":   "Installed",
		"Update":    "Updated",
		"Downgrade": "Downgraded",
		"Reinstall": "Reinstalled",
		"Remove":    "Uninstalled",
	}[ordered[0].Action]
	if verb == "" {
		verb = "Installed"
	}
	for _, item := range ordered[1:] {
		if item.Action != ordered[0].Action {
			verb = "Applied changes to"
			break
		}
	}
	fmt.Fprintln(writer, formatSummaryLine(verb, len(ordered), elapsed))
	for _, item := range ordered {
		fmt.Fprintln(writer, uvPackageChange(item.Action, item.Package))
		renderMaintainerScriptWarningTo(writer, item)
	}
}

func renderMaintainerScriptWarningTo(writer io.Writer, item PackageTransactionItem) {
	if len(item.Package.MaintainerScripts) == 0 || item.Action == "Remove" {
		return
	}
	fmt.Fprintf(writer, "%s %s: skipped Debian maintainer scripts (%s); Snowman does not execute package-provided scripts.\n",
		uvAccent("Warning:"), uvPackageRef(item.Package.Name, item.Package.Version),
		strings.Join(item.Package.MaintainerScripts, ", "))
}

func renderInstallNoop(plan packageInstallPlan) {
	renderInstallNoopTo(os.Stdout, plan)
}

func renderInstallNoopTo(writer io.Writer, plan packageInstallPlan) {
	if len(plan.Roots) > 1 {
		for _, root := range plan.Roots {
			switch {
			case root.HadPrevious && root.Root.Dir == root.Previous.Dir && !root.ExplicitlyAdded:
				fmt.Fprintf(writer, "%s %s\n", uvAccent("Already up to date:"), uvPackageRef(root.Root.Name, root.Root.Version))
			case root.HadPrevious && root.Root.Dir == root.Previous.Dir:
				fmt.Fprintf(writer, "%s %s to the profile; package files were already available.\n", uvAccent("Added"), uvPackageRef(root.Root.Name, root.Root.Version))
			default:
				fmt.Fprintf(writer, "%s %s; no download was needed.\n", uvDim("Using stored files for"), uvPackageRef(root.Root.Name, root.Root.Version))
			}
		}
		return
	}
	if plan.HadPrevious && plan.Root.Dir == plan.Previous.Dir && !plan.ExplicitlyAdded {
		fmt.Fprintf(writer, "%s %s\n", uvAccent("Already up to date:"), uvPackageRef(plan.Root.Name, plan.Root.Version))
		return
	}
	if plan.HadPrevious && plan.Root.Dir == plan.Previous.Dir {
		fmt.Fprintf(writer, "%s %s to the profile; package files were already available.\n", uvAccent("Added"), uvPackageRef(plan.Root.Name, plan.Root.Version))
		return
	}
	fmt.Fprintf(writer, "%s %s; no download was needed.\n", uvDim("Using stored files for"), uvPackageRef(plan.Root.Name, plan.Root.Version))
}

func renderUpdateResult(plan packageUpdatePlan, elapsed time.Duration) {
	renderUpdateResultTo(os.Stdout, plan, elapsed)
}

func renderUpdateResultTo(writer io.Writer, plan packageUpdatePlan, elapsed time.Duration) {
	if len(plan.Changes) == 0 {
		if plan.ResolvedCount == 0 {
			fmt.Fprintln(writer, uvDim("No packages to update."))
			return
		}
		fmt.Fprintln(writer, uvDim("No updates available."))
		return
	}
	renderPackageChangesTo(writer, plan.Changes, elapsed)
}

func renderEnvironmentUpdateResult(plan envUpdatePlan, elapsed time.Duration) {
	renderEnvironmentUpdateResultTo(os.Stdout, plan, elapsed)
}

func renderEnvironmentUpdateResultTo(writer io.Writer, plan envUpdatePlan, elapsed time.Duration) {
	profileLabel := "current profile"
	if plan.Profile != "" {
		profileLabel = "profile " + plan.Profile
	}
	if plan.TargetCount == 0 {
		fmt.Fprintf(writer, "%s %s in %s.\n", uvDim("No enabled packages from channel"), uvBold(plan.Channel), uvText(profileLabel))
	} else if len(plan.Changes) > 0 {
		renderPackageChangesTo(writer, plan.Changes, elapsed)
	} else if len(plan.Frozen) > 0 || len(plan.Unavailable) > 0 {
		fmt.Fprintln(writer, uvDim("No package updates were applied."))
	} else {
		fmt.Fprintf(writer, "%s\n", uvDim("No updates available in "+profileLabel+"."))
	}
	for _, pkg := range plan.Frozen {
		fmt.Fprintf(writer, "%s %s\n", uvDim("Skipped frozen:"), uvPackageRef(pkg.Name, pkg.Version))
	}
	for _, pkg := range plan.Unavailable {
		fmt.Fprintf(writer, "%s %s\n", uvDim("Unavailable in channel:"), uvPackageRef(pkg.Name, pkg.Version))
	}
}

func renderSimpleSuccess(action, name, version string) {
	item := name
	if version != "" {
		item = uvPackageRef(name, version)
	}
	fmt.Printf("%s %s\n", uvAccent(action), item)
}

func renderActionSuccess(action, subject, detail string) {
	if detail == "" {
		fmt.Printf("%s %s\n", uvAccent(action), uvBold(subject))
		return
	}
	fmt.Printf("%s %s %s\n", uvAccent(action), uvBold(subject), uvDim(detail))
}

func renderPackageListing(lines []string) {
	for _, line := range lines {
		parts := strings.SplitN(line, "#", 2)
		if len(parts) != 2 {
			fmt.Println(uvText(line))
			continue
		}
		name := parts[0]
		rest := strings.Fields(parts[1])
		if len(rest) == 0 {
			fmt.Println(uvPackageRef(name, parts[1]))
			continue
		}
		fmt.Printf("%s", uvPackageRef(name, rest[0]))
		if len(rest) > 1 {
			fmt.Printf(" %s", uvDim(strings.Join(rest[1:], " ")))
		}
		fmt.Println()
	}
}

func renderChannelFetch(entry Channel, status ChannelStatus) {
	finalURL := status.FinalURL
	if finalURL == "" {
		finalURL = entry.URL
	}
	fmt.Printf("%s %s\n", uvDim("Channel"), uvBold(entry.Name))
	fmt.Printf("%s %s\n", uvDim("URL"), uvText(entry.URL))
	statusCode := fmt.Sprintf("%d", status.Status)
	if status.Status >= 200 && status.Status < 400 {
		statusCode = uvStatusLabel(statusCode)
	} else {
		statusCode = uvErrorLabel(statusCode)
	}
	fmt.Printf("%s %s %s\n", uvDim("Status"), statusCode, uvText(status.Reason))
	fmt.Printf("%s %s\n", uvDim("Type"), uvText(status.ContentType))
	fmt.Printf("%s %s\n", uvDim("Packages"), uvBold(fmt.Sprintf("%d", status.PackageCount)))
	fmt.Printf("%s %s\n", uvDim("Fetched in"), uvText(formatOperationDuration(time.Duration(status.ElapsedMS)*time.Millisecond)))
	if finalURL != entry.URL {
		fmt.Printf("%s %s\n", uvDim("Final URL"), uvText(finalURL))
	}
}

func reportWarning(message string) {
	if terminalColorsEnabled(os.Stderr) {
		fmt.Fprintf(os.Stderr, "\033[33mwarning\033[0m: %s\n", message)
		return
	}
	fmt.Fprintf(os.Stderr, "warning: %s\n", message)
}

func reportError(err error) int {
	if err == nil {
		return 0
	}
	logDebugError(currentCLIDebugLogger(), err)
	if errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, uvDim("Interrupted."))
		return 130
	}
	appErr, ok := apperrors.As(err)
	if !ok {
		appErr = &apperrors.AppError{Code: "internal_error"}
	}
	if terminalColorsEnabled(os.Stderr) {
		fmt.Fprintf(os.Stderr, "\033[38;5;203merror\033[0m: %s\n", appErr.UserMessage())
	} else {
		fmt.Fprintf(os.Stderr, "error: %s\n", appErr.UserMessage())
	}
	if apperrors.IsUsageCode(appErr.Code) {
		hint := "hint: run 'snowman help' for usage"
		switch appErr.Code {
		case "invalid_env_install_format":
			hint = "hint: expected format: repo#package#version"
		case "invalid_env_update_format":
			hint = "hint: expected format: repo#package#latest"
		case "invalid_env_remove_format":
			hint = "hint: expected format: package#version or package#latest"
		case "invalid_package_spec":
			hint = "hint: expected format: package#version"
		}
		if terminalColorsEnabled(os.Stderr) {
			fmt.Fprintf(os.Stderr, "\033[%sm%s%s\n", colorUsageLightGray, hint, resetColor)
		} else {
			fmt.Fprintln(os.Stderr, hint)
		}
		return 2
	}
	return 1
}

type usageEntry struct {
	name string
	args string
	desc string
}

func styleUsage(value, color string, colored bool) string {
	if !colored || value == "" {
		return value
	}
	return "\033[" + color + "m" + value + resetColor
}

func formatUsageLine(name, args, desc string, padWidth int, colored bool) string {
	var b strings.Builder
	b.WriteString("  ")
	b.WriteString(styleUsage(name, colorUsageWhiteBold, colored))
	plainLen := len(name)
	if args != "" {
		b.WriteByte(' ')
		b.WriteString(styleUsage(args, colorUsageBlue, colored))
		plainLen += 1 + len(args)
	}
	if desc != "" {
		gap := 2
		if padWidth > plainLen {
			gap = padWidth - plainLen
		}
		b.WriteString(strings.Repeat(" ", gap))
		b.WriteString(styleUsage(desc, colorUsageLightGray, colored))
	}
	b.WriteByte('\n')
	return b.String()
}

func formatUsage(colored bool) string {
	var b strings.Builder
	b.WriteString(styleUsage("Usage:", colorUsageBlueBold, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("snowman", colorUsageWhiteBold, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("[-h] [-n] [-y] [--refresh] [--json] [--version] [--debug] [--profile NAME]", colorUsageLightGray, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("<command> [argument]", colorUsageBlue, colored))
	b.WriteString("\n\n")

	commands := []usageEntry{
		{name: "help"}, {name: "version"}, {name: "doctor"}, {name: "clean"},
		{name: "completion", args: "<bash|zsh|fish>"},
	}
	for _, definition := range cliCommandDefinitions {
		commands = append(commands, usageEntry{name: definition.Name, args: definition.Args})
	}
	b.WriteString(styleUsage("Commands:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range commands {
		b.WriteString(formatUsageLine(entry.name, entry.args, "", 0, colored))
	}
	b.WriteByte('\n')

	aliases := cliAliasUsageEntries()
	b.WriteString(styleUsage("Aliases:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range aliases {
		b.WriteString(formatUsageLine(entry.name, entry.args, entry.desc, 34, colored))
	}
	b.WriteByte('\n')

	b.WriteString(styleUsage("Options:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	b.WriteString(formatUsageLine("--profile", "NAME", "target an environment profile (supported env commands)", 16, colored))
	b.WriteByte('\n')
	flags := []usageEntry{
		{name: "-h, --help", desc: "show this message and exit"},
		{name: "-n, --dry-run", desc: "preview supported package changes without writing state"},
		{name: "-y, --yes", desc: "skip supported interactive confirmation prompts"},
		{name: "--refresh", desc: "bypass cached repository indexes for supported queries"},
		{name: "--keyring path", desc: "scope a keyring to a channel (channel install)"},
		{name: "--name name", desc: "set custom channel name (channel install)"},
		{name: "--installed", desc: "filter search results to installed packages"},
		{name: "--json", desc: "emit JSON for supported queries"},
		{name: "--version", desc: "show version and exit"},
		{name: "--debug", desc: "write diagnostic details to ~/snow/logs/debug.log"},
	}
	b.WriteString(styleUsage("Flags:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, entry := range flags {
		b.WriteString(formatUsageLine(entry.name, entry.args, entry.desc, 16, colored))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func renderUsage(file *os.File) {
	fmt.Fprintln(file, formatUsage(terminalColorsEnabled(file)))
}

func formatGroupUsage(topic string, colored bool) string {
	group := strings.ToLower(strings.TrimSpace(topic))
	if _, ok := topLevelEnvShortcuts[group]; ok {
		group = "env"
	}
	if group == "doctor" || group == "clean" {
		group = "system"
	}
	if group != "env" && group != "channel" && group != "profiles" && group != "store" && group != "system" {
		return formatUsage(colored)
	}
	var b strings.Builder
	b.WriteString(styleUsage("Usage:", colorUsageBlueBold, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage("snowman", colorUsageWhiteBold, colored))
	b.WriteByte(' ')
	b.WriteString(styleUsage(group+" <action> [argument]", colorUsageBlue, colored))
	b.WriteString("\n\n")
	b.WriteString(styleUsage("Commands:", colorUsageBlueBold, colored))
	b.WriteByte('\n')
	for _, definition := range cliGroupDefinitions(group) {
		b.WriteString(formatUsageLine(definition.Name, definition.Args, "", 0, colored))
	}
	if group == "system" {
		b.WriteString(formatUsageLine("doctor", "", "alias for system doctor", 0, colored))
		b.WriteString(formatUsageLine("clean", "", "alias for system clean", 0, colored))
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func formatHumanBytes(size int64) string {
	const (
		kib = 1024
		mib = 1024 * kib
	)
	switch {
	case size >= mib:
		return fmt.Sprintf("%.2f MiB", float64(size)/float64(mib))
	case size >= kib:
		return fmt.Sprintf("%.2f KiB", float64(size)/float64(kib))
	default:
		return fmt.Sprintf("%d B", size)
	}
}

func renderSearchResults(results []SearchResult) {
	colored := uvColorsEnabled()
	if len(results) == 0 {
		fmt.Println(styleUsage("No matching packages found.", colorUsageLightGray, colored))
		return
	}
	for _, item := range results {
		header := fmt.Sprintf("%s#%s",
			styleUsage(item.Channel, colorUsageBlue, colored),
			uvPackageRef(item.Name, item.Version),
		)
		if item.Installed {
			header += " " + styleUsage("[installed]", colorUsageBlueBold, colored)
		}
		fmt.Println(header)
		if item.Description != "" {
			fmt.Printf("  %s\n", styleUsage(item.Description, colorUsageLightGray, colored))
		}
	}
}

func renderPackageInfo(info PackageInfo) {
	colored := uvColorsEnabled()
	printField := func(label, value string) {
		if value == "" {
			return
		}
		fmt.Printf("%s %s\n", styleUsage(fmt.Sprintf("%-14s", label+":"), colorUsageBlueBold, colored), styleUsage(value, colorUsageWhiteBold, colored))
	}
	printField("Package", info.Name)
	printField("Version", info.Version)
	printField("Channel", info.Channel)
	printField("Architecture", info.Architecture)
	if info.Size > 0 {
		printField("Size", formatHumanBytes(info.Size))
	}
	if info.InstalledVersion != "" {
		printField("Status", "installed ("+info.InstalledVersion+")")
	} else {
		printField("Status", "available")
	}
	printField("Depends", info.Dependencies)
	if len(info.HostDependencies) > 0 {
		printField("Host deps", strings.Join(info.HostDependencies, ", "))
	}
	printField("Provides", info.Provides)
	if len(info.AvailableVersions) > 0 {
		printField("Versions", strings.Join(info.AvailableVersions, ", "))
	}
	if info.Description != "" {
		fmt.Printf("%s\n", styleUsage("Description:", colorUsageBlueBold, colored))
		for _, line := range strings.Split(info.Description, "\n") {
			fmt.Printf("  %s\n", styleUsage(strings.TrimSpace(line), colorUsageLightGray, colored))
		}
	}
}

func isInteractiveFile(file *os.File) bool {
	if file == nil {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func confirmStoreGC(report storeGCReport, opts ExecutionOptions) error {
	if opts.DryRun || opts.Yes || report.RemovedItems == 0 || !isInteractiveFile(os.Stdin) || !isInteractiveFile(os.Stdout) {
		return nil
	}
	fmt.Printf("%s %d items (%s)\n", uvDim("Would clean"), report.RemovedItems, uvBold(formatHumanBytes(report.ReclaimedBytes)))
	fmt.Printf("%s ", uvAccent("Proceed? [Y/n]"))
	reader := bufio.NewReader(os.Stdin)
	line, _ := reader.ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	if answer != "" && answer != "y" && answer != "yes" {
		return appError("operation_cancelled", "aborted by user")
	}
	return nil
}

func renderJSONOutput(value any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return appError("io_error", err.Error())
	}
	return nil
}

func renderPackageFilesReport(report PackageFilesReport) {
	colored := uvColorsEnabled()
	fmt.Printf("%s (%s)\n",
		uvPackageRef(report.Name, report.Version),
		styleUsage(report.StoreDir, colorUsageLightGray, colored),
	)
	for _, f := range report.Files {
		fmt.Printf("  %s\n", styleUsage(f, colorUsageLightGray, colored))
	}
}

func renderPackageOwnerMatches(matches []PackageOwnerMatch) {
	colored := uvColorsEnabled()
	for _, m := range matches {
		fmt.Printf("%s is owned by %s (profile: %s)\n",
			styleUsage(m.Query, colorUsageWhiteBold, colored),
			uvPackageRef(m.Package, m.Version),
			styleUsage(m.Profile, colorUsageLightGray, colored),
		)
		fmt.Printf("  %s\n", styleUsage(m.MatchedFile, colorUsageLightGray, colored))
		if m.Launcher != "" {
			fmt.Printf("  launcher: %s\n", styleUsage(m.Launcher, colorUsageLightGray, colored))
		}
		if m.ProfileLauncher != "" {
			fmt.Printf("  profile launcher: %s\n", styleUsage(m.ProfileLauncher, colorUsageLightGray, colored))
		}
	}
}

func renderPackageWhyReport(report PackageWhyReport) {
	colored := uvColorsEnabled()
	fmt.Printf("%s (profile: %s)\n",
		uvPackageRef(report.Name, report.Version),
		styleUsage(report.ProfileName, colorUsageLightGray, colored),
	)
	if report.Explicit {
		fmt.Printf("  %s\n", styleUsage("explicitly requested in profile", colorUsageBlue, colored))
	}
	if len(report.DeclaredBy) > 0 {
		formatted := make([]string, 0, len(report.DeclaredBy))
		for _, dep := range report.DeclaredBy {
			if n, v, ok := strings.Cut(dep, "#"); ok {
				formatted = append(formatted, uvPackageRef(n, v))
			} else {
				formatted = append(formatted, dep)
			}
		}
		fmt.Printf("  %s %s\n", styleUsage("declares dependency on:", colorUsageBlueBold, colored), strings.Join(formatted, ", "))
	} else if !report.Explicit {
		fmt.Printf("  %s\n", styleUsage("no installed packages declare a dependency on it", colorUsageLightGray, colored))
	}
	if len(report.DependsOn) > 0 {
		fmt.Printf("  %s %s\n", styleUsage("depends on:", colorUsageBlueBold, colored), strings.Join(report.DependsOn, ", "))
	}
}

func renderProfileGenerations(paths AppPaths, name string) error {
	generations, current, err := listProfileGenerations(paths, name)
	if err != nil {
		return err
	}
	if len(generations) == 0 {
		fmt.Println(uvDim("No generations."))
		return nil
	}
	for index, generation := range generations {
		marker := ""
		if generation.ID == current {
			marker = " (current)"
		}
		rootLabel := "roots"
		if len(generation.Enabled) == 1 {
			rootLabel = "root"
		}
		fmt.Printf("%s  %s  %s  %s %s%s\n", uvAccent(fmt.Sprintf("%3d", index+1)), uvBold(generation.ID), uvDim(generation.CreatedAt.UTC().Format("2006-01-02 15:04:05 MST")), uvBold(fmt.Sprintf("%d", len(generation.Enabled))), uvDim(rootLabel), uvAccent(marker))
	}
	return nil
}

func renderProfiles(paths AppPaths, readOnly ...bool) error {
	inspectOnly := len(readOnly) > 0 && readOnly[0]
	profiles, defaultProfile, currentProfile, err := listProfilesWithOptions(paths, inspectOnly)
	if err != nil {
		return err
	}
	if len(profiles) == 0 {
		fmt.Println(uvDim("No profiles."))
		return nil
	}
	for _, filename := range profiles {
		name := strings.TrimSuffix(filename, ".toml")
		markers := []string{}
		if filename == currentProfile {
			markers = append(markers, "active")
		}
		if filename == defaultProfile {
			markers = append(markers, "default")
		}
		if len(markers) > 0 {
			fmt.Printf("%s %s\n", uvBold(name), uvAccent("("+strings.Join(markers, ", ")+")"))
		} else {
			fmt.Println(uvBold(name))
		}
	}
	return nil
}

func renderDoctorReport(report doctorReport) int {
	colored := uvColorsEnabled()
	okTag := styleUsage("[ok]  ", colorUsageBlueBold, colored)
	warnTag := styleUsage("[warn]", "33", colored)
	failTag := styleUsage("[fail]", "38;5;203", colored)
	for _, item := range report.Items {
		tag := okTag
		switch item.Status {
		case doctorWarn:
			tag = warnTag
		case doctorFail:
			tag = failTag
		}
		if item.Detail != "" {
			fmt.Printf("%s %s (%s)\n", tag, uvText(item.Label), styleUsage(item.Detail, colorUsageLightGray, colored))
		} else {
			fmt.Printf("%s %s\n", tag, uvText(item.Label))
		}
	}
	if report.Failures > 0 {
		return 1
	}
	return 0
}

func renderStoreGCReport(report storeGCReport) {
	colored := uvColorsEnabled()
	prefix := "Cleaned"
	if report.DryRun {
		prefix = "Would clean"
	}
	fmt.Printf("%s %d items (%s)\n",
		styleUsage(prefix, colorUsageBlueBold, colored),
		report.RemovedItems,
		styleUsage(formatHumanBytes(report.ReclaimedBytes), colorUsageWhiteBold, colored),
	)
}
