package cli

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"mora/internal/api"
)

// style colours text for a person at a terminal. When it is off (output
// piped or redirected, NO_COLOR set, TERM=dumb) text passes through
// unchanged, so --json, logs and scripts see plain text.
type style struct{ on bool }

const (
	ansiReset   = "\x1b[0m"
	ansiBold    = "\x1b[1m"
	ansiDim     = "\x1b[2m"
	ansiCyan    = "\x1b[36m"
	ansiGreen   = "\x1b[32m"
	ansiYellow  = "\x1b[33m"
	ansiRed     = "\x1b[31m"
	ansiMagenta = "\x1b[35m"
)

func (s style) paint(code, text string) string {
	if !s.on || text == "" {
		return text
	}
	return code + text + ansiReset
}

func (s style) bold(t string) string    { return s.paint(ansiBold, t) }
func (s style) dim(t string) string     { return s.paint(ansiDim, t) }
func (s style) red(t string) string     { return s.paint(ansiRed, t) }
func (s style) green(t string) string   { return s.paint(ansiGreen, t) }
func (s style) yellow(t string) string  { return s.paint(ansiYellow, t) }
func (s style) cyan(t string) string    { return s.paint(ansiCyan, t) }
func (s style) magenta(t string) string { return s.paint(ansiMagenta, t) }

// out styles what goes to stdout, errs what goes to stderr: each is coloured
// only if it is a terminal.
func (env *Env) out() style  { return style{env.Color} }
func (env *Env) errs() style { return style{env.ColorErr} }

// colorAllowed honours NO_COLOR (https://no-color.org) and TERM=dumb.
func colorAllowed(getenv func(string) string) bool {
	return getenv("NO_COLOR") == "" && getenv("TERM") != "dumb"
}

// cell is one table cell: its text, and how to paint it once aligned.
type cell struct {
	text  string
	paint func(string) string
}

// printTable writes rows in columns two spaces apart. Widths come from the
// plain text, so colour codes don't throw the alignment off.
func printTable(w io.Writer, rows [][]cell) {
	var widths []int
	for _, row := range rows {
		for i, c := range row {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(c.text))
		}
	}
	for _, row := range rows {
		var b strings.Builder
		for i, c := range row {
			text := c.text
			if c.paint != nil {
				text = c.paint(text)
			}
			b.WriteString(text)
			if i < len(row)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(c.text)+2))
			}
		}
		fmt.Fprintln(w, b.String())
	}
}

// eventLine is one activity line, as mora watch and the host console show it:
// the time, then the message coloured by what happened.
func eventLine(s style, e api.Event) string {
	msg := e.Message
	switch e.Type {
	case "LOCK_ACQUIRED":
		msg = s.green(msg)
	case "LOCK_RELEASED", "FILE_AVAILABLE", "CHANGE_RECORDED":
		msg = s.cyan(msg)
	case "CONFLICT_DETECTED":
		msg = s.red(msg)
	case "OVERLAP_WARNING", "LEASE_PARKED", "FILE_WANTED":
		msg = s.yellow(msg)
	case "LEASE_EXPIRED":
		msg = s.dim(msg)
	case "GUEST_JOINED", "GUEST_LEFT":
		msg = s.bold(msg)
	}
	return s.dim(e.At.Local().Format("15:04")) + "  " + msg
}
