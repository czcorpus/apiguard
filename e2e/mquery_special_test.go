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

// Special mquery handlers: speeches, time-dist-word,
// merge-time-dist-word and multi-colloc-extended (merge-freqs and
// merge-freqs-by-year-streamed are in mquery_stream_test.go)

// ---------------------------- speeches ------------------------------

const speechesURL = "/service/0/mquery/speeches?corpname=syn2025&query=x&leftCtx=5&rightCtx=7&struct=sp"

func speechesConcordance(refs ...string) map[string]any {
	lines := make([]map[string]any, len(refs))
	for i, ref := range refs {
		lines[i] = map[string]any{
			"ref": ref,
			"text": []map[string]any{
				{"type": "token", "word": "a", "strong": false},
				{"type": "token", "word": "x", "strong": true},
				{"type": "token", "word": "y", "strong": true},
			},
		}
	}
	return map[string]any{"lines": lines, "concSize": len(refs), "resultType": "conc"}
}

func TestMQuerySpeeches(t *testing.T) {
	harness.Describe(t, "speeches: a random concordance line is expanded by token-context")
	ag := startMQuery(t, harness.ModeProxy, nil)

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "concordance -> token-context of the found line, the client gets the context")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/concordance/"), 200, speechesConcordance("#123")))
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/token-context/"), 200, map[string]any{"text": "speech context"}))
		resp := ag.Get(t, speechesURL)
		require.Equal(t, http.StatusOK, resp.Status, string(resp.Body))
		assert.Contains(t, string(resp.Body), "speech context")

		conc := ag.Backend.Requests(fb.PathContains("/concordance/"))
		require.Len(t, conc, 1)
		assert.Contains(t, conc[0].Path, "/concordance/syn2025")
		assert.Equal(t, "x", conc[0].Query.Get("q"))
		ctx := ag.Backend.Requests(fb.PathContains("/token-context/"))
		require.Len(t, ctx, 1)
		assert.Contains(t, ctx[0].Path, "/token-context/syn2025")
		assert.Equal(t, "123", ctx[0].Query.Get("idx"))
		assert.Equal(t, "2", ctx[0].Query.Get("kwicLen"), "number of strong tokens")
		assert.Equal(t, "5", ctx[0].Query.Get("leftCtx"))
		assert.Equal(t, "7", ctx[0].Query.Get("rightCtx"))
		assert.Equal(t, "sp", ctx[0].Query.Get("struct"))
	})

	t.Run("NoLines", func(t *testing.T) {
		harness.Describe(t, "an empty concordance -> 404")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/concordance/"), 200, speechesConcordance()))
		resp := ag.Get(t, speechesURL)
		assert.Equal(t, http.StatusNotFound, resp.Status, string(resp.Body))
		assert.Zero(t, ag.Backend.CountRequests(fb.PathContains("/token-context/")))
	})

	t.Run("InvalidArgs", func(t *testing.T) {
		harness.Describe(t, "an invalid leftCtx -> 400, the backend is not queried")
		ag.Backend.Reset()
		resp := ag.Get(t, "/service/0/mquery/speeches?corpname=syn2025&query=x&leftCtx=foo")
		assert.Equal(t, http.StatusBadRequest, resp.Status, string(resp.Body))
		assert.Zero(t, ag.Backend.CountRequests(fb.Any()))
	})

	for _, status := range []int{404, 500, 503} {
		t.Run("ConcordanceStatus"+http.StatusText(status), func(t *testing.T) {
			harness.Describe(t, "concordance fails with %d -> %d", status, status)
			ag.Backend.Reset()
			ag.Backend.AddRule(fb.RespondError(fb.PathContains("/concordance/"), status, "conc failed"))
			resp := ag.Get(t, speechesURL)
			assert.Equal(t, status, resp.Status, string(resp.Body))
			assert.Contains(t, string(resp.Body), "conc failed")
		})
	}

	t.Run("ConcordanceErrorWithStatus200", func(t *testing.T) {
		harness.Describe(t, "concordance returns 200 with an error in the body -> an error status (not 200)")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/concordance/"), 200, map[string]any{"error": "conc failed"}))
		resp := ag.Get(t, speechesURL)
		assert.GreaterOrEqual(t, resp.Status, 400, string(resp.Body))
		assert.Contains(t, string(resp.Body), "conc failed")
	})

	t.Run("TokenContextStatus", func(t *testing.T) {
		harness.Describe(t, "token-context fails with 503 -> 503")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/concordance/"), 200, speechesConcordance("#1")))
		ag.Backend.AddRule(fb.RespondError(fb.PathContains("/token-context/"), 503, "ctx failed"))
		resp := ag.Get(t, speechesURL)
		assert.Equal(t, http.StatusServiceUnavailable, resp.Status, string(resp.Body))
		assert.Contains(t, string(resp.Body), "ctx failed")
	})

	t.Run("ConcordanceReset", func(t *testing.T) {
		harness.Describe(t, "concordance connection reset -> 502")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(fb.PathContains("/concordance/"), fb.FaultReset))
		resp := ag.Get(t, speechesURL)
		assert.Equal(t, http.StatusBadGateway, resp.Status, string(resp.Body))
	})

	t.Run("Streaming", func(t *testing.T) {
		harness.Describe(t, "streaming mode: the data and an error status reach the tile")
		sag := startMQuery(t, harness.ModeStreaming, nil)
		sag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/concordance/"), 200, speechesConcordance("#1")))
		sag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/token-context/"), 200, map[string]any{"text": "speech context"}))
		res := sag.Stream(t, harness.TileRequest{TileID: 1, URL: speechesURL})
		requireTileData(t, res, 1, nil)
		assert.Contains(t, res.Tile(1, 0)[0].Data, "speech context")

		sag.Backend.AddRule(fb.RespondError(fb.PathContains("/concordance/"), 503, "conc failed"))
		res = sag.Stream(t, harness.TileRequest{TileID: 1, URL: speechesURL + "&x=2"})
		assert.Equal(t, http.StatusServiceUnavailable, requireSingleTileError(t, res, 1).Code)
	})
}

// -------------------------- time-dist-word --------------------------

func lemmaFreqs(lemmas ...string) map[string]any {
	items := make([]map[string]any, len(lemmas))
	for i, l := range lemmas {
		items[i] = map[string]any{"word": l, "freq": 100 - i, "base": 1000, "ipm": 10}
	}
	return map[string]any{"freqs": items}
}

func timeDistWordTile(tileID int) harness.TileRequest {
	return harness.TileRequest{
		TileID:        tileID,
		URL:           "/service/0/mquery/time-dist-word?corpname=syn2025&q=x&attr=doc.pubyear&event=DataTile-1.0",
		IsEventSource: true,
	}
}

// note: the time distribution stream is cached by the query (i.e. by
// the found lemma) - each case needs its own lemma

func TestMQueryTimeDistWord(t *testing.T) {
	harness.Describe(t, "time-dist-word: the most frequent lemma is found first, then the time distribution is streamed")
	ag := startMQuery(t, harness.ModeStreaming, nil)

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "the stream is queried with the most frequent lemma")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/freqs/"), 200, lemmaFreqs("lemma1", "lemma2")))
		ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("freqs-by-year-streamed"), timeDistChunk(1, 1, 1)))
		res := ag.Stream(t, timeDistWordTile(1))
		requireTileData(t, res, 1, nil)
		reqs := ag.Backend.Requests(fb.PathContains("freqs-by-year-streamed"))
		require.Len(t, reqs, 1)
		assert.Equal(t, `[lemma="lemma1"]`, reqs[0].Query.Get("q"))
	})

	t.Run("NoLemma", func(t *testing.T) {
		harness.Describe(t, "no lemma found -> the original query is used")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/freqs/"), 200, lemmaFreqs()))
		ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("freqs-by-year-streamed"), timeDistChunk(1, 1, 1)))
		res := ag.Stream(t, timeDistWordTile(1))
		requireTileData(t, res, 1, nil)
		reqs := ag.Backend.Requests(fb.PathContains("freqs-by-year-streamed"))
		require.Len(t, reqs, 1)
		assert.Equal(t, "x", reqs[0].Query.Get("q"))
	})

	for _, status := range []int{404, 500, 503} {
		t.Run("LemmaStatus"+http.StatusText(status), func(t *testing.T) {
			harness.Describe(t, "the lemma query fails with %d -> %d, the stream is not queried", status, status)
			ag.Backend.Reset()
			ag.Backend.AddRule(fb.RespondError(fb.PathContains("/freqs/"), status, "lemma failed"))
			res := ag.Stream(t, timeDistWordTile(1))
			assert.Equal(t, status, requireSingleTileError(t, res, 1).Code)
			assert.Zero(t, ag.Backend.CountRequests(fb.PathContains("freqs-by-year-streamed")))
		})
	}

	t.Run("StreamStatus", func(t *testing.T) {
		harness.Describe(t, "the time distribution stream fails with 503 -> 503")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/freqs/"), 200, lemmaFreqs("lemma503")))
		ag.Backend.AddRule(fb.RespondError(fb.PathContains("freqs-by-year-streamed"), 503, "stream failed"))
		res := ag.Stream(t, timeDistWordTile(1))
		assert.Equal(t, http.StatusServiceUnavailable, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("StreamUnavailable", func(t *testing.T) {
		harness.Describe(t, "the time distribution stream connection is reset -> 502")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/freqs/"), 200, lemmaFreqs("lemmaReset")))
		ag.Backend.AddRule(fb.RespondFault(fb.PathContains("freqs-by-year-streamed"), fb.FaultReset))
		res := ag.Stream(t, timeDistWordTile(1))
		assert.Equal(t, http.StatusBadGateway, requireSingleTileError(t, res, 1).Code)
	})
}

// ----------------------- merge-time-dist-word -----------------------

func TestMQueryMergeTimeDistWord(t *testing.T) {
	harness.Describe(t, "merge-time-dist-word: a lemma is found for each corpus, the streams are merged")
	ag := startMQuery(t, harness.ModeStreaming, nil)
	tile := mergeTimeDistTile(1, "syn2020", "syn2025")
	tile.URL = "/service/0/mquery/merge-time-dist-word"

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "each corpus stream is queried with its own most frequent lemma")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/freqs/syn2020"), 200, lemmaFreqs("lemmaA")))
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/freqs/syn2025"), 200, lemmaFreqs("lemmaB")))
		ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("freqs-by-year-streamed"), timeDistChunk(1, 1, 1)))
		res := ag.Stream(t, tile)
		last := lastMergedTimeDist(t, res, 1)
		assert.Empty(t, last.Error)
		qs := map[string]string{}
		for _, r := range ag.Backend.Requests(fb.PathContains("freqs-by-year-streamed")) {
			qs[r.Path] = r.Query.Get("q")
		}
		assert.Len(t, qs, 2, ag.Backend.Requests(fb.Any()))
		for p, q := range qs {
			if assert.Contains(t, []string{`[lemma="lemmaA"]`, `[lemma="lemmaB"]`}, q) {
				if q == `[lemma="lemmaA"]` {
					assert.Contains(t, p, "syn2020")
				} else {
					assert.Contains(t, p, "syn2025")
				}
			}
		}
	})

	t.Run("LemmaStatus", func(t *testing.T) {
		harness.Describe(t, "the lemma query of one corpus fails with 503 -> the tile gets 503")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/freqs/syn2020"), 200, lemmaFreqs("lemmaA")))
		ag.Backend.AddRule(fb.RespondError(fb.PathContains("/freqs/syn2025"), 503, "lemma failed"))
		ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("freqs-by-year-streamed"), timeDistChunk(1, 1, 1)))
		res := ag.Stream(t, tile)
		require.True(t, res.Closed, res.String())
		errs := res.TileErrors(1, 0)
		if len(errs) > 0 {
			assert.Equal(t, http.StatusServiceUnavailable, errs[0].Code, res.String())
			return
		}
		last := lastMergedTimeDist(t, res, 1)
		assert.NotEmpty(t, last.Error, res.String())
		assert.Equal(t, http.StatusServiceUnavailable, last.Code, res.String())
	})
}

// ----------------------- multi-colloc-extended ----------------------

func multiCollocTile(tileID int, sources ...map[string]any) harness.TileRequest {
	body, _ := json.Marshal(sources)
	return harness.TileRequest{
		TileID:        tileID,
		URL:           "/service/0/mquery/multi-colloc-extended?event=DataTile-1.0",
		Method:        http.MethodPost,
		Body:          string(body),
		IsEventSource: true,
	}
}

func collSource(corpus string) map[string]any {
	return map[string]any{"action": "coll", "corpusId": corpus, "args": map[string]any{"q": "x", "srchLeft": 2, "srchRight": 2}}
}

func concSource(corpus string) map[string]any {
	return map[string]any{"action": "conc", "corpusId": corpus, "args": map[string]any{"q": "x", "maxRows": 5}}
}

func collEvent(word string) fb.SSEEvent {
	return fb.SSEEvent{Event: "DataTile-1.0", JSON: map[string]any{"colls": []map[string]any{{"word": word}}}}
}

func TestMQueryMultiColloc(t *testing.T) {
	harness.Describe(t, "multi-colloc-extended: sources are tried in order until one of them returns data")
	ag := startMQuery(t, harness.ModeStreaming, nil)

	t.Run("FirstSource", func(t *testing.T) {
		harness.Describe(t, "the first source has data -> the other sources are not queried")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("/collocations-extended/syn2025"), collEvent("first")))
		res := ag.Stream(t, multiCollocTile(1, collSource("syn2025"), concSource("syn2020")))
		requireTileData(t, res, 1, nil)
		assert.Contains(t, res.Tile(1, 0)[0].Data, "first")
		assert.Zero(t, ag.Backend.CountRequests(fb.PathContains("/concordance/")))
		reqs := ag.Backend.Requests(fb.PathContains("/collocations-extended/"))
		require.Len(t, reqs, 1)
		assert.Equal(t, "DataTile-1.0", reqs[0].Query.Get("event"))
	})

	t.Run("FallbackToConcordance", func(t *testing.T) {
		harness.Describe(t, "the first source is empty -> the concordance source is used")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.Respond(fb.PathContains("/collocations-extended/"), 200, ""))
		ag.Backend.AddRule(fb.RespondJSON(fb.PathContains("/concordance/syn2020"), 200, map[string]any{"lines": []any{}, "concSize": 7}))
		res := ag.Stream(t, multiCollocTile(1, collSource("syn2025"), concSource("syn2020")))
		requireTileData(t, res, 1, nil)
		assert.Contains(t, res.Tile(1, 0)[0].Data, `"concSize":7`)
	})

	t.Run("FirstSourceFails", func(t *testing.T) {
		harness.Describe(t, "the first source fails with 500 -> the next source is tried")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondError(fb.PathContains("/collocations-extended/syn2025"), 500, "coll failed"))
		ag.Backend.AddRule(fb.RespondSSE(fb.PathContains("/collocations-extended/syn2020"), collEvent("second")))
		res := ag.Stream(t, multiCollocTile(1, collSource("syn2025"), collSource("syn2020")))
		requireTileData(t, res, 1, nil)
		assert.Contains(t, res.Tile(1, 0)[0].Data, "second")
	})

	t.Run("AllSourcesFail", func(t *testing.T) {
		harness.Describe(t, "all sources fail with 503 -> the tile gets 503")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondError(fb.PathContains("/collocations-extended/"), 503, "coll failed"))
		res := ag.Stream(t, multiCollocTile(1, collSource("syn2025"), collSource("syn2020")))
		assert.Equal(t, http.StatusServiceUnavailable, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("AllSourcesEmpty", func(t *testing.T) {
		harness.Describe(t, "no source has data -> the tile gets an empty result or an error, the stream is closed")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.Respond(fb.PathContains("/collocations-extended/"), 200, ""))
		res := ag.Stream(t, multiCollocTile(1, collSource("syn2025"), collSource("syn2020")))
		require.True(t, res.Closed, res.String())
		assert.Equal(t, 2, ag.Backend.CountRequests(fb.PathContains("/collocations-extended/")))
		assert.NotEmpty(t, res.Named("DataTile-1.0"), "the tile must get some event:\n%s", res)
	})

	t.Run("ConcordanceFails", func(t *testing.T) {
		harness.Describe(t, "the concordance source fails with 503 -> the tile gets 503")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondError(fb.PathContains("/concordance/"), 503, "conc failed"))
		res := ag.Stream(t, multiCollocTile(1, concSource("syn2025")))
		assert.Equal(t, http.StatusServiceUnavailable, requireSingleTileError(t, res, 1).Code)
	})

	t.Run("InvalidBody", func(t *testing.T) {
		harness.Describe(t, "an unknown source action -> 400, the backend is not queried")
		ag.Backend.Reset()
		res := ag.Stream(t, multiCollocTile(1, map[string]any{"action": "foo", "corpusId": "x", "args": map[string]any{}}))
		assert.Equal(t, http.StatusBadRequest, requireSingleTileError(t, res, 1).Code)
		assert.Zero(t, ag.Backend.CountRequests(fb.Any()))
	})
}
