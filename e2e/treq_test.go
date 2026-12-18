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

// Treq special handlers: subsets (parallel queries for translation
// subsets merged into one stream) and with-examples (translations
// enriched with concordance examples from mquery, queried internally
// through APIGuard)

// treq backend requests have the path "/" (the API path is part of
// the backendUrl), mquery requests are under /concordance/
var treqBackend = fb.Match{Path: "/"}

func startTreq(t *testing.T) *harness.Instance {
	t.Helper()
	return harness.Start(t, harness.Options{
		Mode: harness.ModeStreaming,
		Services: []harness.Service{
			{Type: "treq", Conf: map[string]any{
				"concMqueryServicePath": "/service/1/mquery",
				"numExamplesPerWord":    1,
			}},
			{Type: "mquery"},
		},
	})
}

func treqTranslations(words ...string) map[string]any {
	lines := make([]map[string]any, len(words))
	for i, w := range words {
		lines[i] = map[string]any{"freq": "10", "perc": "50.0", "from": "x", "to": w}
	}
	return map[string]any{"sum": 20, "lines": lines}
}

// ----------------------------- subsets ------------------------------

type treqSubsets struct {
	Subsets map[string]struct {
		Sum   int   `json:"sum"`
		Lines []any `json:"lines"`
	} `json:"subsets"`
}

func subsetsTile(tileID int, subsets ...string) harness.TileRequest {
	args := map[string]any{}
	for _, s := range subsets {
		args[s] = map[string]any{"from": "cs", "to": "en", "query": "x", "pkgs[i]": []string{s}}
	}
	body, _ := json.Marshal(args)
	return harness.TileRequest{
		TileID:        tileID,
		URL:           fmt.Sprintf("/service/0/treq/api/v1/subsets?tileId=%d", tileID),
		Method:        http.MethodPost,
		Body:          string(body),
		IsEventSource: true,
	}
}

func pkgMatch(pkg string) fb.Match {
	return fb.Match{Path: "/", Query: map[string]string{"pkgs[i]": pkg}}
}

func TestTreqSubsets(t *testing.T) {
	harness.Describe(t, "treq subsets: a query per subset, the results are merged into the tile stream")
	ag := startTreq(t)

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "all subsets reach the tile in the last event")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(treqBackend, 200, treqTranslations("y", "z")))
		res := ag.Stream(t, subsetsTile(1, "SYNDICATE", "ACQUIS"))
		var data treqSubsets
		requireTileData(t, res, 1, &data)
		assert.Len(t, data.Subsets, 2)
		assert.Equal(t, 20, data.Subsets["ACQUIS"].Sum)
		reqs := ag.Backend.Requests(treqBackend)
		require.Len(t, reqs, 2)
		assert.Equal(t, "x", reqs[0].Query.Get("query"))
		assert.Equal(t, "cs", reqs[0].Query.Get("from"))
	})

	for _, status := range []int{404, 500, 503} {
		t.Run("BackendStatus"+http.StatusText(status), func(t *testing.T) {
			harness.Describe(t, "the treq backend fails with %d -> the tile gets %d", status, status)
			ag.Backend.Reset()
			ag.Backend.AddRule(fb.RespondError(treqBackend, status, "treq failed"))
			res := ag.Stream(t, subsetsTile(1, fmt.Sprintf("S%d", status)))
			assert.Equal(t, status, requireSingleTileError(t, res, 1).Code)
		})
	}

	t.Run("OneSubsetFails", func(t *testing.T) {
		harness.Describe(t, "one subset connection is reset -> the tile gets a single 502 error")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(treqBackend, 200, treqTranslations("y")))
		ag.Backend.AddRule(fb.RespondFault(pkgMatch("BROKEN"), fb.FaultReset))
		res := ag.Stream(t, subsetsTile(1, "OK1", "BROKEN"))
		assert.Equal(t, http.StatusBadGateway, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("AllSubsetsFail", func(t *testing.T) {
		harness.Describe(t, "all subset connections are reset -> the tile gets a single 502 error")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(treqBackend, fb.FaultReset))
		res := ag.Stream(t, subsetsTile(1, "B1", "B2", "B3"))
		assert.Equal(t, http.StatusBadGateway, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("Timeout", func(t *testing.T) {
		harness.Describe(t, "a hanging treq backend -> 504")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(treqBackend, fb.FaultHang))
		res := ag.Stream(t, subsetsTile(1, "HANG"))
		assert.Equal(t, http.StatusGatewayTimeout, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("InvalidBody", func(t *testing.T) {
		harness.Describe(t, "an invalid request body -> 400, the backend is not queried")
		ag.Backend.Reset()
		tile := subsetsTile(1)
		tile.Body = `{"a": "not an object"}`
		res := ag.Stream(t, tile)
		assert.Equal(t, http.StatusBadRequest, requireSingleTileError(t, res, 1).Code)
		assert.Zero(t, ag.Backend.CountRequests(fb.Any()))
	})
}

// --------------------------- with-examples --------------------------

type treqWithExamples struct {
	Sum   int `json:"sum"`
	Lines []struct {
		To struct {
			Word     string `json:"word"`
			Error    string `json:"error"`
			Examples *struct {
				Text []any `json:"text"`
			} `json:"examples"`
		} `json:"to"`
	} `json:"lines"`
}

func withExamplesTile(tileID int, query string) harness.TileRequest {
	return harness.TileRequest{
		TileID: tileID,
		URL: fmt.Sprintf(
			"/service/0/treq/api/v1/with-examples?from=cs&to=en&query=%s&fromCorp=intercorp_cs&toCorp=intercorp_en&tileId=%d",
			query, tileID),
		IsEventSource: true,
	}
}

func concExampleResponse() map[string]any {
	return map[string]any{
		"lines":    []map[string]any{{"text": []map[string]any{{"type": "token", "word": "w", "strong": true}}, "ref": "#1"}},
		"concSize": 1,
	}
}

func TestTreqWithExamples(t *testing.T) {
	harness.Describe(t, "treq with-examples: translations enriched with mquery examples (queried through APIGuard)")
	ag := startTreq(t)

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "each translation gets its examples from mquery")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(treqBackend, 200, treqTranslations("y", "z")))
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/concordance/"), 200, concExampleResponse()))
		res := ag.Stream(t, withExamplesTile(1, "ok"))
		var data treqWithExamples
		requireTileData(t, res, 1, &data)
		require.Len(t, data.Lines, 2, res.String())
		for _, l := range data.Lines {
			assert.Empty(t, l.To.Error)
			if assert.NotNil(t, l.To.Examples) {
				assert.Len(t, l.To.Examples.Text, 1)
			}
		}
		conc := ag.Backend.Requests(fb.PathContains("/concordance/"))
		require.Len(t, conc, 2)
		assert.Contains(t, conc[0].Path, "/concordance/intercorp_cs")
		assert.Contains(t, conc[0].Query.Get("q"), "within intercorp_en:")
	})

	t.Run("ExamplesFail", func(t *testing.T) {
		harness.Describe(t, "mquery fails with 500 -> the translations are kept, each with an error message")
		ag.Backend.Reset()
		// a word not used in other cases (mquery responses are cached)
		ag.Backend.AddRule(fb.RespondJSON(treqBackend, 200, treqTranslations("failing")))
		ag.Backend.AddRule(fb.RespondError(fb.PathContains("/concordance/"), 500, "conc failed"))
		res := ag.Stream(t, withExamplesTile(1, "examplesfail"))
		var data treqWithExamples
		requireTileData(t, res, 1, &data)
		require.Len(t, data.Lines, 1, res.String())
		assert.Contains(t, data.Lines[0].To.Error, "status code 500")
	})

	for _, status := range []int{404, 500, 503} {
		t.Run("BackendStatus"+http.StatusText(status), func(t *testing.T) {
			harness.Describe(t, "the treq backend fails with %d -> the tile gets %d", status, status)
			ag.Backend.Reset()
			ag.Backend.AddRule(fb.RespondError(treqBackend, status, "treq failed"))
			res := ag.Stream(t, withExamplesTile(1, fmt.Sprintf("status%d", status)))
			assert.Equal(t, status, requireSingleTileError(t, res, 1).Code)
		})
	}

	t.Run("BackendReset", func(t *testing.T) {
		harness.Describe(t, "the treq backend connection is reset -> 502")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(treqBackend, fb.FaultReset))
		res := ag.Stream(t, withExamplesTile(1, "reset"))
		assert.Equal(t, http.StatusBadGateway, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("NoTranslations", func(t *testing.T) {
		harness.Describe(t, "no translations -> the tile gets an empty result (some event), mquery is not queried")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(treqBackend, 200, treqTranslations()))
		res := ag.Stream(t, withExamplesTile(1, "empty"))
		require.True(t, res.Closed, res.String())
		assert.NotEmpty(t, res.Named("DataTile-1.0"), "the tile must get some event:\n%s", res)
		assert.Zero(t, ag.Backend.CountRequests(fb.PathContains("/concordance/")))
	})
}
