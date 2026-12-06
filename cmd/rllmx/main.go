package main

import (
	"fmt"
	"os"
	"runtime"
	// The static image ships no zoneinfo, and stored timestamps and crons are
	// read in the host zone.
	_ "time/tzdata"

	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
)

// Set at build time with -ldflags -X.
var (
	version = "dev"
	commit  = "none"
)

func main() {
	// A start that cannot go on reports one line and stops, whether it was a
	// setting, a store or a runner that refused. Anything that is not a plain
	// error is a bug in this program and keeps its stack.
	defer func() {
		switch r := recover().(type) {
		case nil:
		case runtime.Error:
			panic(r)
		case error:
			fmt.Fprintln(os.Stderr, redactor.Scrub(r.Error()))
			os.Exit(1)
		case string:
			fmt.Fprintln(os.Stderr, redactor.Scrub(r))
			os.Exit(1)
		default:
			panic(r)
		}
	}()

	code, program := cli()
	if program != nil {
		if err := program.Relaunch(); err != nil && code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}
