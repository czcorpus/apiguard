# APIGuard testkit

Tools for end-to-end testing of APIGuard: a real APIGuard binary runs
against a fake backend that stands in for all the proxied APIs and can
simulate their failures.

- `testkit/fakebackend` is the fake backend. It is a Go library and also
  a binary (`cmd/fakebackend`).
- `testkit/harness` builds and starts APIGuard with a generated
  configuration and provides clients for the plain API and for the WaG
  data stream.
- `e2e/` holds the scenarios. They are Go tests with the `e2e` build tag.

## Running the scenarios

```bash
make e2e                      # all the scenarios (~15 s)
make e2e RUN=MQuery           # scenarios matching a regexp (all the MQuery ones)
make e2e RUN=MQueryMergeFreqs # only merge-freqs
make e2e V=1                  # all the scenarios, not only the failed ones
go test -tags e2e -count=1 -v -run 'TestMQueryStream/500' ./e2e   # plain go test
```

`make e2e` sends the output of `go test -json` through `cmd/e2ereport`.
It prints each failed scenario as soon as it finishes, with its status,
duration and description, and a summary at the end. With `V=1`, passed
and skipped scenarios are printed too:

```
PASS TestMQueryMergeFreqsPassesPartStatus (0.11s)  merge-freqs: the status of a failed part reaches the tile
    PASS 404 (0.04s)
    PASS 422 (0.00s)
FAIL TestMQueryTimeDistStreamErrorFrameIsNotCached (0.07s)  freqs-by-year-streamed: a stream with an error frame (status 200) is not cached
    mquery_stream_test.go:293: ... (assertion, APIGuard log, requests of the fake backend)

FAILED: 7 passed, 1 failed, 0 skipped in 2.4s
  - TestMQueryTimeDistStreamErrorFrameIsNotCached
rerun: make e2e RUN='^(TestMQueryTimeDistStreamErrorFrameIsNotCached)$'
```

The output of a failed scenario follows its result line. The exit code
is 1 if anything failed.

You only need Go. Docker, Redis and a database are not needed.

- The harness builds APIGuard once per run. To use an existing binary,
  set `APIGUARD_E2E_BINARY=/path/to/apiguard`.
- To keep the APIGuard log of every test, set
  `APIGUARD_E2E_LOGS=/some/dir`.
- When a test fails, its output contains the end of the APIGuard log
  and the list of requests the fake backend received.

## Writing a scenario

```go
func TestSomething(t *testing.T) {
	harness.Describe(t, "stream: a backend error reaches the tile as {\"error\", \"code\"}")
	// APIGuard in the streaming mode with an MQuery service (ID 0)
	// pointing to the fake backend
	ag := harness.Start(t, harness.Options{
		Mode:     harness.ModeStreaming,
		Services: []harness.Service{{Type: "mquery"}},
	})
	// the backend responds with an error
	ag.Backend.AddRule(fb.RespondError(fb.Match{Path: "/freqs/syn2025"}, 500, "failed"))

	res := ag.Stream(t, harness.TileRequest{TileID: 1, URL: "/service/0/mquery/freqs/syn2025"})

	errs := res.TileErrors(1, 0)  // {"error": ..., "code": ...} events of the tile
	assert.Equal(t, 500, errs[0].Code)
	assert.Equal(t, 1, ag.Backend.CountRequests(fb.Match{Path: "/freqs/syn2025"}))
}
```

Each `harness.Start` gets its own APIGuard process, fake backend,
working directory and file cache. Tests therefore do not affect each
other.

### What the harness provides

| Function | Purpose |
|---|---|
| `harness.Describe(t, ...)` | Describe the scenario. The description appears in the `make e2e` report. |
| `harness.Start(t, Options)` | Start APIGuard. It is stopped when the test ends. |
| `ag.Get`, `ag.Do` | Plain requests (proxy mode). `Response.BodyErr` reports a broken body. |
| `ag.Stream(t, reqs...)` | Create a WaG data stream and read all of it. |
| `ag.CreateStream`, `ag.ReadStream(ctx, id)` | The same in two steps, e.g. to disconnect early. |
| `res.Tile`, `res.TileErrors`, `res.Named` | Events of a tile, errors of a tile, events by name (`StreamError`). |
| `ag.LogContains`, `ag.WaitForLog` | Assertions on the APIGuard log. |
| `ag.DeadURL` | A URL nobody listens on, for an unavailable backend. |

Service configuration defaults live in `harness.ServiceDefaults` (all
service types of APIGuard). A test can override any value with
`Service.Conf`, for example `{"backendUrl": "http://127.0.0.1:1"}` or
`limits`. Packages built on APIGuard, such as apiguard-ext, can add their
own service types to this map and pass their binary to
`harness.RunMain`.

More services can run in one instance: the service at index `i` of
`Options.Services` gets the path `/service/<i>/<type>`, and all of them
use the same fake backend. Use path rules to tell them apart (e.g. treq
with examples from mquery, see `e2e/treq_test.go`).

The clients of an instance send the CNC session cookie
(`harness.SessionCookieName`). Services with the `cncauth` guard (treq)
need it: without the cookie, they log in to the CNC portal with their
service token. `Options.NoSessionCookie` turns the cookie off.

The CNC portal login (`cncAuth.portalLoginUrl`) points to the fake
backend (`harness.PortalLoginPath`), so no test reaches the real portal.

Note that APIGuard caches successful responses. Cases in one instance
should use different queries, or a case gets the cached response of
another one.

## The fake backend

Rules map requests to responses. The most recently added matching rule
wins. A rule can be limited to the first N requests with `Times`.
Requests that match no rule get `200` with JSON that describes the
request (`{"fake": true, "path": ..., "query": ...}`).

| Action | Effect |
|---|---|
| `status`, `body`, `json`, `headers` | A regular response. |
| `delayMs` | A delay before the response headers. |
| `fault: "hang"` | No response. The backend waits until the client gives up. |
| `fault: "reset"` | The connection is closed without a response. |
| `fault: "truncate"` + `truncateAfter` | The full `Content-Length` is sent with only part of the body, then the connection is closed. |
| `sse: {events, intervalMs, then}` | An EventSource stream. `then` is `close` (default), `hang` or `reset`. |

Every request is recorded with its method, path, query, body, the rule
it matched and whether the client cancelled it. `Requests(match)`,
`CountRequests` and `WaitForRequests` read the records.

### Standalone use (e.g. with WaG in the dev environment)

```bash
make fakebackend
./fakebackend -addr 127.0.0.1:8090 [-rules rules.json]

# MQuery frequencies fail with 500
curl -X POST localhost:8090/_control/rules -d '{
  "match": {"pathPrefix": "/freqs"},
  "action": {"status": 500, "json": {"code": 500, "error": "worker failed"}}
}'
curl localhost:8090/_control/requests       # what APIGuard sent
curl -X POST localhost:8090/_control/reset  # remove all rules and records
```

Control API (`/_control/...`):

| Method | Path | Effect |
|---|---|---|
| `GET` | `rules` | List the rules. |
| `POST` | `rules` | Add a rule, or an array of rules. |
| `PUT` | `rules` | Replace all the rules. |
| `DELETE` | `rules` | Remove all the rules. |
| `DELETE` | `rules/{id}` | Remove one rule. |
| `PUT` | `default` | Set the action for requests that match no rule. |
| `GET` | `requests` | List the recorded requests (filters: `path`, `pathPrefix`, `pathContains`, `method`). |
| `DELETE` | `requests` | Clear the recorded requests. |
| `POST` | `reset` | Remove rules and records, and restore the default action. |

## Covered scenarios

- **All services (`TestServicesMatrix`):** mquery, frodo, gramatikat,
  kontext, kwords, scollex, wss, treq, hex and gunstick, in the proxy and
  the streaming mode: success, passing the backend status (400–503),
  errors not cached, connection reset (502), timeout (504), unavailable
  backend (502), and in streaming mode a client disconnect cancelling the
  backend request. A new service gets this coverage by adding a line to
  `matrixServices` in `e2e/services_test.go`.
- **Preflight:** answered by APIGuard (204) for mquery, frodo and kontext.
- **MQuery, proxy mode:** success, passing the backend status
  (400–503), unavailable backend (502), connection reset (502), timeout
  (504), the error format depending on `Content-Type`, a truncated
  response, errors not cached.
- **MQuery, streaming mode:** the same faults reported per tile as
  `{"error", "code"}`, non-JSON error bodies, mixed tiles, dependent
  tiles (`otherTileId`).
- **merge-freqs:** merging, passing the status of a failed part,
  unavailable backend, errors not cached.
- **freqs-by-year-streamed (EventSource backend):** chunks, an error in
  a stream with status 200 (not cached), an error status reported once,
  a stream broken midway.
- **merge-freqs-by-year-streamed:** merging, the status of a failed
  corpus (backend error, error in an opened stream, connection reset).
- **speeches:** concordance → token-context, no lines (404), invalid
  arguments, status of both requests, an error in a 200 response.
- **time-dist-word, merge-time-dist-word:** the most frequent lemma used
  for the stream, status of the lemma query and of the stream.
- **multi-colloc-extended:** source order and fallback, failing and
  empty sources, invalid body.
- **treq subsets, with-examples:** merging subsets, examples from mquery
  through APIGuard, backend status, resets, timeouts, empty results.
- **wss collocations-tt:** merging text types, caching, part status,
  errors not cached, resets, timeouts, invalid body.
- **kontext query_submit:** submit → view (proxy mode with
  `useSimplifiedConcReq`, streaming mode), status of both requests.
- **gramatikat lemma-profile:** merging both parts, status of each part,
  errors not cached, resets, timeouts.
- **hex:** the "not found" redirect, a page without data.
- **CNC login:** the login action of kontext, mquery, frodo and scollex
  (cookie mapping, invalid credentials, portal errors, resets, timeouts)
  and treq reauthentication with the service token (cookie reuse,
  concurrent requests, subsets, portal errors, retry).
- **wagstream:** unknown stream, invalid request, empty URL, base64,
  client disconnect cancelling backend requests, rate limiting (429).

Failing scenarios document problems found in APIGuard that are not
fixed yet: the test states the expected behaviour.
