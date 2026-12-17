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

//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	fb "github.com/czcorpus/apiguard/testkit/fakebackend"
	"github.com/czcorpus/apiguard/testkit/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenarios for the WaG data streaming itself (independent of a concrete service)

func TestStreamUnknownID(t *testing.T) {
	harness.Describe(t, "wagstream: reading an unknown stream -> StreamError with 404")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res := ag.ReadStream(ctx, "a-nonexisting-stream")
	evts := res.Named("StreamError")
	require.Len(t, evts, 1, res.String())
	var te harness.TileError
	require.NoError(t, evts[0].JSON(&te))
	assert.Equal(t, http.StatusNotFound, te.Code)
}

func TestStreamInvalidRequestBody(t *testing.T) {
	harness.Describe(t, "wagstream: an invalid stream definition is rejected")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	resp := ag.Do(t, http.MethodPut, "/wag/stream", "{invalid")
	assert.GreaterOrEqual(t, resp.Status, 400, string(resp.Body))
}

func TestStreamEmptyURL(t *testing.T) {
	harness.Describe(t, "wagstream: a tile without URL gets an empty response, the backend is not asked")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	res := ag.Stream(t, harness.TileRequest{TileID: 1, URL: ""})
	evts := res.Tile(1, 0)
	require.Len(t, evts, 1, res.String())
	assert.Equal(t, "null", evts[0].Data)
	assert.Zero(t, ag.Backend.CountRequests(fb.Any()))
}

func TestStreamBase64Result(t *testing.T) {
	harness.Describe(t, "wagstream: base64EncodeResult encodes data (e.g. HTML) losslessly")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	html := "<html><body>line 1\n\nline 2</body></html>"
	ag.Backend.AddRule(fb.Respond(fb.Match{Path: "/html-data"}, http.StatusOK, html))
	req := freqTile(1, "/html-data")
	req.Base64EncodeResult = true
	req.ContentType = "text/html"
	res := ag.Stream(t, req)
	evts := res.Tile(1, 0)
	require.Len(t, evts, 1, res.String())
	data, err := evts[0].Decoded()
	require.NoError(t, err)
	assert.Equal(t, html, data)
}

func TestStreamBase64ResultError(t *testing.T) {
	harness.Describe(t, "wagstream: errors are never base64 encoded")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.Respond(fb.Match{Path: "/html-data"}, http.StatusInternalServerError, "<html>failed</html>"))
	req := freqTile(1, "/html-data")
	req.Base64EncodeResult = true
	res := ag.Stream(t, req)
	// errors are never base64 encoded
	assert.Equal(t, 500, requireSingleTileError(t, res, 1).Code)
}

// Once the client disconnects, APIGuard must cancel pending backend requests
func TestStreamClientDisconnectCancelsBackendRequests(t *testing.T) {
	harness.Describe(t, "wagstream: a client disconnect cancels pending backend requests (no ERR in log)")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondFault(fb.Match{Path: "/freqs/slow"}, fb.FaultHang))
	ag.Backend.AddRule(fb.Rule{
		Match:  fb.PathContains("freqs-by-year-streamed"),
		Action: fb.Action{SSE: &fb.SSE{Events: []fb.SSEEvent{timeDistChunk(2, 1, 10)}, Then: "hang"}},
	})
	id := ag.CreateStream(t, freqTile(1, "/freqs/slow"), timeDistTile(2, "syn2025"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *harness.StreamResult)
	go func() {
		done <- ag.ReadStream(ctx, id)
	}()
	require.Eventually(t, func() bool {
		return ag.Backend.CountRequests(fb.Any()) == 2
	}, 5*time.Second, 20*time.Millisecond)
	cancel()
	<-done

	reqs, ok := ag.Backend.WaitForRequests(fb.Any(), 2, 5*time.Second)
	require.True(t, ok, "backend requests were not cancelled: %v", reqs)
	for _, r := range reqs {
		assert.True(t, r.Cancelled, r.String())
	}
	// cancelled requests are not backend errors
	assert.False(t, ag.LogContains(`"level":"error"`, "streaming backend error"))
}

func TestStreamRateLimiting(t *testing.T) {
	harness.Describe(t, "wagstream: requests over the limit get 429, the rest reach the backend")
	ag := startMQuery(t, harness.ModeStreaming, map[string]any{
		"limits": []map[string]any{
			{"reqPerTimeThreshold": 1, "reqCheckingIntervalSecs": 30, "burstLimit": 2},
		},
	})
	tiles := make([]harness.TileRequest, 6)
	for i := range tiles {
		tiles[i] = freqTile(i+1, fmt.Sprintf("/freqs/c%d", i))
	}
	res := ag.Stream(t, tiles...)
	require.True(t, res.Closed, res.String())
	var limited, ok int
	for i := range tiles {
		errs := res.TileErrors(i+1, 0)
		if len(errs) == 0 {
			ok++
			continue
		}
		require.Len(t, errs, 1, res.String())
		assert.Equal(t, http.StatusTooManyRequests, errs[0].Code, res.String())
		limited++
	}
	assert.Greater(t, limited, 0, res.String())
	assert.Greater(t, ok, 0, res.String())
	assert.Equal(t, ok, ag.Backend.CountRequests(fb.Any()))
}
