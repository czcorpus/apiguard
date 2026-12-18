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
	"net/http"
	"testing"

	fb "github.com/czcorpus/apiguard/testkit/fakebackend"
	"github.com/czcorpus/apiguard/testkit/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// WSS special handler collocations-tt: collocations queried for each
// text type one by one, the parts are merged into the tile stream

func collocationsTTTile(tileID int, word string, textTypes ...string) harness.TileRequest {
	body, _ := json.Marshal(map[string]any{
		"tileId":    tileID,
		"textTypes": textTypes,
		"dataset":   "syn_v4",
		"word":      word,
		"pos":       "N",
		"limit":     10,
	})
	return harness.TileRequest{
		TileID:        tileID,
		URL:           "/service/0/wss/collocations-tt",
		Method:        http.MethodPost,
		Body:          string(body),
		ContentType:   "application/json",
		IsEventSource: true,
	}
}

func collocationsPart(collocate string) map[string]any {
	return map[string]any{
		"items": []map[string]any{{
			"searchMatch": map[string]any{"value": "x", "pos": "N"},
			"collocate":   map[string]any{"value": collocate, "pos": "A"},
			"deprel":      "amod",
			"logDice":     10.5,
		}},
	}
}

type collocationsTT struct {
	Parts map[string]struct {
		Items []any  `json:"items"`
		Error string `json:"error"`
	} `json:"parts"`
	Error string `json:"error"`
}

func ttMatch(tt string) fb.Match {
	return fb.Match{PathContains: "/collocations/", Query: map[string]string{"tt": tt}}
}

func TestWSSCollocationsTT(t *testing.T) {
	harness.Describe(t, "wss collocations-tt: a query per text type, the parts are merged into the tile stream")
	ag := harness.Start(t, harness.Options{
		Mode:     harness.ModeStreaming,
		Services: []harness.Service{{Type: "wss"}},
	})

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "all text types reach the tile in the last event")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/collocations/"), 200, collocationsPart("y")))
		res := ag.Stream(t, collocationsTTTile(1, "ok", "fiction", "news"))
		var data collocationsTT
		requireTileData(t, res, 1, &data)
		assert.Len(t, data.Parts, 2, res.String())
		assert.Empty(t, data.Error)
		reqs := ag.Backend.Requests(fb.PathContains("/collocations/"))
		require.Len(t, reqs, 2)
		assert.Contains(t, reqs[0].Path, "/dataset/syn_v4/collocations/ok/N")
		assert.Equal(t, "10", reqs[0].Query.Get("limit"))
	})

	t.Run("Cached", func(t *testing.T) {
		harness.Describe(t, "a repeated request is served from the cache")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/collocations/"), 200, collocationsPart("y")))
		ag.Stream(t, collocationsTTTile(1, "cached", "fiction"))
		res := ag.Stream(t, collocationsTTTile(1, "cached", "fiction"))
		var data collocationsTT
		requireTileData(t, res, 1, &data)
		assert.Len(t, data.Parts, 1, res.String())
		assert.Equal(t, 1, ag.Backend.CountRequests(fb.Any()))
	})

	for _, status := range []int{404, 500, 503} {
		t.Run("PartStatus"+http.StatusText(status), func(t *testing.T) {
			harness.Describe(t, "a text type query fails with %d -> the tile gets %d", status, status)
			ag.Backend.Reset()
			ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/collocations/"), 200, collocationsPart("y")))
			ag.Backend.AddRule(fb.RespondError(ttMatch("broken"), status, "part failed"))
			res := ag.Stream(t, collocationsTTTile(1, "status"+http.StatusText(status), "fiction", "broken"))
			assert.Equal(t, status, requireSingleTileError(t, res, 1).Code)
		})
	}

	t.Run("ErrorNotCached", func(t *testing.T) {
		harness.Describe(t, "a response with a failed text type is not cached")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondError(fb.PathContains("/collocations/"), 500, "part failed"))
		ag.Stream(t, collocationsTTTile(1, "nocache", "fiction"))
		ag.Stream(t, collocationsTTTile(1, "nocache", "fiction"))
		assert.Equal(t, 2, ag.Backend.CountRequests(fb.Any()))
	})

	t.Run("PartReset", func(t *testing.T) {
		harness.Describe(t, "a text type connection is reset -> the tile gets 502")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/collocations/"), 200, collocationsPart("y")))
		ag.Backend.AddRule(fb.RespondFault(ttMatch("broken"), fb.FaultReset))
		res := ag.Stream(t, collocationsTTTile(1, "reset", "fiction", "broken"))
		assert.Equal(t, http.StatusBadGateway, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("Timeout", func(t *testing.T) {
		harness.Describe(t, "a hanging text type query -> the tile gets 504")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(fb.PathContains("/collocations/"), fb.FaultHang))
		res := ag.Stream(t, collocationsTTTile(1, "hang", "fiction"))
		assert.Equal(t, http.StatusGatewayTimeout, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("InvalidBody", func(t *testing.T) {
		harness.Describe(t, "an invalid request body -> 400, the backend is not queried")
		ag.Backend.Reset()
		tile := collocationsTTTile(1, "x")
		tile.Body = "{invalid"
		res := ag.Stream(t, tile)
		assert.Equal(t, http.StatusBadRequest, requireSingleTileError(t, res, 1).Code)
		assert.Zero(t, ag.Backend.CountRequests(fb.Any()))
	})
}
