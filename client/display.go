package client

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"golang.org/x/sys/unix"
)

const (
	ansiReset  = "\033[0m"
	ansiDim    = "\033[2m"
	ansiGreen  = "\033[32m"
	ansiCyan   = "\033[36m"
	ansiYellow = "\033[33m"
	ansiRed    = "\033[31m"
	ansiBold   = "\033[1m"

	cursorHome   = "\033[H"
	clearScreen  = "\033[2J"
	clearLine    = "\033[K"
	clearBelow   = "\033[J"
	wrapOff      = "\033[?7l"
	wrapOn       = "\033[?7h"
	hideCursor   = "\033[?25l"
	showCursor   = "\033[?25h"
	altScreenOn  = "\033[?1049h"
	altScreenOff = "\033[?1049l"
)

var restoreTerminal func()

// Wrapping is turned off so that a line too long for the terminal is clipped
// instead of taking a second row and pushing the top of the frame off screen.
func EnterAltScreen() {
	fmt.Print(altScreenOn + clearScreen + cursorHome + hideCursor + wrapOff)

	fd := int(os.Stdin.Fd())
	oldState, err := unix.IoctlGetTermios(fd, ioctlGetTermios)
	if err != nil {
		return
	}

	saved := *oldState

	newState := *oldState
	newState.Lflag &^= unix.ECHO | unix.ICANON
	newState.Cc[unix.VMIN] = 1
	newState.Cc[unix.VTIME] = 0

	if err := unix.IoctlSetTermios(fd, ioctlSetTermios, &newState); err != nil {
		return
	}

	restoreTerminal = func() {
		unix.IoctlSetTermios(fd, ioctlSetTermios, &saved)
	}
}

func ExitAltScreen() {
	if restoreTerminal != nil {
		restoreTerminal()
	}
	fmt.Print(wrapOn + showCursor + altScreenOff)
}

func WaitForInput(quit chan<- struct{}, onClear func()) {
	buf := make([]byte, 1)
	for {
		_, err := os.Stdin.Read(buf)
		if err != nil {
			return
		}
		switch buf[0] {
		case 'q', 'Q':
			close(quit)
			return
		case 'c', 'C':
			onClear()
		}
	}
}

func colorStatus(status int) string {
	code := fmt.Sprintf("%d", status)
	switch {
	case status < 300:
		return ansiGreen + code + ansiReset
	case status < 400:
		return ansiCyan + code + ansiReset
	case status < 500:
		return ansiYellow + code + ansiReset
	default:
		return ansiRed + code + ansiReset
	}
}

type Display interface {
	Render(f Frame)
}

// Frame is everything one redraw of the terminal shows.
type Frame struct {
	TunnelURL string
	LocalURL  string
	WebUIPort int
	Status    string
	Logs      []RequestLog // oldest first
	Total     int          // every request so far, including ones no longer in Logs
	Rate      float64      // requests per second, see Client.requestRate
}

type TerminalDisplay struct{}

// IsTerminal reports whether stdout is a terminal, which TerminalDisplay and
// the keys need. In CI, under a service manager or redirected to a file it is
// not, and LineDisplay is used instead.
func IsTerminal() bool {
	_, err := unix.IoctlGetTermios(int(os.Stdout.Fd()), ioctlGetTermios)
	return err == nil
}

// LineDisplay writes a line per request and per status change, with no
// escape codes, for output that is a log rather than a screen. It is driven by
// the same redraws as TerminalDisplay and prints only what changed. A request
// is printed once finished, so its line has the final size, duration and any
// error; a WebSocket once open.
type LineDisplay struct {
	out     io.Writer
	started bool
	printed map[string]bool // of the requests still in the history
	status  string
}

func NewLineDisplay(out io.Writer) *LineDisplay {
	return &LineDisplay{out: out, printed: map[string]bool{}}
}

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// A log line is never cut to fit, so this is wider than any line gets.
const logLineWidth = 1 << 20

func (d *LineDisplay) Render(f Frame) {
	var b strings.Builder
	if !d.started {
		fmt.Fprintf(&b, "Tunnel: %s → %s (Web UI: http://localhost:%d)\n", f.TunnelURL, f.LocalURL, f.WebUIPort)
		d.started = true
	}
	printed := make(map[string]bool, len(d.printed))
	for _, rl := range f.Logs {
		if d.printed[rl.UUID] || !rl.Done && rl.Stream == (StreamInfo{}) {
			printed[rl.UUID] = d.printed[rl.UUID]
			continue
		}
		line := ansiEscape.ReplaceAllString(requestLine(rl, logLineWidth), "")
		b.WriteString(strings.TrimSpace(line) + "\n")
		printed[rl.UUID] = true
	}
	d.printed = printed
	// After the requests: those that finished before a drop come first.
	if f.Status != d.status {
		if f.Status != "" {
			b.WriteString(f.Status + "\n")
		} else {
			b.WriteString("reconnected\n")
		}
		d.status = f.Status
	}
	fmt.Fprint(d.out, b.String())
}

func (TerminalDisplay) Render(f Frame) {
	rows, cols := terminalSize()
	fmt.Print(renderFrame(f, rows, cols))
}

// terminalSize falls back to 80x24 when stdout is not a terminal.
func terminalSize() (rows, cols int) {
	ws, err := unix.IoctlGetWinsize(int(os.Stdout.Fd()), unix.TIOCGWINSZ)
	if err != nil || ws.Row == 0 || ws.Col == 0 {
		return 24, 80
	}
	return int(ws.Row), int(ws.Col)
}

// Rows left empty under the request list.
const bottomMargin = 1

// renderFrame draws f with as many of the latest requests as fit in rows. The
// result is written at once over the previous frame, each line erasing what is
// left of the old one, so the screen does not flicker as it does when cleared
// first.
func renderFrame(f Frame, rows, cols int) string {
	rows -= bottomMargin

	lines := []string{
		ansiBold + "Wormhole" + ansiReset,
		"",
		fmt.Sprintf("  Tunnel:  %s → %s", f.TunnelURL, f.LocalURL),
		fmt.Sprintf("  Web UI:  http://localhost:%d", f.WebUIPort),
		"",
		"  " + ansiDim + "Press q to quit, c to clear" + ansiReset,
		"",
	}
	if f.Status != "" {
		lines = append(lines, "  "+ansiYellow+f.Status+ansiReset, "")
	}

	title := "recent requests"
	if len(f.Logs) == 0 {
		title = "waiting for requests"
	}
	if f.Total > 0 {
		title += fmt.Sprintf(" · %d total · %s", f.Total, formatRate(f.Rate))
	}
	lines = append(lines, ansiDim+"── "+title+" ──"+ansiReset, "")

	logs := f.Logs
	if n := max(rows-len(lines), 0); len(logs) > n {
		logs = logs[len(logs)-n:]
	}
	for _, rl := range logs {
		lines = append(lines, requestLine(rl, cols))
	}
	// No newline after the last line: on the bottom row it would scroll.
	lines = lines[:min(len(lines), max(rows, 0))]

	return cursorHome + strings.Join(lines, clearLine+"\n") + clearLine + clearBelow
}

func formatRate(r float64) string {
	if r < 10 {
		return fmt.Sprintf("%.1f/s", r)
	}
	return fmt.Sprintf("%.0f/s", r)
}

// Columns before the URL: indent, time, method, status, duration with total, and
// response size with their gaps.
const requestPrefixWidth = 2 + 8 + 2 + 7 + 1 + 3 + 1 + 5 + 6 + 1 + 6 + 2

func requestLine(rl RequestLog, cols int) string {
	note, noteColor := "", ansiDim
	switch {
	case rl.Error != "":
		note, noteColor = printable(rl.Error), ansiRed
	case rl.Stream.Open:
		note, noteColor = "websocket open", ansiGreen
	case !rl.Stream.ClosedAt.IsZero():
		note = "websocket closed"
	}

	// The last column stays free: erasing to the end of a full line would take
	// its last character.
	room := cols - 1 - requestPrefixWidth
	noteWidth := 0
	if note != "" {
		noteWidth = 2 + len([]rune(note))
	}
	// A long note may take at most half the room from the URL.
	url := truncate(printable(rl.URL), max(room-noteWidth, room/2))
	note = truncate(note, room-2-len([]rune(url)))

	// Not answered yet: how long the app has taken so far.
	status, duration := colorStatus(rl.StatusCode), rl.Duration
	pending := rl.StatusCode == 0
	if pending {
		status, duration = ansiDim+"..."+ansiReset, time.Since(rl.Timestamp)
	}

	// A WebSocket has no response body, and its traffic is in the Web UI.
	size := "-"
	if rl.Stream == (StreamInfo{}) && !pending {
		size = formatBytes(rl.ResponseBodySize)
	}

	// A large response to a slow visitor, or an event stream. Below a second it
	// would only add noise to every line. The dashboard does the same.
	total := ""
	if rl.Total-rl.Duration >= time.Second {
		total = "/" + formatDuration(rl.Total)
	}

	line := fmt.Sprintf("  %s%s%s  %-7s %s %s%5s%-6s %6s%s  %s",
		ansiDim, rl.Timestamp.Format(time.TimeOnly), ansiReset,
		rl.Method, status,
		ansiDim, formatDuration(duration), total, size, ansiReset, url)
	if note != "" {
		line += "  " + noteColor + note + ansiReset
	}
	return line
}

// formatDuration fits the 5 columns the terminal gives it: an event stream can
// stay open for hours, so it gets coarser as it grows.
func formatDuration(d time.Duration) string {
	h, m, s := int(d.Hours()), int(d.Minutes())%60, int(d.Seconds())%60
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < 99950*time.Millisecond: // rounds to 100.0s from here
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < 10*time.Minute:
		return fmt.Sprintf("%dm%02ds", m, s)
	case d < time.Hour:
		return fmt.Sprintf("%dm", m)
	case d < 10*time.Hour:
		return fmt.Sprintf("%dh%02dm", h, m)
	default:
		return fmt.Sprintf("%dh", h)
	}
}

// formatBytes fits the 6 columns the terminal gives it, up to 99,999 GB.
func formatBytes(n int) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%dB", n)
	case n < 10<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	case n < 1<<20:
		return fmt.Sprintf("%dKB", n>>10)
	case n < 10<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n < 1<<30:
		return fmt.Sprintf("%dMB", n>>20)
	case int64(n) < 10<<30: // int64: the constant overflows a 32-bit int
		return fmt.Sprintf("%.1fGB", float64(n)/(1<<30))
	default:
		return fmt.Sprintf("%dGB", n>>30)
	}
}

// printable replaces what does not print, such as control characters: a
// visitor picks the URL, and could otherwise send the terminal escape sequences.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return unicode.ReplacementChar
	}, s)
}

// truncate cuts s to width columns, ending it with an ellipsis if it was cut.
// ponytail: counts runes, not display cells, so wide characters (CJK, emoji)
// run over and are clipped by the terminal; use a width table if that matters.
func truncate(s string, width int) string {
	r := []rune(s)
	if len(r) <= width {
		return s
	}
	if width <= 0 {
		return ""
	}
	return string(r[:width-1]) + "…"
}
