// Copyright 2026 Charles University - Faculty of Arts, Institute of the Czech National Corpus
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Command e2ereport turns `go test -json` output into a readable report:
// each test is printed once it finishes, with its status, duration and
// description (see harness.Describe). Output of failed tests is printed
// below them and a summary follows at the end. With -failed, only
// failed tests are printed. The exit code is 1 if anything failed.
//
//	go test -tags e2e -count=1 -json ./e2e | go run ./cmd/e2ereport
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/czcorpus/apiguard/testkit/harness"
)

// event is a test2json event (see `go doc test2json`)
type event struct {
	Action      string
	Package     string
	Test        string
	Elapsed     float64
	Output      string
	ImportPath  string
	FailedBuild string
}

type testState struct {
	description string
	output      []string
}

type reporter struct {
	out        io.Writer
	onlyFailed bool
	color      bool
	tests      map[string]*testState
	pkgOut     map[string][]string
	// subtests are reported before their parent so they are buffered
	// until the top-level test is done
	pending  map[string][]string
	passed   int
	failed   int
	skipped  int
	failures []string
	buildErr bool
	t0       time.Time
}

func (r *reporter) paint(code, s string) string {
	if !r.color {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func (r *reporter) state(key string) *testState {
	st, ok := r.tests[key]
	if !ok {
		st = &testState{}
		r.tests[key] = st
	}
	return st
}

func (r *reporter) handle(e event) {
	key := e.Package + " " + e.Test
	switch e.Action {
	case "build-output":
		fmt.Fprint(r.out, e.Output)
	case "build-fail":
		r.buildErr = true
	case "output":
		if e.Test == "" {
			r.pkgOut[e.Package] = append(r.pkgOut[e.Package], e.Output)
			return
		}
		st := r.state(key)
		if i := strings.Index(e.Output, harness.DescriptionPrefix); i >= 0 && st.description == "" {
			st.description = strings.TrimSpace(e.Output[i+len(harness.DescriptionPrefix):])
			return
		}
		if strings.HasPrefix(e.Output, "=== ") || strings.HasPrefix(strings.TrimSpace(e.Output), "--- ") {
			return
		}
		st.output = append(st.output, e.Output)
	case "pass", "fail", "skip":
		if e.Test == "" {
			r.packageDone(e)
			return
		}
		r.testDone(e, r.state(key))
	}
}

func (r *reporter) testDone(e event, st *testState) {
	depth := strings.Count(e.Test, "/")
	name := e.Test
	if depth > 0 {
		name = e.Test[strings.LastIndex(e.Test, "/")+1:]
	}
	var mark string
	isLeaf := true
	for k := range r.tests {
		if strings.HasPrefix(k, e.Package+" "+e.Test+"/") {
			isLeaf = false
			break
		}
	}
	switch e.Action {
	case "pass":
		mark = r.paint("32", "PASS")
		if isLeaf {
			r.passed++
		}
	case "fail":
		mark = r.paint("31", "FAIL")
		if isLeaf {
			r.failed++
			r.failures = append(r.failures, e.Test)
		}
	case "skip":
		mark = r.paint("33", "SKIP")
		if isLeaf {
			r.skipped++
		}
	}
	indent := strings.Repeat("    ", depth)
	lines := make([]string, 0, 1+len(st.output))
	if !r.onlyFailed || e.Action == "fail" {
		line := fmt.Sprintf("%s%s %s %s", indent, mark, name, r.paint("90", fmt.Sprintf("(%.2fs)", e.Elapsed)))
		if st.description != "" {
			line += "  " + st.description
		}
		lines = append(lines, line+"\n")
		if e.Action == "fail" && isLeaf {
			for _, o := range st.output {
				lines = append(lines, indent+"    "+strings.TrimLeft(o, " \t"))
			}
		}
	}
	top := e.Package + " " + strings.SplitN(e.Test, "/", 2)[0]
	if depth > 0 {
		// a subtest's own subtests (if any) were buffered before it
		own := r.pending[e.Package+" "+e.Test]
		delete(r.pending, e.Package+" "+e.Test)
		parent := e.Package + " " + e.Test[:strings.LastIndex(e.Test, "/")]
		r.pending[parent] = append(r.pending[parent], append(lines, own...)...)
		return
	}
	for _, l := range lines {
		fmt.Fprint(r.out, l)
	}
	for _, l := range r.pending[top] {
		fmt.Fprint(r.out, l)
	}
	delete(r.pending, top)
}

func (r *reporter) packageDone(e event) {
	if e.Action == "fail" && r.passed+r.failed+r.skipped == 0 {
		// the package failed without running tests (e.g. TestMain failed)
		for _, o := range r.pkgOut[e.Package] {
			fmt.Fprint(r.out, o)
		}
		r.buildErr = true
	}
}

func (r *reporter) summary() int {
	fmt.Fprintln(r.out)
	total := fmt.Sprintf(
		"%d passed, %d failed, %d skipped in %s",
		r.passed, r.failed, r.skipped, time.Since(r.t0).Round(100*time.Millisecond),
	)
	if r.failed > 0 || r.buildErr {
		fmt.Fprintln(r.out, r.paint("31", "FAILED: ")+total)
		for _, f := range r.failures {
			fmt.Fprintln(r.out, "  - "+f)
		}
		if len(r.failures) > 0 {
			fmt.Fprintf(r.out, "rerun: make e2e RUN='%s'\n", rerunPattern(r.failures))
		}
		return 1
	}
	if r.passed == 0 {
		fmt.Fprintln(r.out, r.paint("33", "NO TESTS RUN"))
		return 1
	}
	fmt.Fprintln(r.out, r.paint("32", "OK: ")+total)
	return 0
}

// rerunPattern creates a -run pattern matching the failed (top-level) tests
func rerunPattern(failures []string) string {
	seen := make(map[string]bool)
	names := make([]string, 0, len(failures))
	for _, f := range failures {
		top := strings.SplitN(f, "/", 2)[0]
		if !seen[top] {
			seen[top] = true
			names = append(names, top)
		}
	}
	return "^(" + strings.Join(names, "|") + ")$"
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func main() {
	onlyFailed := flag.Bool("failed", false, "print only failed tests (and the summary)")
	noColor := flag.Bool("no-color", false, "disable colors")
	flag.Parse()

	r := &reporter{
		out:        os.Stdout,
		onlyFailed: *onlyFailed,
		color:      !*noColor && isTerminal(os.Stdout) && os.Getenv("NO_COLOR") == "",
		tests:      make(map[string]*testState),
		pkgOut:     make(map[string][]string),
		pending:    make(map[string][]string),
		t0:         time.Now(),
	}
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			// not a test2json event (e.g. a build error printed by go test)
			fmt.Fprintln(r.out, string(line))
			r.buildErr = r.buildErr || len(strings.TrimSpace(string(line))) > 0
			continue
		}
		r.handle(e)
	}
	os.Exit(r.summary())
}
