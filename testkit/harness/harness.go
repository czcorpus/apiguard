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

// Package harness runs a real APIGuard binary (or a binary built on top
// of APIGuard, e.g. apiguard-ext) against a fake backend
// (see testkit/fakebackend) so the whole request path can be tested
// end-to-end, including the wagstream data streaming.
//
// Typical use in a test package:
//
//	func TestMain(m *testing.M) {
//		os.Exit(harness.RunMain(m, "github.com/czcorpus/apiguard"))
//	}
//
//	func TestSomething(t *testing.T) {
//		ag := harness.Start(t, harness.Options{
//			Mode:     harness.ModeStreaming,
//			Services: []harness.Service{{Type: "mquery"}},
//		})
//		ag.Backend.AddRule(fakebackend.RespondError(fakebackend.Any(), 500, "failed"))
//		res := ag.Stream(t, harness.TileRequest{TileID: 1, URL: "/service/0/mquery/freqs/syn2025"})
//		...
//	}
package harness

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/czcorpus/apiguard/testkit/fakebackend"
)

const (
	// EnvBinary can be used to provide an already built binary
	// (then RunMain does not build anything)
	EnvBinary = "APIGUARD_E2E_BINARY"

	// EnvKeepLogs - if set, logs of APIGuard instances are kept
	// in this directory (one file per test)
	EnvKeepLogs = "APIGUARD_E2E_LOGS"

	// SessionCookieName is the CNC session cookie name configured
	// in the tested APIGuard (cncAuth.sessionCookieName)
	SessionCookieName = "cnc_toolbar_sid"

	// PortalLoginPath is the path of the CNC portal login action on
	// the fake backend (cncAuth.portalLoginUrl), so no test ever
	// reaches the real portal
	PortalLoginPath = "/cnc-portal/login"

	// SessionCookieValue is a session cookie value sent by default
	// (with no CNC database configured, any value is accepted)
	SessionCookieValue = "e2e-test-session"

	dfltStartTimeout = 20 * time.Second
	logTailOnFailure = 80
)

var binaryPath string

// Mode is APIGuard's operation mode
type Mode string

const (
	ModeProxy     Mode = "proxy"
	ModeStreaming Mode = "streaming"
)

// Service is a service configured in the tested APIGuard. The service
// backend URL(s) point to the fake backend unless Conf says otherwise.
type Service struct {
	Type string

	// Conf overrides the default configuration of the service
	// (see ServiceDefaults). A nil value removes the key.
	Conf map[string]any
}

// ServiceDefaults contains a default configuration of supported
// service types. The value "{{backend}}" is replaced by the fake
// backend URL. Packages testing other service types (e.g. apiguard-ext)
// can add their own entries.
var ServiceDefaults = map[string]map[string]any{
	"mquery":     cncServiceDefaults("none"),
	"frodo":      cncServiceDefaults("none"),
	"gramatikat": cncServiceDefaults("none"),
	"kontext":    cncServiceDefaults("none"),
	"kwords":     cncServiceDefaults("none"),
	"scollex":    cncServiceDefaults("none"),
	"wss":        cncServiceDefaults("none"),
	// treq uses the "cncauth" guard which requires a CNC session cookie
	// (see SessionCookieName)
	"treq":     cncServiceDefaults("cnc"),
	"hex":      publicServiceDefaults(),
	"gunstick": publicServiceDefaults(),
}

func cncServiceDefaults(sessionValType string) map[string]any {
	return map[string]any{
		"backendUrl":          "{{backend}}",
		"frontendUrl":         "{{backend}}",
		"sessionValType":      sessionValType,
		"guardType":           "dflt",
		"reqTimeoutSecs":      3,
		"idleConnTimeoutSecs": 10,
	}
}

// publicServiceDefaults is for services proxied as "public" APIs
// (see proxy/public)
func publicServiceDefaults() map[string]any {
	return map[string]any{
		"backendUrl":          "{{backend}}",
		"frontendUrl":         "{{backend}}",
		"sessionValType":      "none",
		"reqTimeoutSecs":      3,
		"idleConnTimeoutSecs": 10,
	}
}

// Options configures the tested APIGuard instance
type Options struct {
	Mode Mode

	Services []Service

	// Conf overrides top-level configuration items (see baseConf)
	Conf map[string]any

	// Binary overrides the binary built by RunMain
	Binary string

	// NoSessionCookie disables sending the CNC session cookie
	// (see SessionCookieName). Without the cookie, services using
	// the "cncauth" guard (e.g. treq) log in to the CNC portal
	// (on the fake backend, see PortalLoginPath).
	NoSessionCookie bool

	StartTimeout time.Duration
}

// Instance is a running APIGuard with its fake backend
type Instance struct {
	// URL is the base URL of the running APIGuard
	URL string

	// Backend is the fake backend all the services point to
	Backend *fakebackend.Server

	// BackendURL is the URL of the fake backend
	BackendURL string

	// DeadURL is an URL nobody listens on (usable as a backend URL
	// of an unavailable service)
	DeadURL string

	// Dir is a working directory of the instance (config, logs, cache)
	Dir string

	LogPath string

	// Cookies are sent with all the requests made by the instance's clients
	Cookies []*http.Cookie

	cmd     *exec.Cmd
	exited  chan struct{}
	exitErr error
}

// RunMain builds the binary of pkg (e.g. "github.com/czcorpus/apiguard")
// unless EnvBinary is set, runs the tests and removes the binary.
// Use it in TestMain.
func RunMain(m *testing.M, pkg string) int {
	if bin := os.Getenv(EnvBinary); bin != "" {
		binaryPath = bin
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "apiguard-e2e-bin-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "harness: failed to create temp dir: %s\n", err)
		return 1
	}
	defer os.RemoveAll(dir)
	binaryPath = filepath.Join(dir, "apiguard")
	t0 := time.Now()
	cmd := exec.Command("go", "build", "-o", binaryPath, pkg)
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "harness: failed to build %s: %s\n", pkg, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "harness: built %s in %s\n", pkg, time.Since(t0).Round(time.Millisecond))
	return m.Run()
}

func freePort(t testing.TB) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("harness: failed to find a free port: %s", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func baseConf(dir string, port int, mode Mode) map[string]any {
	return map[string]any{
		"serverHost":             "127.0.0.1",
		"serverPort":             port,
		"serverReadTimeoutSecs":  10,
		"serverWriteTimeoutSecs": 30,
		"operationMode":          string(mode),
		"timeZone":               "Europe/Prague",
		"apiAllowedClients":      []string{"127.0.0.1/32"},
		"logging": map[string]any{
			"level": "debug",
			"path":  filepath.Join(dir, "apiguard.log"),
		},
		"botwatch": map[string]any{
			"watchedTimeWindowSecs": 30,
			"numRequestsThreshold":  100,
			"rsdThreshold":          0.2,
		},
		"cache": map[string]any{
			"fileRootPath": filepath.Join(dir, "cache"),
			"ttlSecs":      600,
		},
		"monitoring": map[string]any{
			"statusDataDir": filepath.Join(dir, "status"),
		},
		"cncAuth": map[string]any{
			"sessionCookieName": SessionCookieName,
			"portalLoginUrl":    "{{backend}}" + PortalLoginPath,
		},
	}
}

func replaceBackend(v any, backendURL string) any {
	switch tv := v.(type) {
	case string:
		return strings.ReplaceAll(tv, "{{backend}}", backendURL)
	case map[string]any:
		ans := make(map[string]any, len(tv))
		for k, item := range tv {
			ans[k] = replaceBackend(item, backendURL)
		}
		return ans
	case []any:
		ans := make([]any, len(tv))
		for i, item := range tv {
			ans[i] = replaceBackend(item, backendURL)
		}
		return ans
	}
	return v
}

func serviceConf(t testing.TB, srv Service, backendURL string) map[string]any {
	conf := make(map[string]any)
	dflt, ok := ServiceDefaults[srv.Type]
	if !ok && srv.Conf == nil {
		t.Fatalf("harness: no default configuration for service type %s, please provide Service.Conf", srv.Type)
	}
	for k, v := range dflt {
		conf[k] = v
	}
	for k, v := range srv.Conf {
		if v == nil {
			delete(conf, k)

		} else {
			conf[k] = v
		}
	}
	return replaceBackend(conf, backendURL).(map[string]any)
}

// Start starts the fake backend and APIGuard configured by opts.
// Both are stopped once the test finishes. In case the test fails,
// the end of APIGuard's log and the requests received by the fake
// backend are written to the test log.
func Start(t testing.TB, opts Options) *Instance {
	t.Helper()
	bin := opts.Binary
	if bin == "" {
		bin = binaryPath
	}
	if bin == "" {
		t.Fatalf("harness: no binary available - use harness.RunMain in TestMain or set %s", EnvBinary)
	}
	if opts.Mode == "" {
		opts.Mode = ModeStreaming
	}
	if opts.StartTimeout == 0 {
		opts.StartTimeout = dfltStartTimeout
	}

	fb := fakebackend.New()
	fbSrv := httptest.NewServer(fb)
	t.Cleanup(fbSrv.Close)

	dir := t.TempDir()
	for _, sub := range []string{"cache", "status"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatalf("harness: %s", err)
		}
	}
	port := freePort(t)
	inst := &Instance{
		URL:        fmt.Sprintf("http://127.0.0.1:%d", port),
		Backend:    fb,
		BackendURL: fbSrv.URL,
		DeadURL:    fmt.Sprintf("http://127.0.0.1:%d", freePort(t)),
		Dir:        dir,
		LogPath:    filepath.Join(dir, "apiguard.log"),
		exited:     make(chan struct{}),
	}
	if !opts.NoSessionCookie {
		inst.Cookies = []*http.Cookie{{Name: SessionCookieName, Value: SessionCookieValue}}
	}

	conf := replaceBackend(baseConf(dir, port, opts.Mode), fbSrv.URL).(map[string]any)
	services := make([]map[string]any, len(opts.Services))
	for i, srv := range opts.Services {
		services[i] = map[string]any{
			"type": srv.Type,
			"conf": serviceConf(t, srv, fbSrv.URL),
		}
	}
	conf["services"] = services
	for k, v := range opts.Conf {
		if v == nil {
			delete(conf, k)

		} else {
			conf[k] = replaceBackend(v, fbSrv.URL)
		}
	}
	confPath := filepath.Join(dir, "conf.json")
	confData, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		t.Fatalf("harness: failed to encode config: %s", err)
	}
	if err := os.WriteFile(confPath, confData, 0o644); err != nil {
		t.Fatalf("harness: failed to write config: %s", err)
	}

	stdout, err := os.Create(filepath.Join(dir, "stdout.log"))
	if err != nil {
		t.Fatalf("harness: %s", err)
	}
	inst.cmd = exec.Command(bin, "-ignore-stored-state", "start", confPath)
	inst.cmd.Stdout = stdout
	inst.cmd.Stderr = stdout
	inst.cmd.Env = append(os.Environ(), "GIN_MODE=release")
	if err := inst.cmd.Start(); err != nil {
		t.Fatalf("harness: failed to start %s: %s", bin, err)
	}
	go func() {
		inst.exitErr = inst.cmd.Wait()
		stdout.Close()
		close(inst.exited)
	}()
	t.Cleanup(func() { inst.stop(t) })

	if err := inst.waitReady(opts.StartTimeout); err != nil {
		t.Fatalf("harness: APIGuard did not start: %s\n%s", err, inst.logTail(logTailOnFailure))
	}
	return inst
}

func (inst *Instance) waitReady(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	addr := strings.TrimPrefix(inst.URL, "http://")
	for time.Now().Before(deadline) {
		select {
		case <-inst.exited:
			return fmt.Errorf("the process exited: %v", inst.exitErr)
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("timeout after %s", timeout)
}

func (inst *Instance) stop(t testing.TB) {
	select {
	case <-inst.exited:
	default:
		inst.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-inst.exited:
		case <-time.After(5 * time.Second):
			inst.cmd.Process.Kill()
			<-inst.exited
		}
	}
	if t.Failed() {
		t.Logf("---- APIGuard log (last %d lines) ----\n%s", logTailOnFailure, inst.logTail(logTailOnFailure))
		var reqs strings.Builder
		for _, r := range inst.Backend.Requests(fakebackend.Any()) {
			reqs.WriteString(r.String() + "\n")
		}
		t.Logf("---- requests received by the fake backend ----\n%s", reqs.String())
	}
	if keepDir := os.Getenv(EnvKeepLogs); keepDir != "" {
		name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()) + ".log"
		if data, err := os.ReadFile(inst.LogPath); err == nil {
			os.MkdirAll(keepDir, 0o755)
			os.WriteFile(filepath.Join(keepDir, name), data, 0o644)
		}
	}
}

// LogLines returns all the lines of APIGuard's log
func (inst *Instance) LogLines() []string {
	ans := make([]string, 0, 100)
	for _, path := range []string{inst.LogPath, filepath.Join(inst.Dir, "stdout.log")} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			ans = append(ans, sc.Text())
		}
		f.Close()
	}
	return ans
}

// LogContains tests whether a line of APIGuard's log contains all the substrings
func (inst *Instance) LogContains(substrs ...string) bool {
	for _, line := range inst.LogLines() {
		ok := true
		for _, s := range substrs {
			if !strings.Contains(line, s) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// WaitForLog waits until a log line contains all the substrings
func (inst *Instance) WaitForLog(timeout time.Duration, substrs ...string) bool {
	deadline := time.Now().Add(timeout)
	for {
		if inst.LogContains(substrs...) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (inst *Instance) logTail(n int) string {
	lines := inst.LogLines()
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ---- plain HTTP requests ----

// Response is an HTTP response
type Response struct {
	Status int
	Header http.Header
	Body   []byte

	// BodyErr is an error which occurred while reading the body
	// (e.g. io.ErrUnexpectedEOF for a broken connection). Body
	// contains the data read so far.
	BodyErr error
}

// JSON decodes the body
func (r *Response) JSON(v any) error {
	return json.Unmarshal(r.Body, v)
}

// Do sends a request to APIGuard (path is relative to the instance URL)
func (inst *Instance) Do(t testing.TB, method, path string, body string, headers ...string) *Response {
	t.Helper()
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, inst.URL+path, bodyReader)
	if err != nil {
		t.Fatalf("harness: %s", err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	for _, c := range inst.Cookies {
		req.AddCookie(c)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("harness: request %s %s failed: %s", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return &Response{Status: resp.StatusCode, Header: resp.Header, Body: data, BodyErr: err}
}

// Get is a shortcut for Do(t, "GET", path, "")
func (inst *Instance) Get(t testing.TB, path string) *Response {
	t.Helper()
	return inst.Do(t, http.MethodGet, path, "")
}

// DescriptionPrefix marks a scenario description in the test output
// (see Describe and cmd/e2ereport)
const DescriptionPrefix = "scenario: "

// Describe logs a human readable description of what the test
// (or a subtest) verifies. Reporting tools (cmd/e2ereport) show it next
// to the test result.
func Describe(t testing.TB, format string, args ...any) {
	t.Helper()
	t.Log(DescriptionPrefix + fmt.Sprintf(format, args...))
}
