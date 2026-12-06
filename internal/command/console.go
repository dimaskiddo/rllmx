package command

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// Console is what a command reads its arguments from and writes its lines to. A
// test passes a recorder; the program passes the parsed command line and the
// terminal.
type Console interface {
	// Context is the process lifetime: a command that reads or writes passes it
	// on, so a stop signal ends the work.
	context.Context
	Line(text string)
	Warning(text string)
	Error(text string)
	Table(headers []string, rows [][]string)
	Option(name string) string
	OptionBool(name string) bool
	Argument(index int) string
	Args() []string
	Ask(question string) (string, error)
	Secret(question string) (string, error)
}

// CLI is the console the dispatcher hands a command.
type CLI struct {
	context.Context
	flags *pflag.FlagSet
	in    io.Reader
	out   io.Writer
}

// NewCLI builds a console over a parsed command line. in is the terminal, for
// the prompts a command may ask.
func NewCLI(ctx context.Context, flags *pflag.FlagSet, in io.Reader, out io.Writer) *CLI {
	return &CLI{Context: ctx, flags: flags, in: in, out: out}
}

func (c *CLI) Line(text string)    { fmt.Fprintln(c.out, text) }
func (c *CLI) Warning(text string) { fmt.Fprintln(c.out, "warning: "+text) }
func (c *CLI) Error(text string)   { fmt.Fprintln(c.out, "error: "+text) }

// Table writes a header and its rows, one column per field, widths fitted.
func (c *CLI) Table(headers []string, rows [][]string) {
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = len(h)
	}
	for _, row := range rows {
		for i := 0; i < len(row) && i < len(widths); i++ {
			widths[i] = max(widths[i], len(row[i]))
		}
	}
	line := func(cells []string) {
		parts := make([]string, len(widths))
		for i := range widths {
			cell := ""
			if i < len(cells) {
				cell = cells[i]
			}
			parts[i] = cell + strings.Repeat(" ", widths[i]-len(cell))
		}
		fmt.Fprintln(c.out, strings.TrimRight(strings.Join(parts, "  "), " "))
	}
	line(headers)
	for _, row := range rows {
		line(row)
	}
}

// Option returns the value of the named flag, or "" when it was not given.
func (c *CLI) Option(name string) string {
	v, _ := c.flags.GetString(name)
	return v
}

// OptionBool reports whether the named switch is on.
func (c *CLI) OptionBool(name string) bool {
	v, _ := c.flags.GetBool(name)
	return v
}

// Argument returns the index-th positional argument, or "" past the end.
func (c *CLI) Argument(index int) string {
	args := c.Args()
	if index < 0 || index >= len(args) {
		return ""
	}
	return args[index]
}

// Args returns the positional arguments left after the flags were parsed.
func (c *CLI) Args() []string { return c.flags.Args() }

// Ask writes the question and reads one line.
func (c *CLI) Ask(question string) (string, error) {
	fmt.Fprint(c.out, question+": ")
	line, err := bufio.NewReader(c.in).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// Secret writes the question and reads one line without echoing it on a
// terminal.
func (c *CLI) Secret(question string) (string, error) {
	fmt.Fprint(c.out, question+": ")
	if f, ok := c.in.(interface{ Fd() uintptr }); ok && term.IsTerminal(int(f.Fd())) {
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(c.out)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	line, err := bufio.NewReader(c.in).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// Confirmed asks a y/N question and accepts only y or yes, in any case.
func Confirmed(ctx Console, question string) bool {
	answer, err := ctx.Ask(question)
	if err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true
	}
	return false
}
