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

package harness

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

const dfltStreamTimeout = 30 * time.Second

// TileRequest is a single request of a WaG data stream (mirrors
// wagstream's request). URL may be relative to the instance URL.
type TileRequest struct {
	TileID             int    `json:"tileId"`
	QueryIdx           int    `json:"queryIdx"`
	OtherTileID        *int   `json:"otherTileId,omitempty"`
	OtherTileQueryIdx  *int   `json:"otherTileQueryIdx,omitempty"`
	URL                string `json:"url,omitempty"`
	Method             string `json:"method,omitempty"`
	Body               string `json:"body,omitempty"`
	ContentType        string `json:"contentType,omitempty"`
	Base64EncodeResult bool   `json:"base64EncodeResult,omitempty"`
	IsEventSource      bool   `json:"isEventSource,omitempty"`
}

// Event is an EventSource event received from APIGuard
type Event struct {
	Name string
	Data string
}

// JSON decodes event data
func (e Event) JSON(v any) error {
	return json.Unmarshal([]byte(e.Data), v)
}

// Decoded returns data decoded from base64 (see TileRequest.Base64EncodeResult)
func (e Event) Decoded() (string, error) {
	var s string
	if err := json.Unmarshal([]byte(e.Data), &s); err != nil {
		s = e.Data
	}
	data, err := base64.StdEncoding.DecodeString(s)
	return string(data), err
}

// TileError is an error reported to a tile (`{"error": ..., "code": ...}`)
type TileError struct {
	Error   string   `json:"error"`
	Code    int      `json:"code"`
	Details []string `json:"details"`
}

// StreamResult contains all the events of a data stream
type StreamResult struct {
	// Status is the HTTP status of the stream response
	Status int

	Events []Event

	// Closed is true if the stream finished regularly (event "close")
	Closed bool

	// Err is a reading error (incl. a timeout)
	Err error
}

// Tile returns events for a tile and query (event `DataTile-<tile>.<query>`)
func (sr *StreamResult) Tile(tileID, queryIdx int) []Event {
	name := fmt.Sprintf("DataTile-%d.%d", tileID, queryIdx)
	ans := make([]Event, 0, 2)
	for _, e := range sr.Events {
		if e.Name == name {
			ans = append(ans, e)
		}
	}
	return ans
}

// Named returns events with a given name (e.g. StreamError)
func (sr *StreamResult) Named(name string) []Event {
	ans := make([]Event, 0, 2)
	for _, e := range sr.Events {
		if e.Name == name {
			ans = append(ans, e)
		}
	}
	return ans
}

// TileErrors returns all the error events (`{"error": "...", "code": ...}`)
// received by a tile
func (sr *StreamResult) TileErrors(tileID, queryIdx int) []TileError {
	ans := make([]TileError, 0, 1)
	for _, e := range sr.Tile(tileID, queryIdx) {
		var te TileError
		if err := e.JSON(&te); err == nil && te.Error != "" {
			ans = append(ans, te)
		}
	}
	return ans
}

// String provides a readable list of events (for test messages)
func (sr *StreamResult) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "status: %d, closed: %t, err: %v\n", sr.Status, sr.Closed, sr.Err)
	for _, e := range sr.Events {
		data := e.Data
		if len(data) > 300 {
			data = data[:300] + "…"
		}
		fmt.Fprintf(&b, "  [%s] %s\n", e.Name, data)
	}
	return b.String()
}

// CreateStream registers a data stream (PUT /wag/stream) and returns
// its ID. Relative tile URLs are made absolute.
func (inst *Instance) CreateStream(t testing.TB, reqs ...TileRequest) string {
	t.Helper()
	for i := range reqs {
		if reqs[i].URL != "" && strings.HasPrefix(reqs[i].URL, "/") {
			reqs[i].URL = inst.URL + reqs[i].URL
		}
	}
	body, err := json.Marshal(map[string]any{"requests": reqs})
	if err != nil {
		t.Fatalf("harness: %s", err)
	}
	resp := inst.Do(t, http.MethodPut, "/wag/stream", string(body))
	if resp.Status != http.StatusCreated {
		t.Fatalf("harness: failed to create stream: %d %s", resp.Status, string(resp.Body))
	}
	var ans struct {
		ID string `json:"id"`
	}
	if err := resp.JSON(&ans); err != nil {
		t.Fatalf("harness: failed to decode stream ID: %s", err)
	}
	return ans.ID
}

// ReadStream reads a data stream (GET /wag/stream/<id>) until it is
// closed or ctx is done. Ping events (unnamed numeric data) are skipped.
func (inst *Instance) ReadStream(ctx context.Context, streamID string) *StreamResult {
	ans := &StreamResult{}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, inst.URL+"/wag/stream/"+streamID, nil)
	if err != nil {
		ans.Err = err
		return ans
	}
	for _, c := range inst.Cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		ans.Err = err
		return ans
	}
	defer resp.Body.Close()
	ans.Status = resp.StatusCode

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var name string
	var data []string
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if name != "" || len(data) > 0 {
				evt := Event{Name: name, Data: strings.Join(data, "\n")}
				if evt.Name == "close" {
					ans.Closed = true
					return ans
				}
				if evt.Name != "" || !isPing(evt.Data) {
					ans.Events = append(ans.Events, evt)
				}
			}
			name = ""
			data = data[:0]
			continue
		}
		if v, ok := strings.CutPrefix(line, "event:"); ok {
			name = strings.TrimSpace(v)

		} else if v, ok := strings.CutPrefix(line, "data:"); ok {
			data = append(data, strings.TrimPrefix(v, " "))
		}
	}
	ans.Err = sc.Err()
	if ans.Err == nil && ctx.Err() != nil {
		ans.Err = ctx.Err()
	}
	return ans
}

func isPing(data string) bool {
	if data == "" {
		return false
	}
	for _, c := range data {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Stream creates a data stream for reqs and reads it completely
// (with a default timeout)
func (inst *Instance) Stream(t testing.TB, reqs ...TileRequest) *StreamResult {
	t.Helper()
	id := inst.CreateStream(t, reqs...)
	ctx, cancel := context.WithTimeout(context.Background(), dfltStreamTimeout)
	defer cancel()
	return inst.ReadStream(ctx, id)
}
