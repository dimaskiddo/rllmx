package rtk

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"
)

const (
	// maxGoTestEvents bounds the stream a go test filter reads, so a crafted block
	// cannot cost more than the body it came in.
	maxGoTestEvents = 200_000
	goTestBOM       = "\ufeff"
)

var (
	reAnsiCSI    = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	reAnsiOSC    = regexp.MustCompile(`(?s)\x1b\].*?(?:\x07|\x1b\\)`)
	rePytestHead = regexp.MustCompile(`=== test session starts`)
	reFailHeader = regexp.MustCompile(`^=+ (FAILURES|ERRORS) =+$`)
)

// goTestActions are the events a go test stream carries.
var goTestActions = map[string]bool{
	"run": true, "pause": true, "cont": true, "pass": true, "bench": true, "fail": true,
	"output": true, "skip": true, "start": true, "build-output": true, "build-fail": true,
}

// pytestOutput keeps everything from the first FAILURES or ERRORS header to the
// end, verbatim: a failure line is never cut or capped. A run with no failure
// comes back with only its colour codes removed.
func pytestOutput(in string) string {
	text := in
	if strings.Contains(text, "\x1b") {
		text = reAnsiCSI.ReplaceAllString(text, "")
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if reFailHeader.MatchString(strings.TrimSpace(l)) {
			return strings.TrimRight(strings.Join(lines[i:], "\n"), "\n")
		}
	}
	return text
}

// goTestEvent reads one line of a go test stream, or reports it is not one.
func goTestEvent(line string) (gjson.Result, bool) {
	t := strings.TrimPrefix(strings.TrimSpace(line), goTestBOM)
	t = strings.TrimSpace(t)
	if !strings.HasPrefix(t, "{") || !gjson.Valid(t) {
		return gjson.Result{}, false
	}
	e := gjson.Parse(t)
	if !e.IsObject() || e.Get("Action").Type != gjson.String {
		return gjson.Result{}, false
	}
	return e, true
}

// isGoTestJSON reports a stream whose first real line is a test event. JSON
// quoted inside other text does not count, and neither does a line a module
// download printed first.
func isGoTestJSON(head string) bool {
	for raw := range strings.SplitSeq(head, "\n") {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "go: downloading ") {
			continue
		}
		e, ok := goTestEvent(t)
		if !ok || !goTestActions[e.Get("Action").String()] {
			return false
		}
		return e.Get("Package").String() != "" || e.Get("Test").String() != "" ||
			e.Get("Output").Exists() || e.Get("Elapsed").Exists()
	}
	return false
}

type goPackage struct {
	pass, fail, skip int
	failed           []string
	output           []string
	buildFailed      bool
	buildImport      string
	packageFailed    bool
}

// goTestOutput summarises a go test -json stream and keeps every output line of
// each failed test, every package and build failure, and any line that is not
// an event. What passed is counted and dropped.
func goTestOutput(in string) string {
	if !isGoTestJSON(in) {
		return in
	}
	pkgs := map[string]*goPackage{}
	var order []string
	pkg := func(name string) *goPackage {
		name = goPackageName(name)
		p, ok := pkgs[name]
		if !ok {
			p = &goPackage{}
			pkgs[name] = p
			order = append(order, name)
		}
		return p
	}
	buildByImport := map[string][]string{}
	testOutput := map[string][]string{}
	var residual []string

	events := 0
	for raw := range strings.SplitSeq(in, "\n") {
		e, ok := goTestEvent(raw)
		if !ok || !goTestActions[e.Get("Action").String()] {
			if strings.TrimSpace(raw) != "" {
				residual = append(residual, raw)
			}
			continue
		}
		if events++; events > maxGoTestEvents {
			return in
		}
		action := e.Get("Action").String()
		switch action {
		case "build-output":
			if imp := e.Get("ImportPath").String(); imp != "" && e.Get("Output").Type == gjson.String {
				buildByImport[imp] = append(buildByImport[imp], strings.TrimRight(e.Get("Output").String(), " \t\r\n"))
			}
			continue
		case "build-fail":
			continue
		}
		p := pkg(e.Get("Package").String())
		test := e.Get("Test").String()
		switch {
		case action == "output":
			if e.Get("Output").Type != gjson.String {
				continue
			}
			line := strings.TrimRight(e.Get("Output").String(), " \t\r\n")
			if test != "" {
				key := goPackageName(e.Get("Package").String()) + "\x00" + test
				testOutput[key] = append(testOutput[key], line)
			} else if strings.TrimSpace(line) != "" {
				p.output = append(p.output, line)
			}
		case action == "pass" && test != "":
			p.pass++
		case action == "skip" && test != "":
			p.skip++
		case action == "fail" && test != "":
			p.fail++
			p.failed = append(p.failed, test)
		case action == "fail" && e.Get("FailedBuild").String() != "":
			p.buildFailed, p.buildImport = true, e.Get("FailedBuild").String()
		case action == "fail":
			p.packageFailed = true
		}
	}

	var pass, fail, skip, buildFail, pkgFail int
	for _, name := range order {
		p := pkgs[name]
		pass, fail, skip = pass+p.pass, fail+p.fail, skip+p.skip
		if p.buildFailed {
			buildFail++
		}
		// A package that fails after a test failed is only test2json's cascade.
		if p.packageFailed && p.fail == 0 && !p.buildFailed {
			pkgFail++
		}
	}
	if pass == 0 && fail == 0 && buildFail == 0 && pkgFail == 0 {
		return in
	}

	var out []string
	head := fmt.Sprintf("Go test: %d passed, %d failed", pass, fail+buildFail+pkgFail)
	if skip > 0 {
		head += fmt.Sprintf(", %d skipped", skip)
	}
	out = append(out, fmt.Sprintf("%s in %d packages", head, len(pkgs)))
	for _, name := range order {
		p := pkgs[name]
		if !p.packageFailed || p.fail > 0 || p.buildFailed {
			continue
		}
		out = append(out, "\n"+shortPackage(name)+" [FAIL]")
		for _, l := range p.output {
			out = append(out, "  "+strings.TrimSpace(l))
		}
	}
	for _, name := range order {
		p := pkgs[name]
		if !p.buildFailed {
			continue
		}
		out = append(out, "\n"+shortPackage(name)+" [build failed]")
		for _, l := range buildByImport[p.buildImport] {
			if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, "#") {
				out = append(out, "  "+t)
			}
		}
	}
	for _, name := range order {
		p := pkgs[name]
		if p.fail == 0 {
			continue
		}
		out = append(out, fmt.Sprintf("\n%s (%d passed, %d failed)", shortPackage(name), p.pass, p.fail))
		for _, test := range p.failed {
			out = append(out, "  [FAIL] "+test)
			for _, l := range testOutput[name+"\x00"+test] {
				out = append(out, "     "+strings.TrimSpace(l))
			}
		}
	}
	if r := strings.TrimRight(strings.Join(residual, "\n"), "\n"); strings.TrimSpace(r) != "" {
		out = append(out, "\n"+r)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n")
}

// goPackageName is the package an event belongs to: a stream from a plain
// test2json run carries none.
func goPackageName(name string) string {
	if name == "" {
		return "unknown"
	}
	return name
}

func shortPackage(name string) string {
	if name == "" {
		return "unknown"
	}
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}
