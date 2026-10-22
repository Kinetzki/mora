package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// prompter asks the setup questions of vibe init. ttyPrompter draws
// arrow-key menus; linePrompter numbers the options, for pipes and tests.
type prompter interface {
	Intro(title string)
	Select(title string, opts []option, def int) (int, error)
	MultiSelect(title, help string, opts []option, def []bool) ([]bool, error)
	Text(title, def string, validate func(string) error) (string, error)
	Outro(text string)
}

type option struct {
	Label string
	Hint  string
}

var errCanceled = errors.New("canceled")

// newPrompter picks the arrow-key UI when both ends are a terminal that
// takes escape codes; color is false under NO_COLOR.
func newPrompter(in *os.File, out io.Writer, outIsTTY, color bool) prompter {
	if outIsTTY && term.IsTerminal(int(in.Fd())) {
		return &ttyPrompter{in: in, out: out, s: style{color}}
	}
	return &linePrompter{in: bufio.NewReader(in), out: out}
}

const (
	hideCursor = "\x1b[?25l"
	showCursor = "\x1b[?25h"
	clearDown  = "\x1b[J"
)

// ttyPrompter draws Vite-style menus: arrow keys (or j/k) move, space
// toggles, enter confirms, Ctrl+C or Esc cancels. Nothing depends on colour
// alone: the cursor row has a pointer, and a default sits after the caret.
type ttyPrompter struct {
	in  *os.File
	out io.Writer
	s   style
	// raw switches the terminal to raw mode and returns how to undo it;
	// nil uses golang.org/x/term. Tests replace it.
	raw func() (restore func(), err error)
	// pending holds bytes read but not yet turned into keys: one read can
	// carry several keys when someone types fast, holds an arrow, or pastes.
	pending []byte
}

type key int

const (
	keyOther key = iota
	keyUp
	keyDown
	keyEnter
	keySpace
	keyCancel
	keyBackspace
	keyRune
)

// readKey returns the next key, reading more input only when none is pending.
func (p *ttyPrompter) readKey() (key, rune, error) {
	if len(p.pending) == 0 {
		buf := make([]byte, 64)
		n, err := p.in.Read(buf)
		if n == 0 {
			if err == nil {
				err = io.EOF
			}
			return keyCancel, 0, err
		}
		p.pending = append(p.pending, buf[:n]...)
	}
	k, r, size := decodeKey(p.pending)
	p.pending = p.pending[size:]
	return k, r, nil
}

// decodeKey reads the first key in b and how many bytes it used.
func decodeKey(b []byte) (key, rune, int) {
	if b[0] == 0x1b {
		if len(b) == 1 {
			return keyCancel, 0, 1 // a lone Esc
		}
		if b[1] != '[' && b[1] != 'O' {
			return keyOther, 0, 2 // Alt+key
		}
		for i := 2; i < len(b); i++ { // a control sequence ends with a byte in 0x40-0x7e
			if b[i] >= 0x40 && b[i] <= 0x7e {
				switch string(b[:i+1]) {
				case "\x1b[A", "\x1bOA":
					return keyUp, 0, i + 1
				case "\x1b[B", "\x1bOB":
					return keyDown, 0, i + 1
				}
				return keyOther, 0, i + 1
			}
		}
		return keyOther, 0, len(b)
	}
	switch b[0] {
	case '\r', '\n':
		return keyEnter, 0, 1
	case ' ':
		return keySpace, 0, 1
	case 0x03:
		return keyCancel, 0, 1
	case 0x7f, 0x08:
		return keyBackspace, 0, 1
	}
	r, size := utf8.DecodeRune(b)
	if r == utf8.RuneError || r < 0x20 {
		return keyOther, 0, max(size, 1)
	}
	return keyRune, r, size
}

// interactive runs fn with the terminal in raw mode and the cursor hidden.
func (p *ttyPrompter) interactive(fn func() error) error {
	raw := p.raw
	if raw == nil {
		raw = func() (func(), error) {
			fd := int(p.in.Fd())
			old, err := term.MakeRaw(fd)
			if err != nil {
				return nil, err
			}
			return func() { term.Restore(fd, old) }, nil
		}
	}
	restore, err := raw()
	if err != nil {
		return err
	}
	fmt.Fprint(p.out, hideCursor)
	defer func() {
		fmt.Fprint(p.out, showCursor)
		restore()
	}()
	return fn()
}

// frame redraws a block of lines in place; in raw mode lines end in \r\n.
type frame struct {
	out   io.Writer
	lines int
}

func (f *frame) draw(lines []string) {
	if f.lines > 0 {
		fmt.Fprintf(f.out, "\x1b[%dA\r", f.lines)
	}
	fmt.Fprint(f.out, clearDown+strings.Join(lines, "\r\n")+"\r\n")
	f.lines = len(lines)
}

func (p *ttyPrompter) Intro(title string) {
	fmt.Fprintf(p.out, "\n%s  %s\n%s\n", p.s.dim("┌"), p.s.bold(title), p.s.dim("│"))
}

func (p *ttyPrompter) Outro(text string) {
	fmt.Fprintf(p.out, "%s  %s\n\n", p.s.dim("└"), text)
}

// done replaces an answered question with its one-line summary.
func (p *ttyPrompter) done(f *frame, title, answer string) {
	f.draw([]string{p.s.green("◇") + "  " + title, p.s.dim("│") + "  " + p.s.dim(answer), p.s.dim("│")})
}

func (p *ttyPrompter) canceled(f *frame, title string) error {
	f.draw([]string{p.s.red("■") + "  " + title, p.s.dim("│") + "  " + p.s.dim("Canceled")})
	return errCanceled
}

func (p *ttyPrompter) optionLine(o option, active bool, mark string) string {
	pointer, label := " ", p.s.dim(o.Label)
	if active {
		pointer, label = p.s.cyan("›"), p.s.cyan(o.Label)
	}
	line := p.s.dim("│") + " " + pointer + " " + mark + " " + label
	if o.Hint != "" {
		line += "  " + p.s.dim(o.Hint)
	}
	return line
}

func (p *ttyPrompter) Select(title string, opts []option, def int) (int, error) {
	cur := def
	f := &frame{out: p.out}
	err := p.interactive(func() error {
		for {
			lines := []string{p.s.cyan("◆") + "  " + title}
			for i, o := range opts {
				mark := p.s.dim("○")
				if i == cur {
					mark = p.s.green("●")
				}
				lines = append(lines, p.optionLine(o, i == cur, mark))
			}
			lines = append(lines, p.s.cyan("└"))
			f.draw(lines)
			k, r, err := p.readKey()
			switch {
			case err != nil || k == keyCancel:
				return p.canceled(f, title)
			case isUp(k, r):
				cur = (cur + len(opts) - 1) % len(opts)
			case isDown(k, r):
				cur = (cur + 1) % len(opts)
			case k == keyEnter:
				p.done(f, title, opts[cur].Label)
				return nil
			}
		}
	})
	return cur, err
}

func (p *ttyPrompter) MultiSelect(title, help string, opts []option, def []bool) ([]bool, error) {
	sel := append([]bool(nil), def...)
	cur := 0
	f := &frame{out: p.out}
	err := p.interactive(func() error {
		for {
			lines := []string{p.s.cyan("◆") + "  " + title + " " + p.s.dim("("+help+")")}
			for i, o := range opts {
				mark := p.s.dim("◻")
				if sel[i] {
					mark = p.s.green("◼")
				}
				lines = append(lines, p.optionLine(o, i == cur, mark))
			}
			lines = append(lines, p.s.cyan("└"))
			f.draw(lines)
			k, r, err := p.readKey()
			switch {
			case err != nil || k == keyCancel:
				return p.canceled(f, title)
			case isUp(k, r):
				cur = (cur + len(opts) - 1) % len(opts)
			case isDown(k, r):
				cur = (cur + 1) % len(opts)
			case k == keySpace:
				sel[cur] = !sel[cur]
			case k == keyRune && r == 'a':
				all := !allTrue(sel)
				for i := range sel {
					sel[i] = all
				}
			case k == keyEnter:
				p.done(f, title, chosenLabels(opts, sel))
				return nil
			}
		}
	})
	return sel, err
}

func (p *ttyPrompter) Text(title, def string, validate func(string) error) (string, error) {
	var value []rune
	var problem string
	f := &frame{out: p.out}
	err := p.interactive(func() error {
		for {
			field := string(value) + p.s.dim("█")
			if len(value) == 0 && def != "" {
				field = p.s.dim("█" + def) // after the caret, so it reads as a default without colour too
			}
			lines := []string{p.s.cyan("◆") + "  " + title, p.s.cyan("│") + "  " + field}
			if problem != "" {
				lines = append(lines, p.s.yellow("└  "+problem))
			} else {
				lines = append(lines, p.s.cyan("└"))
			}
			f.draw(lines)
			k, r, err := p.readKey()
			switch {
			case err != nil || k == keyCancel:
				return p.canceled(f, title)
			case k == keyBackspace && len(value) > 0:
				value = value[:len(value)-1]
			case k == keyRune || k == keySpace:
				if k == keySpace {
					r = ' '
				}
				value, problem = append(value, r), ""
			case k == keyEnter:
				answer := strings.TrimSpace(string(value))
				if answer == "" {
					answer = def
				}
				if validate != nil {
					if err := validate(answer); err != nil {
						problem = err.Error()
						continue
					}
				}
				value = []rune(answer)
				p.done(f, title, answer)
				return nil
			}
		}
	})
	return string(value), err
}

// linePrompter asks with plain numbered questions, one answer per line.
type linePrompter struct {
	in  *bufio.Reader
	out io.Writer
}

func (p *linePrompter) Intro(title string) { fmt.Fprintf(p.out, "%s\n\n", title) }

func (p *linePrompter) Outro(text string) { fmt.Fprintf(p.out, "%s\n", text) }

func (p *linePrompter) readLine() (string, error) {
	line, err := p.in.ReadString('\n')
	if err != nil && (err != io.EOF || line == "") {
		return "", errCanceled
	}
	line = strings.TrimPrefix(line, "\xef\xbb\xbf") // Windows PowerShell 5.1 pipes start with a BOM
	return strings.TrimSpace(line), nil
}

func (p *linePrompter) Select(title string, opts []option, def int) (int, error) {
	fmt.Fprintln(p.out, title)
	for i, o := range opts {
		fmt.Fprintf(p.out, "  %d) %s", i+1, o.Label)
		if o.Hint != "" {
			fmt.Fprintf(p.out, " (%s)", o.Hint)
		}
		fmt.Fprintln(p.out)
	}
	for {
		fmt.Fprintf(p.out, "Choose 1-%d [%d]: ", len(opts), def+1)
		line, err := p.readLine()
		if err != nil {
			return 0, err
		}
		if line == "" {
			return def, nil
		}
		if n, err := strconv.Atoi(line); err == nil && n >= 1 && n <= len(opts) {
			return n - 1, nil
		}
		fmt.Fprintln(p.out, "Please enter one of the numbers above.")
	}
}

func (p *linePrompter) MultiSelect(title, _ string, opts []option, def []bool) ([]bool, error) {
	fmt.Fprintln(p.out, title)
	var defaults []string
	for i, o := range opts {
		fmt.Fprintf(p.out, "  %d) %s", i+1, o.Label)
		if o.Hint != "" {
			fmt.Fprintf(p.out, " (%s)", o.Hint)
		}
		fmt.Fprintln(p.out)
		if def[i] {
			defaults = append(defaults, strconv.Itoa(i+1))
		}
	}
	for {
		fmt.Fprintf(p.out, "Numbers separated by commas, or none [%s]: ", strings.Join(defaults, ","))
		line, err := p.readLine()
		if err != nil {
			return nil, err
		}
		if line == "" {
			return append([]bool(nil), def...), nil
		}
		sel := make([]bool, len(opts))
		if strings.EqualFold(line, "none") {
			return sel, nil
		}
		ok := true
		for _, part := range strings.Split(line, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || n < 1 || n > len(opts) {
				ok = false
				break
			}
			sel[n-1] = true
		}
		if ok {
			return sel, nil
		}
		fmt.Fprintln(p.out, "Please enter numbers from the list, like 1,3.")
	}
}

func (p *linePrompter) Text(title, def string, validate func(string) error) (string, error) {
	for {
		if def != "" {
			fmt.Fprintf(p.out, "%s [%s]: ", title, def)
		} else {
			fmt.Fprintf(p.out, "%s: ", title)
		}
		line, err := p.readLine()
		if err != nil {
			return "", err
		}
		if line == "" {
			line = def
		}
		if validate != nil {
			if err := validate(line); err != nil {
				fmt.Fprintln(p.out, err.Error())
				continue
			}
		}
		return line, nil
	}
}

// Menus also move with k and j; text fields take those letters as typed.
func isUp(k key, r rune) bool   { return k == keyUp || k == keyRune && r == 'k' }
func isDown(k key, r rune) bool { return k == keyDown || k == keyRune && r == 'j' }

func allTrue(bs []bool) bool {
	for _, b := range bs {
		if !b {
			return false
		}
	}
	return true
}

func chosenLabels(opts []option, sel []bool) string {
	var names []string
	for i, o := range opts {
		if sel[i] {
			names = append(names, o.Label)
		}
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}
