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
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	fb "github.com/czcorpus/apiguard/testkit/fakebackend"
	"github.com/czcorpus/apiguard/testkit/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenarios for the MQuery service in the "streaming" operation mode
// (i.e. requests are packed into a WaG data stream)

func freqTile(tileID int, path string) harness.TileRequest {
	return harness.TileRequest{TileID: tileID, URL: "/service/0/mquery" + path}
}

func TestMQueryStreamSuccess(t *testing.T) {
	harness.Describe(t, "stream: backend data reach the tile")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondJSON(
		fb.Match{Path: "/freqs/syn2025"}, http.StatusOK, map[string]any{"concSize": 10}))

	res := ag.Stream(t, freqTile(1, "/freqs/syn2025?q=x"))
	require.True(t, res.Closed, res.String())
	var data map[string]any
	requireTileData(t, res, 1, &data)
	assert.Equal(t, float64(10), data["concSize"])
}

func TestMQueryStreamPassesBackendErrorStatus(t *testing.T) {
	harness.Describe(t, "stream: an error status of the backend reaches the tile as {\"error\", \"code\"}")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	for _, status := range []int{400, 404, 422, 429, 500, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			path := fmt.Sprintf("/freqs/err%d", status)
			ag.Backend.AddRule(fb.RespondError(fb.Match{Path: path}, status, "backend failure"))
			res := ag.Stream(t, freqTile(1, path))
			te := requireSingleTileError(t, res, 1)
			assert.Equal(t, status, te.Code)
			assert.Equal(t, "backend failure", te.Error)
		})
	}
}

func TestMQueryStreamNonJSONErrorBodies(t *testing.T) {
	harness.Describe(t, "stream: a non-JSON error body (text, HTML, empty) becomes a readable tile error")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	cases := []struct {
		name string
		body string
		want string
	}{
		{"plainText", "Service temporarily down", "Service temporarily down"},
		{"html", "<html><body><h1>502 Bad Gateway</h1></body></html>", http.StatusText(http.StatusBadGateway)},
		{"empty", "", http.StatusText(http.StatusBadGateway)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := "/freqs/" + c.name
			ag.Backend.AddRule(fb.Respond(fb.Match{Path: path}, http.StatusBadGateway, c.body))
			res := ag.Stream(t, freqTile(1, path))
			te := requireSingleTileError(t, res, 1)
			assert.Equal(t, http.StatusBadGateway, te.Code)
			assert.Equal(t, c.want, te.Error)
		})
	}
}

func TestMQueryStreamNetworkFaults(t *testing.T) {
	harness.Describe(t, "stream: no backend response -> tile error 502 (unavailable, reset) or 504 (timeout)")
	for _, nf := range networkFaults {
		t.Run(nf.name, func(t *testing.T) {
			harness.Describe(t, "expected tile error code %d", nf.status)
			var conf map[string]any
			if nf.name == "unavailable" {
				conf = map[string]any{"backendUrl": "http://127.0.0.1:1"}
			}
			ag := startMQuery(t, harness.ModeStreaming, conf)
			nf.setup(ag)
			res := ag.Stream(t, freqTile(1, "/freqs/syn2025?q=x"))
			require.True(t, res.Closed, res.String())
			te := requireSingleTileError(t, res, 1)
			assert.Equal(t, nf.status, te.Code)
		})
	}
}

func TestMQueryStreamMixedTiles(t *testing.T) {
	harness.Describe(t, "stream: a failing tile does not affect other (fast or slow) tiles")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondJSON(fb.Match{Path: "/freqs/ok"}, http.StatusOK, map[string]any{"concSize": 1}))
	ag.Backend.AddRule(fb.RespondError(fb.Match{Path: "/freqs/failing"}, 500, "failed"))
	ag.Backend.AddRule(fb.Rule{
		Match:  fb.Match{Path: "/freqs/slow"},
		Action: fb.Action{DelayMs: 500, JSON: map[string]any{"concSize": 2}},
	})

	res := ag.Stream(t,
		freqTile(1, "/freqs/ok"),
		freqTile(2, "/freqs/failing"),
		freqTile(3, "/freqs/slow"),
	)
	require.True(t, res.Closed, res.String())
	requireTileData(t, res, 1, nil)
	assert.Equal(t, 500, requireSingleTileError(t, res, 2).Code)
	requireTileData(t, res, 3, nil)
}

// A tile reading data of another tile (otherTileId) gets no events
// of its own: WaG passes the data of the source tile to it.
func TestMQueryStreamDependentTile(t *testing.T) {
	harness.Describe(t, "stream: a dependent tile (otherTileId) gets no own events and causes no backend request")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondJSON(fb.Match{Path: "/freqs/syn2025"}, http.StatusOK, map[string]any{"concSize": 7}))
	other := 1
	res := ag.Stream(t,
		freqTile(1, "/freqs/syn2025"),
		harness.TileRequest{TileID: 2, OtherTileID: &other},
	)
	requireTileData(t, res, 1, nil)
	assert.Empty(t, res.Tile(2, 0), res.String())
	assert.Equal(t, 1, ag.Backend.CountRequests(fb.Match{Path: "/freqs/syn2025"}))
}

// Requests are grouped by tiles (not by URLs), so two tiles with the same
// URL query the backend twice and each of them gets its own response.
func TestMQueryStreamSameURLForTwoTiles(t *testing.T) {
	harness.Describe(t, "stream: two tiles with the same URL query the backend separately, each gets its error")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondError(fb.Match{Path: "/freqs/syn2025"}, 503, "down"))
	res := ag.Stream(t,
		freqTile(1, "/freqs/syn2025?q=x"),
		freqTile(2, "/freqs/syn2025?q=x"),
	)
	assert.Equal(t, 503, requireSingleTileError(t, res, 1).Code)
	assert.Equal(t, 503, requireSingleTileError(t, res, 2).Code)
	assert.Equal(t, 2, ag.Backend.CountRequests(fb.Match{Path: "/freqs/syn2025"}))
}

// ---- merge-freqs (a service merging multiple backend responses) ----

func mergeFreqsTile(tileID int, paths ...string) harness.TileRequest {
	urls := make([]string, len(paths))
	for i, p := range paths {
		urls[i] = "/service/0/mquery" + p
	}
	body, _ := json.Marshal(map[string]any{"urls": urls})
	return harness.TileRequest{
		TileID: tileID,
		URL:    "/service/0/mquery/merge-freqs",
		Method: http.MethodPost,
		Body:   string(body),
	}
}

func freqPart(concSize int) map[string]any {
	return map[string]any{
		"concSize":   concSize,
		"corpusSize": 1000,
		"freqs":      []map[string]any{{"word": "x", "freq": concSize, "base": 1000, "ipm": 1.0}},
		"fcrit":      "lemma 0",
	}
}

func TestMQueryMergeFreqsSuccess(t *testing.T) {
	harness.Describe(t, "merge-freqs: parts from multiple backend requests are merged")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondJSON(fb.Match{Path: "/freqs/a"}, http.StatusOK, freqPart(1)))
	ag.Backend.AddRule(fb.RespondJSON(fb.Match{Path: "/freqs/b"}, http.StatusOK, freqPart(2)))

	res := ag.Stream(t, mergeFreqsTile(1, "/freqs/a", "/freqs/b"))
	var data struct {
		Parts []map[string]any `json:"parts"`
		Error string           `json:"error"`
	}
	requireTileData(t, res, 1, &data)
	assert.Len(t, data.Parts, 2)
	assert.Empty(t, data.Error)
}

func TestMQueryMergeFreqsPassesPartStatus(t *testing.T) {
	harness.Describe(t, "merge-freqs: the status of a failed part reaches the tile")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	for _, status := range []int{404, 422, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			okPath := fmt.Sprintf("/freqs/ok%d", status)
			errPath := fmt.Sprintf("/freqs/err%d", status)
			ag.Backend.AddRule(fb.RespondJSON(fb.Match{Path: okPath}, http.StatusOK, freqPart(1)))
			ag.Backend.AddRule(fb.RespondError(fb.Match{Path: errPath}, status, "part failed"))

			res := ag.Stream(t, mergeFreqsTile(1, okPath, errPath))
			te := requireSingleTileError(t, res, 1)
			assert.Equal(t, status, te.Code)
			assert.Contains(t, te.Error, "part failed")
		})
	}
}

func TestMQueryMergeFreqsBackendUnavailable(t *testing.T) {
	harness.Describe(t, "merge-freqs: an unavailable backend -> tile error 502")
	ag := startMQuery(t, harness.ModeStreaming, map[string]any{"backendUrl": "http://127.0.0.1:1"})
	res := ag.Stream(t, mergeFreqsTile(1, "/freqs/a"))
	assert.Equal(t, http.StatusBadGateway, requireSingleTileError(t, res, 1).Code)
}

func TestMQueryMergeFreqsErrorIsNotCached(t *testing.T) {
	harness.Describe(t, "merge-freqs: a failed merge is not cached, a retry asks the backend again")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	r := fb.RespondError(fb.Match{Path: "/freqs/a"}, 500, "failed")
	r.Times = 1
	ag.Backend.AddRule(fb.RespondJSON(fb.Match{Path: "/freqs/a"}, http.StatusOK, freqPart(1)))
	ag.Backend.AddRule(r)

	res := ag.Stream(t, mergeFreqsTile(1, "/freqs/a"))
	assert.Equal(t, 500, requireSingleTileError(t, res, 1).Code)
	res = ag.Stream(t, mergeFreqsTile(1, "/freqs/a"))
	requireTileData(t, res, 1, nil)
	assert.Equal(t, 2, ag.Backend.CountRequests(fb.Match{Path: "/freqs/a"}))
}

// ---- freqs-by-year-streamed (the backend itself responds with EventSource) ----

func timeDistTile(tileID int, corpus string) harness.TileRequest {
	return harness.TileRequest{
		TileID:        tileID,
		URL:           fmt.Sprintf("/service/0/mquery/freqs-by-year-streamed/%s?q=x&event=DataTile-%d.0", corpus, tileID),
		IsEventSource: true,
	}
}

func timeDistChunk(tileID, chunk, total int) fb.SSEEvent {
	return fb.SSEEvent{
		Event: fmt.Sprintf("DataTile-%d.0", tileID),
		JSON: map[string]any{
			"entries":     freqPart(chunk),
			"chunkNum":    chunk,
			"totalChunks": total,
		},
	}
}

func TestMQueryTimeDistStreamSuccess(t *testing.T) {
	harness.Describe(t, "freqs-by-year-streamed: all chunks of the backend EventSource reach the tile")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondSSE(
		fb.PathContains("freqs-by-year-streamed"),
		timeDistChunk(1, 1, 2),
		timeDistChunk(1, 2, 2),
	))
	res := ag.Stream(t, timeDistTile(1, "syn2025"))
	require.True(t, res.Closed, res.String())
	assert.Len(t, res.Tile(1, 0), 2, res.String())
	assert.Empty(t, res.TileErrors(1, 0))
}

func TestMQueryTimeDistStreamErrorFrameIsNotCached(t *testing.T) {
	harness.Describe(t, "freqs-by-year-streamed: a stream with an error frame (status 200) is not cached")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	// MQuery reports errors of an opened stream in data with the status 200
	r := fb.RespondSSE(
		fb.PathContains("freqs-by-year-streamed"),
		fb.SSEEvent{Event: "DataTile-1.0", JSON: map[string]any{"error": "CorpInfoNotFound"}},
	)
	r.Times = 1
	ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("freqs-by-year-streamed"), timeDistChunk(1, 1, 1)))
	ag.Backend.AddRule(r)

	res := ag.Stream(t, timeDistTile(1, "syn2025"))
	assert.Len(t, res.TileErrors(1, 0), 1, res.String())
	res = ag.Stream(t, timeDistTile(1, "syn2025"))
	assert.Empty(t, res.TileErrors(1, 0), res.String())
	assert.Equal(t, 2, ag.Backend.CountRequests(fb.PathContains("freqs-by-year-streamed")))
}

func TestMQueryTimeDistStreamErrorStatusIsReportedOnce(t *testing.T) {
	harness.Describe(t, "freqs-by-year-streamed: an error status of the backend is reported to the tile exactly once")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondError(fb.PathContains("freqs-by-year-streamed"), 422, "invalid attribute"))
	res := ag.Stream(t, timeDistTile(1, "syn2025"))
	te := requireSingleTileError(t, res, 1)
	assert.Equal(t, 422, te.Code)
	assert.Equal(t, "invalid attribute", te.Error)
}

func TestMQueryTimeDistStreamBrokenMidway(t *testing.T) {
	harness.Describe(t, "freqs-by-year-streamed: a stream broken midway finishes the data stream and is not cached")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.Rule{
		Match: fb.PathContains("freqs-by-year-streamed"),
		Action: fb.Action{SSE: &fb.SSE{
			Events: []fb.SSEEvent{timeDistChunk(1, 1, 3)},
			Then:   "reset",
		}},
	})
	res := ag.Stream(t, timeDistTile(1, "syn2025"))
	require.True(t, res.Closed, res.String())
	// the broken stream must not be cached
	ag.Stream(t, timeDistTile(1, "syn2025"))
	assert.Equal(t, 2, ag.Backend.CountRequests(fb.PathContains("freqs-by-year-streamed")))
}

// ---- merge-freqs-by-year-streamed (merging multiple backend streams) ----

func mergeTimeDistTile(tileID int, corpora ...string) harness.TileRequest {
	cs := make([]map[string]any, len(corpora))
	for i, c := range corpora {
		cs[i] = map[string]any{"corpname": c, "q": "[lemma=\"x\"]", "attr": "doc.pubyear", "fcrit": "doc.pubyear 0"}
	}
	body, _ := json.Marshal(map[string]any{
		"maxItems": 100,
		"event":    fmt.Sprintf("DataTile-%d.0", tileID),
		"corpora":  cs,
	})
	return harness.TileRequest{
		TileID:        tileID,
		URL:           "/service/0/mquery/merge-freqs-by-year-streamed",
		Method:        http.MethodPost,
		Body:          string(body),
		IsEventSource: true,
	}
}

type mergedTimeDist struct {
	Error string `json:"error"`
	Code  int    `json:"code"`
	Parts []struct {
		Corpname string `json:"corpname"`
		Error    string `json:"error"`
		Code     int    `json:"code"`
	} `json:"parts"`
}

func lastMergedTimeDist(t *testing.T, res *harness.StreamResult, tileID int) mergedTimeDist {
	t.Helper()
	evts := res.Tile(tileID, 0)
	require.NotEmpty(t, evts, res.String())
	var ans mergedTimeDist
	require.NoError(t, evts[len(evts)-1].JSON(&ans), evts[len(evts)-1].Data)
	return ans
}

func TestMQueryMergeTimeDistSuccess(t *testing.T) {
	harness.Describe(t, "merge-freqs-by-year-streamed: streams of multiple corpora are merged")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("freqs-by-year-streamed"), timeDistChunk(1, 1, 1)))
	res := ag.Stream(t, mergeTimeDistTile(1, "a", "b"))
	data := lastMergedTimeDist(t, res, 1)
	assert.Empty(t, data.Error)
	assert.Len(t, data.Parts, 2)
}

func TestMQueryMergeTimeDistPassesStatus(t *testing.T) {
	harness.Describe(t, "merge-freqs-by-year-streamed: a failed corpus reports its status in the merged data")
	cases := []struct {
		name   string
		rule   fb.Rule
		status int
	}{
		{
			name:   "backendErrorResponse",
			rule:   fb.RespondError(fb.PathContains("freqs-by-year-streamed/b"), 404, "corpus not found"),
			status: 404,
		},
		{
			name: "errorInOpenedStream",
			rule: fb.RespondSSE(
				fb.PathContains("freqs-by-year-streamed/b"),
				fb.SSEEvent{JSON: map[string]any{"error": "CorpInfoNotFound"}},
			),
			status: 500,
		},
		{
			name:   "connectionReset",
			rule:   fb.RespondFault(fb.PathContains("freqs-by-year-streamed/b"), fb.FaultReset),
			status: 502,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			harness.Describe(t, "expected code %d", c.status)
			ag := startMQuery(t, harness.ModeStreaming, nil)
			ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("freqs-by-year-streamed"), timeDistChunk(1, 1, 1)))
			ag.Backend.AddRule(c.rule)
			res := ag.Stream(t, mergeTimeDistTile(1, "a", "b"))
			data := lastMergedTimeDist(t, res, 1)
			assert.NotEmpty(t, data.Error, res.String())
			assert.Equal(t, c.status, data.Code, res.String())
		})
	}
}
