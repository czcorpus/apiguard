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
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	fb "github.com/czcorpus/apiguard/testkit/fakebackend"
	"github.com/czcorpus/apiguard/testkit/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// CNC portal login: the login action of CNC services and the
// reauthentication with a service token (treq). The portal runs on
// the fake backend (harness.PortalLoginPath).

const frontendSessionCookie = "wag_sid"

var portalLogin = fb.Match{Path: harness.PortalLoginPath}

// portalOK responds like the portal after a successful login: a JSON
// array with a message and the session cookie
func portalOK(sessionValue string) fb.Rule {
	return fb.Rule{Match: portalLogin, Action: fb.Action{
		Status: 200,
		Body:   `["OK"]`,
		Headers: map[string]string{
			"Content-Type": "application/json",
			"Set-Cookie":   harness.SessionCookieName + "=" + sessionValue + "; Path=/",
		},
	}}
}

func portalMessage(status int, body string) fb.Rule {
	return fb.Rule{Match: portalLogin, Action: fb.Action{
		Status: status, Body: body, Headers: map[string]string{"Content-Type": "application/json"},
	}}
}

// loginResult is a response of the login action; Err is set if
// there was no response
type loginResult struct {
	Status  int
	Body    string
	Cookies []*http.Cookie
	Err     error
}

func doLogin(ag *harness.Instance, serviceType, token string, timeout time.Duration) loginResult {
	form := url.Values{"personal_access_token": {token}}
	req, err := http.NewRequest(http.MethodPost, ag.URL+"/service/0/"+serviceType+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return loginResult{Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return loginResult{Err: err}
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return loginResult{Status: resp.StatusCode, Body: string(body), Cookies: resp.Cookies()}
}

func cookieValue(cookies []*http.Cookie, name string) string {
	for _, c := range cookies {
		if c.Name == name {
			return c.Value
		}
	}
	return ""
}

// countPanics returns the number of panics in the APIGuard log
// (a panic in a handler is recovered by gin, the client gets 500)
func countPanics(ag *harness.Instance) int {
	var ans int
	for _, line := range ag.LogLines() {
		if strings.Contains(line, "panic") {
			ans++
		}
	}
	return ans
}

// ---------------------------- login action ---------------------------

func TestLogin(t *testing.T) {
	harness.Describe(t, "login action: the token is sent to the CNC portal, the session cookie is passed to the client")
	for _, typ := range []string{"kontext", "mquery", "frodo", "scollex"} {
		t.Run(typ, func(t *testing.T) {
			t.Parallel()
			testLogin(t, typ)
		})
	}
}

func testLogin(t *testing.T, typ string) {
	ag := harness.Start(t, harness.Options{
		Mode: harness.ModeProxy,
		Services: []harness.Service{{Type: typ, Conf: map[string]any{
			"frontendSessionCookieName": frontendSessionCookie,
		}}},
	})

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "the portal session cookie is returned as the frontend cookie, the backend is not queried")
		ag.Backend.Reset()
		ag.Backend.AddRule(portalOK("sel-val"))
		res := doLogin(ag, typ, "user-token", 10*time.Second)
		require.NoError(t, res.Err)
		assert.Equal(t, http.StatusOK, res.Status, res.Body)
		assert.Equal(t, "sel-val", cookieValue(res.Cookies, frontendSessionCookie), res.Cookies)
		reqs := ag.Backend.Requests(portalLogin)
		if assert.Len(t, reqs, 1, ag.Backend.Requests(fb.Any())) {
			assert.Equal(t, http.MethodPost, reqs[0].Method)
			assert.Contains(t, reqs[0].Body, "personal_access_token=user-token")
		}
		assert.Zero(t, ag.Backend.CountRequests(fb.PathContains("/login"))-len(reqs), "the login reached the backend")
	})

	t.Run("InvalidCredentials", func(t *testing.T) {
		harness.Describe(t, "the portal rejects the token -> 401, no cookie")
		ag.Backend.Reset()
		ag.Backend.AddRule(portalMessage(200, `["Invalid credentials"]`))
		res := doLogin(ag, typ, "bad-token", 10*time.Second)
		require.NoError(t, res.Err)
		assert.Equal(t, http.StatusUnauthorized, res.Status, res.Body)
		assert.Empty(t, cookieValue(res.Cookies, frontendSessionCookie))
	})

	t.Run("PortalError", func(t *testing.T) {
		harness.Describe(t, "the portal fails with 500 -> 502, no cookie")
		ag.Backend.Reset()
		ag.Backend.AddRule(portalMessage(500, `["Internal error"]`))
		res := doLogin(ag, typ, "user-token", 10*time.Second)
		require.NoError(t, res.Err)
		assert.Equal(t, http.StatusBadGateway, res.Status, res.Body)
		assert.Empty(t, cookieValue(res.Cookies, frontendSessionCookie))
	})

	t.Run("EmptyResponse", func(t *testing.T) {
		harness.Describe(t, "the portal returns an empty JSON array -> 502")
		panicsBefore := countPanics(ag)
		ag.Backend.Reset()
		ag.Backend.AddRule(portalMessage(200, `[]`))
		res := doLogin(ag, typ, "user-token", 10*time.Second)
		require.NoError(t, res.Err)
		assert.Equal(t, http.StatusBadGateway, res.Status, res.Body)
		assert.Equal(t, panicsBefore, countPanics(ag), "APIGuard panicked (see the log)")
	})

	t.Run("PortalReset", func(t *testing.T) {
		harness.Describe(t, "the portal connection is reset -> 502")
		panicsBefore := countPanics(ag)
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(portalLogin, fb.FaultReset))
		res := doLogin(ag, typ, "user-token", 10*time.Second)
		require.NoError(t, res.Err)
		assert.Equal(t, http.StatusBadGateway, res.Status, res.Body)
		assert.Equal(t, panicsBefore, countPanics(ag), "APIGuard panicked (see the log)")
	})

	t.Run("PortalTimeout", func(t *testing.T) {
		harness.Describe(t, "a hanging portal -> 504 in a limited time (not waiting forever)")
		ag.Backend.Reset()
		ag.Backend.AddRule(fb.RespondFault(portalLogin, fb.FaultHang))
		res := doLogin(ag, typ, "user-token", 6*time.Second)
		require.NoError(t, res.Err, "no response from APIGuard in 6 s")
		assert.Equal(t, http.StatusGatewayTimeout, res.Status, res.Body)
	})
}

// ------------------------- treq reauthentication ---------------------

const serviceToken = "svc-token"

func startTreqNoSession(t *testing.T) *harness.Instance {
	t.Helper()
	return harness.Start(t, harness.Options{
		Mode:            harness.ModeProxy,
		NoSessionCookie: true,
		Services: []harness.Service{{Type: "treq", Conf: map[string]any{
			"cncAuthToken": serviceToken,
		}}},
	})
}

// backendCookie returns the CNC session cookie the backend received
func backendCookie(req fb.Request) string {
	r := http.Request{Header: req.Header}
	c, err := r.Cookie(harness.SessionCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func TestTreqReauthentication(t *testing.T) {
	harness.Describe(t, "treq without a session cookie: APIGuard logs in with the service token and uses the obtained cookie")

	t.Run("Success", func(t *testing.T) {
		harness.Describe(t, "the service token is sent to the portal, the backend gets the obtained cookie")
		ag := startTreqNoSession(t)
		ag.Backend.AddRule(portalOK("svc-session"))
		ag.Backend.AddRule(fb.RespondJSON(treqBackend, 200, treqTranslations("y")))
		resp := ag.Get(t, "/service/0/treq/?q=x")
		require.Equal(t, http.StatusOK, resp.Status, string(resp.Body))
		logins := ag.Backend.Requests(portalLogin)
		require.Len(t, logins, 1)
		assert.Contains(t, logins[0].Body, "personal_access_token="+serviceToken)
		reqs := ag.Backend.Requests(treqBackend)
		require.Len(t, reqs, 1)
		assert.Equal(t, "svc-session", backendCookie(reqs[0]))
	})

	t.Run("CookieReused", func(t *testing.T) {
		harness.Describe(t, "next requests reuse the obtained cookie (a single login)")
		ag := startTreqNoSession(t)
		ag.Backend.AddRule(portalOK("svc-session"))
		for _, q := range []string{"a", "b", "c"} {
			resp := ag.Get(t, "/service/0/treq/?q="+q)
			require.Equal(t, http.StatusOK, resp.Status, string(resp.Body))
		}
		assert.Equal(t, 1, ag.Backend.CountRequests(portalLogin))
		for _, r := range ag.Backend.Requests(treqBackend) {
			assert.Equal(t, "svc-session", backendCookie(r))
		}
	})

	t.Run("ConcurrentRequests", func(t *testing.T) {
		harness.Describe(t, "concurrent requests share one login")
		ag := startTreqNoSession(t)
		r := portalOK("svc-session")
		r.Action.DelayMs = 300
		ag.Backend.AddRule(r)
		var wg sync.WaitGroup
		for i := range 5 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ag.Get(t, fmt.Sprintf("/service/0/treq/?q=c%d", i))
			}()
		}
		wg.Wait()
		assert.Equal(t, 1, ag.Backend.CountRequests(portalLogin))
		assert.Equal(t, 5, ag.Backend.CountRequests(treqBackend))
	})

	t.Run("Subsets", func(t *testing.T) {
		harness.Describe(t, "subsets: the backend requests get the obtained cookie")
		ag := harness.Start(t, harness.Options{
			Mode:            harness.ModeStreaming,
			NoSessionCookie: true,
			Services: []harness.Service{{Type: "treq", Conf: map[string]any{
				"cncAuthToken": serviceToken,
			}}},
		})
		ag.Backend.AddRule(portalOK("svc-session"))
		ag.Backend.AddRule(fb.RespondJSON(treqBackend, 200, treqTranslations("y")))
		res := ag.Stream(t, subsetsTile(1, "A", "B"))
		requireTileData(t, res, 1, nil)
		reqs := ag.Backend.Requests(treqBackend)
		require.Len(t, reqs, 2)
		for _, r := range reqs {
			assert.Equal(t, "svc-session", backendCookie(r))
		}
	})

	t.Run("NoCookieFromPortal", func(t *testing.T) {
		harness.Describe(t, "the portal returns no cookie -> 401, the backend is not queried")
		ag := startTreqNoSession(t)
		ag.Backend.AddRule(portalMessage(200, `["Invalid credentials"]`))
		resp := ag.Get(t, "/service/0/treq/?q=x")
		assert.Equal(t, http.StatusUnauthorized, resp.Status, string(resp.Body))
		assert.Zero(t, ag.Backend.CountRequests(treqBackend))
	})

	t.Run("PortalError", func(t *testing.T) {
		harness.Describe(t, "the portal fails with 500 -> 502, the backend is not queried")
		ag := startTreqNoSession(t)
		ag.Backend.AddRule(portalMessage(500, `["Internal error"]`))
		resp := ag.Get(t, "/service/0/treq/?q=x")
		assert.Equal(t, http.StatusBadGateway, resp.Status, string(resp.Body))
		assert.Zero(t, ag.Backend.CountRequests(treqBackend))
	})

	t.Run("PortalReset", func(t *testing.T) {
		harness.Describe(t, "the portal connection is reset -> 502 (no panic)")
		ag := startTreqNoSession(t)
		ag.Backend.AddRule(fb.RespondFault(portalLogin, fb.FaultReset))
		resp := ag.Get(t, "/service/0/treq/?q=x")
		assert.Equal(t, http.StatusBadGateway, resp.Status, string(resp.Body))
		assert.Zero(t, countPanics(ag), "APIGuard panicked (see the log)")
	})

	t.Run("RetryAfterPortalError", func(t *testing.T) {
		harness.Describe(t, "after a failed login, the next request logs in again")
		ag := startTreqNoSession(t)
		// the latest rule wins: the failing one is used once, then the OK one
		ag.Backend.AddRule(portalOK("svc-session"))
		ag.Backend.AddRule(fb.Rule{Match: portalLogin, Times: 1, Action: fb.Action{Status: 200, Body: `["Invalid credentials"]`}})
		first := ag.Get(t, "/service/0/treq/?q=r1")
		assert.Equal(t, http.StatusUnauthorized, first.Status, string(first.Body))
		second := ag.Get(t, "/service/0/treq/?q=r2")
		assert.Equal(t, http.StatusOK, second.Status, string(second.Body))
		assert.Equal(t, 2, ag.Backend.CountRequests(portalLogin))
	})
}
