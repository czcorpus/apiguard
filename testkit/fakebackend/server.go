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

// Package fakebackend provides an HTTP server standing in for any
// backend API proxied by APIGuard. Its behavior is driven by rules
// (see Rule) which can simulate error responses, slow or hanging
// backends, broken connections and EventSource streams. All the
// received requests are recorded so tests can verify what APIGuard
// actually sent to the backend (incl. cancelled requests).
//
// The server can be used directly from Go tests (see New) or as
// a standalone binary (cmd/fakebackend) controlled via its HTTP
// control API (see ControlPathPrefix).
package fakebackend

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ControlPathPrefix is a path prefix of the control API
const ControlPathPrefix = "/_control/"

// Request is a recorded request received by the fake backend
type Request struct {
	Seq      int         `json:"seq"`
	Method   string      `json:"method"`
	Path     string      `json:"path"`
	RawQuery string      `json:"rawQuery,omitempty"`
	Query    url.Values  `json:"-"`
	Header   http.Header `json:"-"`
	Body     string      `json:"body,omitempty"`
	RuleID   string      `json:"ruleId,omitempty"`
	Started  time.Time   `json:"started"`
	Finished time.Time   `json:"finished"`

	// Cancelled is true if the client gave up (closed the connection
	// or cancelled the request) before the response was complete
	Cancelled bool `json:"cancelled"`
}

func (r Request) String() string {
	ans := fmt.Sprintf("#%d %s %s", r.Seq, r.Method, r.Path)
	if r.RawQuery != "" {
		ans += "?" + r.RawQuery
	}
	if r.RuleID != "" {
		ans += " [rule " + r.RuleID + "]"
	}
	if r.Cancelled {
		ans += " (cancelled)"
	}
	return ans
}

// Server is the fake backend. It implements http.Handler.
type Server struct {
	mu       sync.Mutex
	rules    []*Rule
	requests []*Request
	ruleSeq  int
	reqSeq   int
	dflt     Action
	changed  chan struct{}
}

// DefaultAction is used for requests not matching any rule:
// it responds with 200 and a JSON describing the request.
var DefaultAction = Action{Echo: true}

// New creates a new fake backend with no rules
func New() *Server {
	return &Server{
		dflt:    DefaultAction,
		changed: make(chan struct{}),
	}
}

// SetDefault sets an action for requests not matching any rule
func (s *Server) SetDefault(a Action) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dflt = a
}

// AddRule adds a rule and returns its ID. The rule takes precedence
// over all the previously added rules.
func (s *Server) AddRule(r Rule) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ruleSeq++
	if r.ID == "" {
		r.ID = strconv.Itoa(s.ruleSeq)
	}
	r.Used = 0
	s.rules = append(s.rules, &r)
	return r.ID
}

// RemoveRule removes a rule by its ID
func (s *Server) RemoveRule(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.rules {
		if r.ID == id {
			s.rules = append(s.rules[:i], s.rules[i+1:]...)
			return true
		}
	}
	return false
}

// Rules returns copies of the current rules
func (s *Server) Rules() []Rule {
	s.mu.Lock()
	defer s.mu.Unlock()
	ans := make([]Rule, len(s.rules))
	for i, r := range s.rules {
		ans[i] = *r
	}
	return ans
}

// ClearRules removes all the rules
func (s *Server) ClearRules() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = nil
}

// ClearRequests removes all the recorded requests
func (s *Server) ClearRequests() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

// Reset removes all the rules and recorded requests and sets
// the default action
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rules = nil
	s.requests = nil
	s.dflt = DefaultAction
}

// Requests returns copies of the recorded requests matching m
func (s *Server) Requests(m Match) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	ans := make([]Request, 0, len(s.requests))
	for _, r := range s.requests {
		if m.matchesRecorded(r) {
			ans = append(ans, *r)
		}
	}
	return ans
}

// CountRequests returns the number of recorded requests matching m
func (s *Server) CountRequests(m Match) int {
	return len(s.Requests(m))
}

// WaitForRequests waits until at least n finished requests matching
// m are recorded. It returns the matching requests (also in case of
// a timeout).
func (s *Server) WaitForRequests(m Match, n int, timeout time.Duration) ([]Request, bool) {
	deadline := time.After(timeout)
	for {
		s.mu.Lock()
		ch := s.changed
		s.mu.Unlock()
		reqs := s.Requests(m)
		finished := 0
		for _, r := range reqs {
			if !r.Finished.IsZero() {
				finished++
			}
		}
		if finished >= n {
			return reqs, true
		}
		select {
		case <-ch:
		case <-deadline:
			return reqs, false
		}
	}
}

func (m Match) matchesRecorded(r *Request) bool {
	req := &http.Request{
		Method: r.Method,
		URL:    &url.URL{Path: r.Path, RawQuery: r.RawQuery},
	}
	return m.Matches(req)
}

func (s *Server) notifyChange() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Server) record(req *http.Request) *Request {
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reqSeq++
	rec := &Request{
		Seq:      s.reqSeq,
		Method:   req.Method,
		Path:     req.URL.Path,
		RawQuery: req.URL.RawQuery,
		Query:    req.URL.Query(),
		Header:   req.Header.Clone(),
		Body:     string(body),
		Started:  time.Now(),
	}
	s.requests = append(s.requests, rec)
	s.notifyChange()
	return rec
}

func (s *Server) finish(rec *Request, cancelled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec.Finished = time.Now()
	rec.Cancelled = cancelled
	s.notifyChange()
}

func (s *Server) findAction(req *http.Request, rec *Request) Action {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.rules) - 1; i >= 0; i-- {
		r := s.rules[i]
		if r.exhausted() || !r.Match.Matches(req) {
			continue
		}
		r.Used++
		rec.RuleID = r.ID
		return r.Action
	}
	return s.dflt
}

func (s *Server) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if strings.HasPrefix(req.URL.Path, ControlPathPrefix) {
		s.serveControl(w, req)
		return
	}
	rec := s.record(req)
	action := s.findAction(req, rec)
	cancelled := false
	defer func() {
		s.finish(rec, cancelled)
	}()
	cancelled = !respond(w, req, action, rec)
}

// echoBody describes the request (used by the default action)
func echoBody(rec *Request) map[string]any {
	q := make(map[string]any, len(rec.Query))
	for k, v := range rec.Query {
		if len(v) == 1 {
			q[k] = v[0]

		} else {
			q[k] = v
		}
	}
	return map[string]any{
		"fake":   true,
		"method": rec.Method,
		"path":   rec.Path,
		"query":  q,
	}
}

// respond writes a response according to the action. It returns false
// if the client gave up before the response was complete.
func respond(w http.ResponseWriter, req *http.Request, a Action, rec *Request) bool {
	ctx := req.Context()
	if a.DelayMs > 0 {
		select {
		case <-time.After(time.Duration(a.DelayMs) * time.Millisecond):
		case <-ctx.Done():
			return false
		}
	}

	switch a.Fault {
	case FaultHang:
		<-ctx.Done()
		return false
	case FaultReset:
		// the server closes the connection without a response
		panic(http.ErrAbortHandler)
	}

	for k, v := range a.Headers {
		w.Header().Set(k, v)
	}
	status := a.Status
	if status == 0 {
		status = http.StatusOK
	}

	if a.SSE != nil {
		return respondSSE(w, req, status, a.SSE)
	}

	var body []byte
	if a.JSON != nil {
		var err error
		body, err = json.Marshal(a.JSON)
		if err != nil {
			http.Error(w, fmt.Sprintf("fakebackend: failed to encode JSON: %s", err), http.StatusInternalServerError)
			return true
		}
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}

	} else if a.Body != "" {
		body = []byte(a.Body)

	} else if a.Echo {
		body, _ = json.Marshal(echoBody(rec))
		w.Header().Set("Content-Type", "application/json")
	}

	if a.Fault == FaultTruncate {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		w.Write(body[:min(a.TruncateAfter, len(body))])
		http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}

	w.WriteHeader(status)
	w.Write(body)
	return ctx.Err() == nil
}

func respondSSE(w http.ResponseWriter, req *http.Request, status int, sse *SSE) bool {
	ctx := req.Context()
	rc := http.NewResponseController(w)
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "text/event-stream")
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(status)
	rc.Flush()
	for _, evt := range sse.Events {
		if sse.IntervalMs > 0 {
			select {
			case <-time.After(time.Duration(sse.IntervalMs) * time.Millisecond):
			case <-ctx.Done():
				return false
			}
		}
		data := evt.Data
		if evt.JSON != nil {
			tmp, err := json.Marshal(evt.JSON)
			if err != nil {
				data = fmt.Sprintf(`{"error": "fakebackend: failed to encode JSON: %s"}`, err)

			} else {
				data = string(tmp)
			}
		}
		var buf strings.Builder
		if evt.Event != "" {
			buf.WriteString("event: " + evt.Event + "\n")
		}
		for _, line := range strings.Split(data, "\n") {
			buf.WriteString("data: " + line + "\n")
		}
		buf.WriteString("\n")
		if _, err := w.Write([]byte(buf.String())); err != nil {
			return false
		}
		rc.Flush()
	}
	switch sse.Then {
	case "hang":
		<-ctx.Done()
		return false
	case "reset":
		panic(http.ErrAbortHandler)
	}
	return ctx.Err() == nil
}
