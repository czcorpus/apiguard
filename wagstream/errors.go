// Copyright 2026 Martin Zimandl <martin.zimandl@gmail.com>
// Copyright 2026 Department of Linguistics,
//                Faculty of Arts, Charles University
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

package wagstream

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/bytedance/sonic"
	"github.com/czcorpus/apiguard/proxy"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

const (
	// maxPlainErrorMsgLength limits how much of a non-JSON error
	// response body we pass as an error message. Longer bodies are
	// most likely HTML pages or other garbage not suitable for users.
	maxPlainErrorMsgLength = 300

	// streamErrorEvent is an event type used to report an error
	// of the whole stream (i.e. not related to a specific tile).
	// Note: we cannot use just "error" as it would collide with
	// EventSource's built-in error event.
	streamErrorEvent = "StreamError"
)

// streamingError is the only error format WaG receives via the data stream,
// no matter where the error originated (a guard, an APIGuard service
// handler, a backend). It is compatible with uniresp's JSON error format.
type streamingError struct {
	Error   string   `json:"error"`
	Code    int      `json:"code"`
	Details []string `json:"details,omitempty"`
}

func (se streamingError) toJSON() []byte {
	ans, err := sonic.Marshal(se)
	if err != nil { // this is a bit extreme situation - but we still have to keep the stream
		log.Error().Err(err).Msg("failed to marshal streaming error")
		return []byte(`{"error": "failed to marshal streaming error", "code": 500}`)
	}
	return ans
}

// logEvent creates a log event for the error. Requests cancelled by the client
// (e.g. a user left the page) are not real errors so they are logged on
// the debug level only.
func (se streamingError) logEvent() *zerolog.Event {
	if se.Code == proxy.StatusClientClosedRequest {
		return log.Debug()
	}
	return log.Error()
}

func isErrorStatus(status int) bool {
	return status != 0 && (status < 200 || status >= 300)
}

// normalizeErrorResponse converts an error response of any format
// (uniresp JSON, plain text produced by http.Error, an HTML page from
// a proxy server etc.) into streamingError.
func normalizeErrorResponse(status int, body []byte) streamingError {
	ans := streamingError{Code: status}
	trimmed := bytes.TrimSpace(body)

	var jsonErr struct {
		Error   any      `json:"error"`
		Errors  []string `json:"errors"` // uniresp.MultiErrorResponse
		Details []string `json:"details"`
	}
	if len(trimmed) > 0 && trimmed[0] == '{' && sonic.Unmarshal(trimmed, &jsonErr) == nil {
		switch tErr := jsonErr.Error.(type) {
		case string:
			ans.Error = tErr
		case map[string]any: // an error object with a message (used by some backends)
			if msg, ok := tErr["message"].(string); ok {
				ans.Error = msg
			}
		}
		if ans.Error == "" && len(jsonErr.Errors) > 0 {
			ans.Error = strings.Join(jsonErr.Errors, "; ")
		}
		ans.Details = jsonErr.Details

	} else if len(trimmed) > 0 && len(trimmed) <= maxPlainErrorMsgLength && trimmed[0] != '<' {
		ans.Error = strings.TrimSpace(string(trimmed))
	}

	if ans.Error == "" {
		ans.Error = http.StatusText(status)
	}
	if ans.Error == "" {
		ans.Error = "unknown error"
	}
	return ans
}
