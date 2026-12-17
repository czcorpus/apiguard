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

package fakebackend

import (
	"net/http"
	"strings"
)

// Match specifies which requests a Rule applies to. Empty fields
// match anything.
type Match struct {
	Method string `json:"method,omitempty"`

	// Path must be equal to the request path
	Path string `json:"path,omitempty"`

	// PathPrefix must be a prefix of the request path
	PathPrefix string `json:"pathPrefix,omitempty"`

	// PathContains must be contained in the request path
	PathContains string `json:"pathContains,omitempty"`

	// Query lists required query arguments and their values
	Query map[string]string `json:"query,omitempty"`
}

func (m Match) Matches(req *http.Request) bool {
	if m.Method != "" && !strings.EqualFold(m.Method, req.Method) {
		return false
	}
	if m.Path != "" && m.Path != req.URL.Path {
		return false
	}
	if m.PathPrefix != "" && !strings.HasPrefix(req.URL.Path, m.PathPrefix) {
		return false
	}
	if m.PathContains != "" && !strings.Contains(req.URL.Path, m.PathContains) {
		return false
	}
	q := req.URL.Query()
	for k, v := range m.Query {
		if q.Get(k) != v {
			return false
		}
	}
	return true
}

// Fault is a misbehavior of the backend on the network level
type Fault string

const (
	// FaultNone means a regular response
	FaultNone Fault = ""

	// FaultHang accepts the request and never responds
	// (until the client gives up)
	FaultHang Fault = "hang"

	// FaultReset closes the connection without sending any response
	FaultReset Fault = "reset"

	// FaultTruncate sends headers (with the full Content-Length) and
	// only the first Action.TruncateAfter bytes of the body, then it
	// closes the connection
	FaultTruncate Fault = "truncate"
)

// SSEEvent is a single EventSource event
type SSEEvent struct {

	// Event is the optional `event:` field
	Event string `json:"event,omitempty"`

	// Data is the `data:` field
	Data string `json:"data,omitempty"`

	// JSON, if set, is encoded and used as Data
	JSON any `json:"json,omitempty"`
}

// SSE specifies an EventSource response
type SSE struct {
	Events []SSEEvent `json:"events"`

	// IntervalMs is a delay before each event
	IntervalMs int `json:"intervalMs,omitempty"`

	// Then specifies what happens after the events are sent:
	// "close" (default) finishes the response, "hang" keeps
	// the stream open (until the client gives up) and "reset"
	// closes the connection without finishing the response.
	Then string `json:"then,omitempty"`
}

// Action describes how the fake backend responds
type Action struct {

	// Status is the HTTP status (default 200)
	Status int `json:"status,omitempty"`

	Headers map[string]string `json:"headers,omitempty"`

	// Body is a raw response body
	Body string `json:"body,omitempty"`

	// JSON, if set, is encoded and used as the body
	// (with the application/json content type)
	JSON any `json:"json,omitempty"`

	// Echo responds with a JSON describing the received request
	// (used when neither Body nor JSON is set)
	Echo bool `json:"echo,omitempty"`

	// DelayMs is a delay before the response headers are sent
	DelayMs int `json:"delayMs,omitempty"`

	Fault Fault `json:"fault,omitempty"`

	// TruncateAfter is the number of body bytes sent in case
	// of FaultTruncate
	TruncateAfter int `json:"truncateAfter,omitempty"`

	// SSE, if set, makes the response an EventSource stream
	SSE *SSE `json:"sse,omitempty"`
}

// Rule pairs requests with an action. Rules are evaluated from
// the most recently added one, so a later rule overrides an earlier one.
type Rule struct {
	ID string `json:"id,omitempty"`

	Match Match `json:"match"`

	// Times limits how many times the rule is applied (0 = unlimited)
	Times int `json:"times,omitempty"`

	Action Action `json:"action"`

	// Used is the number of requests the rule has been applied to
	Used int `json:"used"`
}

func (r *Rule) exhausted() bool {
	return r.Times > 0 && r.Used >= r.Times
}

// ---- convenient constructors (mostly for Go tests) ----

// Respond creates a rule responding with status and a raw body
func Respond(match Match, status int, body string) Rule {
	return Rule{Match: match, Action: Action{Status: status, Body: body}}
}

// RespondJSON creates a rule responding with status and a JSON body
func RespondJSON(match Match, status int, value any) Rule {
	return Rule{Match: match, Action: Action{Status: status, JSON: value}}
}

// RespondError creates a rule responding with an error in the format
// used by most of the CNC backends (`{"code": ..., "error": ...}`)
func RespondError(match Match, status int, msg string) Rule {
	return RespondJSON(match, status, map[string]any{"code": status, "error": msg})
}

// RespondSSE creates a rule responding with an EventSource stream
func RespondSSE(match Match, events ...SSEEvent) Rule {
	return Rule{Match: match, Action: Action{SSE: &SSE{Events: events}}}
}

// RespondFault creates a rule causing a network level fault
func RespondFault(match Match, fault Fault) Rule {
	return Rule{Match: match, Action: Action{Fault: fault}}
}

// PathPrefix is a shortcut for Match{PathPrefix: prefix}
func PathPrefix(prefix string) Match {
	return Match{PathPrefix: prefix}
}

// PathContains is a shortcut for Match{PathContains: s}
func PathContains(s string) Match {
	return Match{PathContains: s}
}

// Any matches all the requests
func Any() Match {
	return Match{}
}
