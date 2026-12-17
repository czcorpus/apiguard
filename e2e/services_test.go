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
	"strings"
	"testing"
	"time"

	fb "github.com/czcorpus/apiguard/testkit/fakebackend"
	"github.com/czcorpus/apiguard/testkit/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A common matrix of situations every proxied service must handle the
// same way (in both operation modes). A new service gets the basic
// coverage by adding a line to matrixServices.

type matrixService struct {
	Type string

	// Path is a generic path (handled by the plain proxy, not by
	// a special handler of the service)
	Path string

	// SuccessBody is a backend response body passing through
	// the service (empty = the default echo response)
	SuccessBody string

	// SuccessContains is a part of the successful response body
	// expected by the client
	SuccessContains string

	// KeepsErrorMessage is true if the backend error message reaches
	// the client
	KeepsErrorMessage bool

	// Base64 - the data must be base64 encoded in a data stream
	// (multi-line data, e.g. HTML, would break the EventSource format)
	Base64 bool
}

const hexPage = `<html><body><script>
var hex = {"size": {}, "count": 1, "countY": {}, "table": [], "sorting": {}};
</script></body></html>`

var matrixServices = []matrixService{
	{Type: "mquery", Path: "/freqs/syn2025?q=x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
	{Type: "frodo", Path: "/dictionary/cs/search/x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
	{Type: "gramatikat", Path: "/info?q=x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
	{Type: "kontext", Path: "/corpora/ajax_get_corp_details?corpname=x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
	{Type: "kwords", Path: "/keywords?q=x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
	{Type: "scollex", Path: "/collocations?q=x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
	{Type: "wss", Path: "/dataset/syn/similarWords/nce/x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
	{Type: "treq", Path: "/api/v1/translations?q=x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
	// Hex extracts the data part of its HTML page (and drops anything else)
	{Type: "hex", Path: "/result?q=x", SuccessBody: hexPage, SuccessContains: "var hex = ", KeepsErrorMessage: false, Base64: true},
	{Type: "gunstick", Path: "/api?q=x", SuccessContains: `"fake":true`, KeepsErrorMessage: true},
}

// url returns the service URL with a "case" argument (used by the
// fake backend rules to tell the cases apart)
func (ms matrixService) url(caseID string) string {
	sep := "?"
	if strings.Contains(ms.Path, "?") {
		sep = "&"
	}
	return "/service/0/" + ms.Type + ms.Path + sep + "case=" + caseID
}

func (ms matrixService) start(t *testing.T, mode harness.Mode, conf map[string]any) *harness.Instance {
	t.Helper()
	ag := harness.Start(t, harness.Options{
		Mode:     mode,
		Services: []harness.Service{{Type: ms.Type, Conf: conf}},
	})
	if ms.SuccessBody != "" {
		ag.Backend.SetDefault(fb.Action{Body: ms.SuccessBody, Headers: map[string]string{"Content-Type": "text/html"}})
	}
	return ag
}

// result is a unified outcome of a request in both operation modes
type result struct {
	status int
	body   string
}

func (ms matrixService) request(t *testing.T, ag *harness.Instance, mode harness.Mode, caseID string) result {
	t.Helper()
	url := ms.url(caseID)
	if mode == harness.ModeProxy {
		resp := ag.Do(t, http.MethodGet, url, "", "Content-Type", "application/json")
		return result{status: resp.Status, body: string(resp.Body)}
	}
	res := ag.Stream(t, harness.TileRequest{TileID: 1, URL: url, Base64EncodeResult: ms.Base64})
	require.True(t, res.Closed, res.String())
	errs := res.TileErrors(1, 0)
	if len(errs) > 0 {
		require.Len(t, errs, 1, res.String())
		return result{status: errs[0].Code, body: errs[0].Error}
	}
	evts := res.Tile(1, 0)
	require.Len(t, evts, 1, res.String())
	if ms.Base64 {
		data, err := evts[0].Decoded()
		require.NoError(t, err)
		return result{status: http.StatusOK, body: data}
	}
	return result{status: http.StatusOK, body: evts[0].Data}
}

func TestServicesMatrix(t *testing.T) {
	harness.Describe(t, "all services: success, error statuses, network faults, caching, cancellation (proxy and streaming)")
	for _, ms := range matrixServices {
		t.Run(ms.Type, func(t *testing.T) {
			t.Parallel()
			for _, mode := range []harness.Mode{harness.ModeProxy, harness.ModeStreaming} {
				t.Run(string(mode), func(t *testing.T) {
					testServiceMatrix(t, ms, mode)
				})
			}
		})
	}
}

func testServiceMatrix(t *testing.T, ms matrixService, mode harness.Mode) {
	ag := ms.start(t, mode, nil)

	t.Run("success", func(t *testing.T) {
		harness.Describe(t, "a backend response reaches the client")
		r := ms.request(t, ag, mode, "success")
		assert.Equal(t, http.StatusOK, r.status, r.body)
		body := r.body
		if strings.Contains(ms.SuccessContains, `"`) && mode == harness.ModeStreaming {
			body = strings.ReplaceAll(body, `\"`, `"`)
		}
		assert.Contains(t, body, ms.SuccessContains)
	})

	for _, status := range []int{400, 404, 500, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			harness.Describe(t, "backend status %d passes to the client", status)
			ag.Backend.AddRule(fb.RespondError(
				fb.Match{Query: map[string]string{"case": fmt.Sprint(status)}}, status, "backend failure"))
			r := ms.request(t, ag, mode, fmt.Sprint(status))
			assert.Equal(t, status, r.status, r.body)
			if ms.KeepsErrorMessage {
				assert.Contains(t, r.body, "backend failure")
			}
		})
	}

	t.Run("errorNotCached", func(t *testing.T) {
		harness.Describe(t, "an error response is not cached")
		m := fb.Match{Query: map[string]string{"case": "nocache"}}
		ag.Backend.AddRule(fb.RespondError(m, 500, "failed"))
		ms.request(t, ag, mode, "nocache")
		ms.request(t, ag, mode, "nocache")
		assert.Equal(t, 2, ag.Backend.CountRequests(m))
	})

	t.Run("reset", func(t *testing.T) {
		harness.Describe(t, "a connection reset by the backend -> 502")
		ag.Backend.AddRule(fb.RespondFault(fb.Match{Query: map[string]string{"case": "reset"}}, fb.FaultReset))
		r := ms.request(t, ag, mode, "reset")
		assert.Equal(t, http.StatusBadGateway, r.status, r.body)
	})

	t.Run("timeout", func(t *testing.T) {
		harness.Describe(t, "a hanging backend -> 504 after the configured timeout")
		ag.Backend.AddRule(fb.RespondFault(fb.Match{Query: map[string]string{"case": "hang"}}, fb.FaultHang))
		t0 := time.Now()
		r := ms.request(t, ag, mode, "hang")
		assert.Equal(t, http.StatusGatewayTimeout, r.status, r.body)
		assert.Less(t, time.Since(t0), 8*time.Second)
	})

	t.Run("unavailable", func(t *testing.T) {
		harness.Describe(t, "an unavailable backend -> 502")
		dead := ms.start(t, mode, map[string]any{"backendUrl": "http://127.0.0.1:1"})
		r := ms.request(t, dead, mode, "dead")
		assert.Equal(t, http.StatusBadGateway, r.status, r.body)
	})

	if mode == harness.ModeStreaming {
		t.Run("clientDisconnect", func(t *testing.T) {
			harness.Describe(t, "a client disconnect cancels the backend request")
			m := fb.Match{Query: map[string]string{"case": "disconnect"}}
			ag.Backend.AddRule(fb.RespondFault(m, fb.FaultHang))
			id := ag.CreateStream(t, harness.TileRequest{TileID: 1, URL: ms.url("disconnect")})
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				ag.ReadStream(ctx, id)
				close(done)
			}()
			require.Eventually(t, func() bool { return ag.Backend.CountRequests(m) == 1 }, 5*time.Second, 20*time.Millisecond)
			cancel()
			<-done
			reqs, ok := ag.Backend.WaitForRequests(m, 1, 5*time.Second)
			require.True(t, ok, "the backend request was not cancelled")
			assert.True(t, reqs[0].Cancelled)
		})
	}
}

func TestServicesPreflight(t *testing.T) {
	harness.Describe(t, "preflight is answered by APIGuard itself (204), the backend is not queried")
	for _, typ := range []string{"mquery", "frodo", "kontext"} {
		t.Run(typ, func(t *testing.T) {
			t.Parallel()
			harness.Describe(t, "GET /service/0/%s/preflight -> 204", typ)
			ag := harness.Start(t, harness.Options{
				Mode:     harness.ModeProxy,
				Services: []harness.Service{{Type: typ}},
			})
			resp := ag.Get(t, "/service/0/"+typ+"/preflight")
			assert.Equal(t, http.StatusNoContent, resp.Status, string(resp.Body))
			assert.Zero(t, ag.Backend.CountRequests(fb.Any()))
		})
	}
}
