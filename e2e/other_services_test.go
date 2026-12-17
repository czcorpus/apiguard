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

// Special handlers of KonText (query_submit), Gramatikat (lemma-profile)
// and Hex (the "not found" redirect interceptor)

// ---------------------------- kontext -------------------------------

func querySubmitBody(query string) string {
	body, _ := json.Marshal(map[string]any{
		"queries":      []map[string]any{{"corpname": "syn2025", "query": query, "qtype": "advanced"}},
		"maincorp":     "syn2025",
		"viewmode":     "kwic",
		"pagesize":     20,
		"attrs":        []string{"word"},
		"attr_vmode":   "visible-kwic",
		"refs":         []string{"=doc.title"},
		"fromp":        1,
		"kwicleftctx":  5,
		"kwicrightctx": 5,
	})
	return string(body)
}

var (
	kontextSubmit = fb.PathContains("/query_submit")
	kontextView   = fb.PathContains("/view")
)

func TestKontextQuerySubmit(t *testing.T) {
	harness.Describe(t, "kontext query_submit: the query is submitted and the concordance (view) returned at once")
	ag := harness.Start(t, harness.Options{
		Mode: harness.ModeProxy,
		// the special handler is enabled by useSimplifiedConcReq
		// (or by the streaming mode)
		Services: []harness.Service{{Type: "kontext", Conf: map[string]any{"useSimplifiedConcReq": true}}},
	})
	submit := func(t *testing.T, query string) *harness.Response {
		return ag.Do(t, http.MethodPost, "/service/0/kontext/query_submit", querySubmitBody(query),
			"Content-Type", "application/json")
	}

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "query_submit -> view with the persistent concordance ID, the client gets the view")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(kontextSubmit, 200, map[string]any{"conc_persistence_op_id": "abc123", "finished": true}))
		ag.Backend.AddRule(fb.RespondJSON(kontextView, 200, map[string]any{"Lines": []any{"line"}, "concsize": 1}))
		resp := submit(t, "ok")
		require.Equal(t, http.StatusOK, resp.Status, string(resp.Body))
		assert.Contains(t, string(resp.Body), `"concsize":1`)
		views := ag.Backend.Requests(kontextView)
		require.Len(t, views, 1, ag.Backend.Requests(fb.Any()))
		assert.Equal(t, "~abc123", views[0].Query.Get("q"))
		assert.Equal(t, "syn2025", views[0].Query.Get("maincorp"))
		assert.Equal(t, "json", views[0].Query.Get("format"))
	})

	for _, status := range []int{400, 500, 503} {
		t.Run(fmt.Sprintf("SubmitStatus%d", status), func(t *testing.T) {
			harness.Describe(t, "query_submit fails with %d -> %d, view is not queried", status, status)
			ag.Backend.Reset()
			ag.Backend.AddRule(fb.RespondError(kontextSubmit, status, "submit failed"))
			ag.Backend.AddRule(fb.RespondJSON(kontextView, 200, map[string]any{"concsize": 0}))
			resp := submit(t, fmt.Sprintf("status%d", status))
			assert.Equal(t, status, resp.Status, string(resp.Body))
			assert.Zero(t, ag.Backend.CountRequests(kontextView))
		})
	}

	t.Run("ViewStatus", func(t *testing.T) {
		harness.Describe(t, "view fails with 503 -> 503")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(kontextSubmit, 200, map[string]any{"conc_persistence_op_id": "v503"}))
		ag.Backend.AddRule(fb.RespondError(kontextView, 503, "view failed"))
		resp := submit(t, "view503")
		assert.Equal(t, http.StatusServiceUnavailable, resp.Status, string(resp.Body))
	})

	t.Run("SubmitErrorNotCached", func(t *testing.T) {
		harness.Describe(t, "a failed query_submit is not cached")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondError(kontextSubmit, 500, "submit failed"))
		submit(t, "nocache")
		submit(t, "nocache")
		assert.Equal(t, 2, ag.Backend.CountRequests(kontextSubmit))
	})

	t.Run("SubmitReset", func(t *testing.T) {
		harness.Describe(t, "query_submit connection reset -> 502")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(kontextSubmit, fb.FaultReset))
		resp := submit(t, "reset")
		assert.Equal(t, http.StatusBadGateway, resp.Status, string(resp.Body))
	})

	t.Run("InvalidBody", func(t *testing.T) {
		harness.Describe(t, "an invalid request body -> 400, the backend is not queried")
		ag.Backend.Reset()
		resp := ag.Do(t, http.MethodPost, "/service/0/kontext/query_submit", "{invalid", "Content-Type", "application/json")
		assert.Equal(t, http.StatusBadRequest, resp.Status, string(resp.Body))
		assert.Zero(t, ag.Backend.CountRequests(fb.Any()))
	})
}

// --------------------------- gramatikat -----------------------------

type lemmaProfile struct {
	LemmaInfo json.RawMessage `json:"lemmaInfo"`
	PoSInfo   json.RawMessage `json:"posInfo"`
	Code      int             `json:"code"`
	Error     string          `json:"error"`
}

var (
	gramatikatLemma = fb.Match{PathContains: "/lemma", Method: http.MethodPost}
	gramatikatPoS   = fb.PathContains("/pos/summary")
)

func lemmaProfileBody(lemma string) string {
	body, _ := json.Marshal(map[string]any{"lemma": lemma, "pos": "N", "catComb": []string{"nSc1"}, "corpus": "syn2025"})
	return string(body)
}

func TestGramatikatLemmaProfile(t *testing.T) {
	harness.Describe(t, "gramatikat lemma-profile: lemma and PoS summary queried in parallel and merged")
	ag := harness.Start(t, harness.Options{
		Mode:     harness.ModeProxy,
		Services: []harness.Service{{Type: "gramatikat"}},
	})
	profile := func(t *testing.T, lemma string) (*harness.Response, lemmaProfile) {
		resp := ag.Do(t, http.MethodPost, "/service/0/gramatikat/lemma-profile", lemmaProfileBody(lemma),
			"Content-Type", "application/json")
		var ans lemmaProfile
		if resp.Status == http.StatusOK {
			require.NoError(t, json.Unmarshal(resp.Body, &ans), string(resp.Body))
		}
		return resp, ans
	}

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "both parts reach the client")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(gramatikatLemma, 200, map[string]any{"lemma": "ok"}))
		ag.Backend.AddRule(fb.RespondJSON(gramatikatPoS, 200, map[string]any{"bins": []int{1}}))
		resp, ans := profile(t, "ok")
		require.Equal(t, http.StatusOK, resp.Status, string(resp.Body))
		assert.Equal(t, http.StatusOK, ans.Code)
		assert.Empty(t, ans.Error)
		assert.JSONEq(t, `{"lemma":"ok"}`, string(ans.LemmaInfo))
		assert.JSONEq(t, `{"bins":[1]}`, string(ans.PoSInfo))
		pos := ag.Backend.Requests(gramatikatPoS)
		require.Len(t, pos, 1)
		assert.Contains(t, string(pos[0].Body), `"bin_count":20`)
	})

	t.Run("LemmaStatus", func(t *testing.T) {
		harness.Describe(t, "the lemma query fails with 404 (the PoS summary answers later) -> code 404 and an error")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondError(gramatikatLemma, 404, "no lemma"))
		// the delay makes the order of the parallel responses deterministic
		ag.Backend.AddRule(fb.Rule{Match: gramatikatPoS, Action: fb.Action{Status: 200, JSON: map[string]any{"bins": []int{1}}, DelayMs: 200}})
		_, ans := profile(t, "lemma404")
		assert.Equal(t, http.StatusNotFound, ans.Code)
		assert.NotEmpty(t, ans.Error)
	})

	t.Run("PoSStatus", func(t *testing.T) {
		harness.Describe(t, "the PoS summary fails with 503 (the lemma query answers later) -> code 503 and an error")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.Rule{Match: gramatikatLemma, Action: fb.Action{Status: 200, JSON: map[string]any{"lemma": "x"}, DelayMs: 200}})
		ag.Backend.AddRule(fb.RespondError(gramatikatPoS, 503, "pos failed"))
		_, ans := profile(t, "pos503")
		assert.Equal(t, http.StatusServiceUnavailable, ans.Code)
		assert.NotEmpty(t, ans.Error)
	})

	t.Run("ErrorNotCached", func(t *testing.T) {
		harness.Describe(t, "a failed lemma query is not cached")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondError(gramatikatLemma, 500, "failed"))
		profile(t, "nocache")
		profile(t, "nocache")
		assert.Equal(t, 2, ag.Backend.CountRequests(gramatikatLemma))
	})

	t.Run("Reset", func(t *testing.T) {
		harness.Describe(t, "a connection reset -> 502")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(gramatikatLemma, fb.FaultReset))
		resp, ans := profile(t, "reset")
		assert.Equal(t, http.StatusBadGateway, max(resp.Status, ans.Code), string(resp.Body))
	})

	t.Run("Timeout", func(t *testing.T) {
		harness.Describe(t, "a hanging backend -> 504")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(gramatikatPoS, fb.FaultHang))
		resp, ans := profile(t, "hang")
		assert.Equal(t, http.StatusGatewayTimeout, max(resp.Status, ans.Code), string(resp.Body))
	})
}

// ------------------------------ hex ---------------------------------

func TestHexInterceptor(t *testing.T) {
	harness.Describe(t, "hex: the data part of the result page is extracted, 'not found' redirect becomes an empty result")
	ag := harness.Start(t, harness.Options{
		Mode:     harness.ModeProxy,
		Services: []harness.Service{{Type: "hex"}},
	})

	t.Run("NotFoundRedirect", func(t *testing.T) {
		harness.Describe(t, "a redirect to 'Nenalezeny žádné výsledky' -> 200 with an empty hex result")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.Rule{Match: fb.Any(), Action: fb.Action{
			Status:  http.StatusFound,
			Headers: map[string]string{"Location": "index.php?msg=Nenalezeny%20%C5%BE%C3%A1dn%C3%A9%20v%C3%BDsledky"},
		}})
		resp := ag.Get(t, "/service/0/hex/result1.php?q=notfound")
		assert.Equal(t, http.StatusOK, resp.Status, string(resp.Body))
		assert.Contains(t, string(resp.Body), `"count": 0`)
		assert.Empty(t, resp.Header.Get("Location"))
	})

	t.Run("NoDataInPage", func(t *testing.T) {
		harness.Describe(t, "a page without hex data -> an empty body")
		ag.Backend.Reset()
		ag.Backend.SetDefault(fb.Action{Body: "<html><body>maintenance</body></html>", Headers: map[string]string{"Content-Type": "text/html"}})
		resp := ag.Get(t, "/service/0/hex/result1.php?q=nodata")
		assert.Equal(t, http.StatusOK, resp.Status)
		assert.Empty(t, string(resp.Body))
	})
}

func TestKontextQuerySubmitStream(t *testing.T) {
	harness.Describe(t, "kontext query_submit in the streaming mode: the tile gets the view")
	ag := harness.Start(t, harness.Options{
		Mode:     harness.ModeStreaming,
		Services: []harness.Service{{Type: "kontext"}},
	})
	tile := func(query string) harness.TileRequest {
		return harness.TileRequest{
			TileID: 1, URL: "/service/0/kontext/query_submit", Method: http.MethodPost,
			Body: querySubmitBody(query), ContentType: "application/json",
		}
	}

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "query_submit -> view, the tile gets the view")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondJSON(kontextSubmit, 200, map[string]any{"conc_persistence_op_id": "abc123"}))
		ag.Backend.AddRule(fb.RespondJSON(kontextView, 200, map[string]any{"concsize": 1}))
		res := ag.Stream(t, tile("ok"))
		requireTileData(t, res, 1, nil)
		assert.Contains(t, res.Tile(1, 0)[0].Data, "concsize")
		views := ag.Backend.Requests(kontextView)
		require.Len(t, views, 1, ag.Backend.Requests(fb.Any()))
		assert.Equal(t, "~abc123", views[0].Query.Get("q"))
	})

	t.Run("SubmitStatus", func(t *testing.T) {
		harness.Describe(t, "query_submit fails with 503 -> the tile gets 503")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondError(kontextSubmit, 503, "submit failed"))
		res := ag.Stream(t, tile("status503"))
		assert.Equal(t, http.StatusServiceUnavailable, requireSingleTileError(t, res, 1).Code)
		assert.Zero(t, ag.Backend.CountRequests(kontextView))
	})
}
