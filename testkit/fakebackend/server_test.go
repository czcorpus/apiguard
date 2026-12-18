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
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func get(t *testing.T, url string) (int, string, error) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), err
}

func TestDefaultEcho(t *testing.T) {
	fb := New()
	srv := httptest.NewServer(fb)
	defer srv.Close()

	status, body, err := get(t, srv.URL+"/freqs/syn2025?q=x")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	var echo map[string]any
	require.NoError(t, json.Unmarshal([]byte(body), &echo))
	assert.Equal(t, "/freqs/syn2025", echo["path"])
	assert.Equal(t, map[string]any{"q": "x"}, echo["query"])
	reqs := fb.Requests(Any())
	require.Len(t, reqs, 1)
	assert.Equal(t, "x", reqs[0].Query.Get("q"))
	assert.False(t, reqs[0].Cancelled)
}

func TestRulePriorityAndTimes(t *testing.T) {
	fb := New()
	srv := httptest.NewServer(fb)
	defer srv.Close()

	fb.AddRule(RespondError(PathPrefix("/freqs"), 500, "general"))
	r := RespondError(PathPrefix("/freqs"), 404, "once")
	r.Times = 1
	fb.AddRule(r)

	status, body, err := get(t, srv.URL+"/freqs/a")
	require.NoError(t, err)
	assert.Equal(t, 404, status)
	assert.JSONEq(t, `{"code": 404, "error": "once"}`, body)

	status, _, err = get(t, srv.URL+"/freqs/a")
	require.NoError(t, err)
	assert.Equal(t, 500, status)

	status, _, err = get(t, srv.URL+"/other")
	require.NoError(t, err)
	assert.Equal(t, 200, status)
}

func TestSSE(t *testing.T) {
	fb := New()
	srv := httptest.NewServer(fb)
	defer srv.Close()

	fb.AddRule(RespondSSE(
		Any(),
		SSEEvent{JSON: map[string]any{"chunkNum": 1}},
		SSEEvent{Event: "foo", Data: "a\nb"},
	))
	status, body, err := get(t, srv.URL+"/stream")
	require.NoError(t, err)
	assert.Equal(t, 200, status)
	assert.Equal(t, "data: {\"chunkNum\":1}\n\nevent: foo\ndata: a\ndata: b\n\n", body)
}

func TestHangIsCancelled(t *testing.T) {
	fb := New()
	srv := httptest.NewServer(fb)
	defer srv.Close()

	fb.AddRule(RespondFault(Any(), FaultHang))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/x", nil)
	_, err := http.DefaultClient.Do(req)
	assert.Error(t, err)

	reqs, ok := fb.WaitForRequests(Any(), 1, 2*time.Second)
	require.True(t, ok)
	assert.True(t, reqs[0].Cancelled)
}

func TestResetAndTruncate(t *testing.T) {
	fb := New()
	srv := httptest.NewServer(fb)
	defer srv.Close()

	fb.AddRule(RespondFault(Match{Path: "/reset"}, FaultReset))
	fb.AddRule(Rule{
		Match:  Match{Path: "/trunc"},
		Action: Action{JSON: map[string]any{"some": "long value"}, Fault: FaultTruncate, TruncateAfter: 5},
	})

	_, _, err := get(t, srv.URL+"/reset")
	assert.Error(t, err)

	status, body, err := get(t, srv.URL+"/trunc")
	assert.Equal(t, 200, status)
	assert.Equal(t, `{"som`, body)
	assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
}

func TestControlAPI(t *testing.T) {
	fb := New()
	srv := httptest.NewServer(fb)
	defer srv.Close()

	resp, err := http.Post(
		srv.URL+"/_control/rules",
		"application/json",
		strings.NewReader(`[{"id": "r1", "match": {"pathPrefix": "/a"}, "action": {"status": 503, "body": "down"}}]`),
	)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)

	status, body, err := get(t, srv.URL+"/a/b")
	require.NoError(t, err)
	assert.Equal(t, 503, status)
	assert.Equal(t, "down", body)

	status, body, err = get(t, srv.URL+"/_control/requests?pathPrefix=/a")
	require.NoError(t, err)
	assert.Equal(t, 200, status)
	var reqs []Request
	require.NoError(t, json.Unmarshal([]byte(body), &reqs))
	require.Len(t, reqs, 1)
	assert.Equal(t, "r1", reqs[0].RuleID)

	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/_control/rules/r1", nil)
	resp, err = http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Empty(t, fb.Rules())
}
