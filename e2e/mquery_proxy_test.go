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
	"fmt"
	"net/http"
	"testing"
	"time"

	fb "github.com/czcorpus/apiguard/testkit/fakebackend"
	"github.com/czcorpus/apiguard/testkit/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenarios for the MQuery service in the "proxy" operation mode
// (i.e. requests are sent directly to /service/0/mquery/...)

func TestMQueryProxySuccess(t *testing.T) {
	harness.Describe(t, "proxy mode: a backend response passes unchanged (status, body, query args)")
	ag := startMQuery(t, harness.ModeProxy, nil)
	ag.Backend.AddRule(fb.RespondJSON(
		fb.Match{Path: "/freqs/syn2025"}, http.StatusOK, map[string]any{"concSize": 10}))

	resp := ag.Get(t, "/service/0/mquery/freqs/syn2025?q=x")
	assert.Equal(t, http.StatusOK, resp.Status)
	assert.JSONEq(t, `{"concSize": 10}`, string(resp.Body))
	reqs := ag.Backend.Requests(fb.Match{Path: "/freqs/syn2025"})
	require.Len(t, reqs, 1)
	assert.Equal(t, "x", reqs[0].Query.Get("q"))
}

func TestMQueryProxyPassesBackendErrorStatus(t *testing.T) {
	harness.Describe(t, "proxy mode: an error status of the backend passes to the client with its message")
	ag := startMQuery(t, harness.ModeProxy, nil)
	for _, status := range []int{400, 404, 422, 500, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			path := fmt.Sprintf("/freqs/err%d", status)
			ag.Backend.AddRule(fb.RespondError(fb.Match{Path: path}, status, "backend failure"))
			resp := ag.Get(t, "/service/0/mquery"+path)
			assert.Equal(t, status, resp.Status)
			var body harness.TileError
			require.NoError(t, resp.JSON(&body), string(resp.Body))
			assert.Equal(t, "backend failure", body.Error)
		})
	}
}

// networkFaults lists situations in which the backend does not provide
// any response and the expected status APIGuard should respond with
var networkFaults = []struct {
	name   string
	setup  func(ag *harness.Instance) map[string]any // returns a service conf override
	status int
}{
	{
		name: "unavailable",
		setup: func(ag *harness.Instance) map[string]any {
			return nil
		},
		status: http.StatusBadGateway,
	},
	{
		name: "connectionReset",
		setup: func(ag *harness.Instance) map[string]any {
			ag.Backend.AddRule(fb.RespondFault(fb.Any(), fb.FaultReset))
			return nil
		},
		status: http.StatusBadGateway,
	},
	{
		name: "timeout",
		setup: func(ag *harness.Instance) map[string]any {
			ag.Backend.AddRule(fb.RespondFault(fb.Any(), fb.FaultHang))
			return nil
		},
		status: http.StatusGatewayTimeout,
	},
}

func TestMQueryProxyNetworkFaults(t *testing.T) {
	harness.Describe(t, "proxy mode: no backend response -> 502 (unavailable, reset) or 504 (timeout), JSON only for JSON clients")
	for _, nf := range networkFaults {
		t.Run(nf.name, func(t *testing.T) {
			harness.Describe(t, "expected status %d", nf.status)
			var conf map[string]any
			if nf.name == "unavailable" {
				conf = map[string]any{"backendUrl": "http://127.0.0.1:1"}
			}
			ag := startMQuery(t, harness.ModeProxy, conf)
			nf.setup(ag)
			// APIGuard's own errors are JSON only if the client asks for JSON
			t0 := time.Now()
			resp := ag.Do(
				t, http.MethodGet, "/service/0/mquery/freqs/syn2025?q=x", "",
				"Content-Type", "application/json",
			)
			assert.Equal(t, nf.status, resp.Status, string(resp.Body))
			var body harness.TileError
			require.NoError(t, resp.JSON(&body), string(resp.Body))
			assert.NotEmpty(t, body.Error)
			assert.Less(t, time.Since(t0), 10*time.Second)

			resp = ag.Get(t, "/service/0/mquery/freqs/syn2025?q=y")
			assert.Equal(t, nf.status, resp.Status, string(resp.Body))
			assert.Contains(t, string(resp.Body), "Failed to proxy request")
		})
	}
}

func TestMQueryProxyTruncatedResponse(t *testing.T) {
	harness.Describe(t, "proxy mode: a truncated backend response does not pass as a complete one")
	ag := startMQuery(t, harness.ModeProxy, nil)
	ag.Backend.AddRule(fb.Rule{
		Match: fb.Any(),
		Action: fb.Action{
			JSON:          map[string]any{"concSize": 10, "freqs": []int{1, 2, 3}},
			Fault:         fb.FaultTruncate,
			TruncateAfter: 8,
		},
	})
	resp := ag.Get(t, "/service/0/mquery/freqs/syn2025?q=x")
	// once APIGuard has started to send the response, it can only
	// signal the problem by breaking the connection
	if resp.Status == http.StatusOK {
		assert.Error(t, resp.BodyErr, "truncated response must not pass as complete: %s", resp.Body)
	}
}

func TestMQueryProxyErrorsAreNotCached(t *testing.T) {
	harness.Describe(t, "proxy mode: an error response is not cached (the backend is asked again)")
	ag := startMQuery(t, harness.ModeProxy, nil)
	ag.Backend.AddRule(fb.RespondError(fb.Match{Path: "/freqs/syn2025"}, 500, "failed"))
	for range 2 {
		resp := ag.Get(t, "/service/0/mquery/freqs/syn2025?q=x")
		assert.Equal(t, 500, resp.Status)
	}
	assert.Equal(t, 2, ag.Backend.CountRequests(fb.Match{Path: "/freqs/syn2025"}))
}
