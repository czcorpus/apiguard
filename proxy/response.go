// Copyright 2025 Tomas Machalek <tomas.machalek@gmail.com>
// Copyright 2025 Martin Zimandl <martin.zimandl@gmail.com>
// Copyright 2025 Department of Linguistics,
//                Faculty of Arts, Charles University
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

package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/czcorpus/apiguard/proxy/cache"
	"github.com/czcorpus/cnc-gokit/uniresp"
	"github.com/rs/zerolog/log"
)

// ResponseProcessor is an abstraction for handling cache-aware response processing.
// It is a key component in how APIGuard handles proxied actions where it is expected
// that each handler will first try to look into cache and then - based on the result
// either return data or perform actual backend request. The advantage of ResponseProcessor
// is in the fact, that the logic of deciding is hidden and interface consumer - in a typical
// situation - calls just three methods without any branching:
// resp := myFromCache(req, opts)
// resp.HandleCacheMiss(func() { ... actual backend request; return response })
// resp.WriteResponse()
//
// It is returned by high-level cache functions provided by proxy implementations.
type ResponseProcessor interface {

	// Response should just return a bound response (or nil if nothing is bound)
	Response() BackendResponse

	// Error shoudl return any error that occurred either during backend
	// response obtanining or during caching etc. operations
	Error() error

	//HandleCacheMiss is a core function that should be callable
	// no matter if there was cache hit or miss but it should perform
	// actual operations only if there was a cache miss or some specific
	// implementation's logic requires.
	//
	// Typically, the fn should perform actual backend request.
	HandleCacheMiss(fn func() BackendResponse)

	IsCacheHit() bool

	// WriteResponse is other core function which must be used instead
	// of direct ctx.Writer. This ensures that data are cached if needed.
	WriteResponse(w http.ResponseWriter)

	// ExportResponse is used in special situations where we
	// need direct access to a response body.
	ExportResponse() ([]byte, error)
}

func isCacheableStatusCode(code int) bool {
	return 200 <= code && code < 300
}

// sseEventHasError tests whether a single SSE event (its lines) carries
// an error in its JSON data (`{"error": ...}`). Some backends (e.g. MQuery)
// report errors of an already opened stream this way, with the HTTP
// status 200, so such a response must not be cached.
func sseEventHasError(eventLines []string) bool {
	var data strings.Builder
	for _, line := range eventLines {
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			data.WriteString(strings.TrimPrefix(v, " "))
		}
	}
	trimmed := strings.TrimSpace(data.String())
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var payload struct {
		Error any `json:"error"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return false
	}
	switch tErr := payload.Error.(type) {
	case nil:
		return false
	case string:
		return tErr != ""
	case bool:
		return tErr
	case map[string]any:
		return len(tErr) > 0
	default:
		return true
	}
}

// -------

// CachedResponse handles response delivery using pre-cached data from storage.
type CachedResponse struct {
	status  int
	headers http.Header
	data    []byte
}

func (cw *CachedResponse) String() string {
	headers := http.Header{}
	if cw.headers != nil {
		headers = cw.headers
	}
	return fmt.Sprintf(
		"CachedResponse{status: %d, content-type: %s, data len: %d}",
		cw.status, headers.Get("content-type"), len(cw.data),
	)
}

func (cw *CachedResponse) WriteResponse(w http.ResponseWriter) {
	for hdName, hdValue := range cw.headers {
		w.Header().Set(hdName, hdValue[len(hdValue)-1])
	}
	w.Write(cw.data)
}

func (cw *CachedResponse) ExportResponse() ([]byte, error) {
	return cw.data, nil
}

func (cw *CachedResponse) Response() BackendResponse {
	if strings.Contains(cw.headers.Get("Content-Type"), "text/event-stream") {
		return &BackendProxiedStreamResponse{
			BodyReader: io.NopCloser(bytes.NewBuffer(cw.data)),
		}
	}
	return &BackendSimpleResponse{
		BodyReader: io.NopCloser(bytes.NewBuffer(cw.data)),
	}
}

func (cw *CachedResponse) Error() error {
	return nil
}

func (cw *CachedResponse) IsCacheHit() bool {
	return true
}

func (cw *CachedResponse) HandleCacheMiss(func() BackendResponse) {
	// NO-OP
}

func NewCachedResponse(status int, headers http.Header, data []byte) *CachedResponse {
	return &CachedResponse{
		status:  status,
		headers: headers,
		data:    data,
	}
}

// ---------------------------

// ThroughCacheResponse handles response delivery with cache-through behavior,
// storing response data to cache while simultaneously writing to client.
type ThroughCacheResponse struct {
	error     error
	req       *http.Request
	cache     cache.Cache
	boundResp BackendResponse
	tag       string
	opts      []func(*cache.CacheEntryOptions)
}

func (ncw *ThroughCacheResponse) String() string {
	isDataStream := ncw.boundResp != nil && ncw.boundResp.IsDataStream()
	reqUrl := "??"
	if ncw.req != nil {
		reqUrl = ncw.req.URL.String()
	}
	return fmt.Sprintf(
		"ThroughCacheResponse{req: %s, bound: %t, isDataStream: %t}",
		reqUrl, ncw.boundResp != nil, isDataStream,
	)
}

func (ncw *ThroughCacheResponse) ExportResponse() ([]byte, error) {
	if ncw.boundResp == nil {
		return nil, fmt.Errorf("cannot export response - no BackendResponse bound")
	}
	defer ncw.boundResp.GetBodyReader().Close()
	data, err := io.ReadAll(ncw.boundResp.GetBodyReader())
	if err != nil {
		return nil, fmt.Errorf("failed to export response from DirectResponse: %w", err)
	}
	return data, nil
}

func (ncw *ThroughCacheResponse) writeSSEResponse(w http.ResponseWriter) {
	defer ncw.boundResp.CloseBodyReader()
	scanner := bufio.NewScanner(ncw.boundResp.GetBodyReader())
	var eventChunk []string
	toCache := new(bytes.Buffer)
	hasError := false
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(eventChunk) > 0 {
				hasError = hasError || sseEventHasError(eventChunk)
				completeEvent := strings.Join(eventChunk, "\n") + "\n\n"
				tmp := []byte(completeEvent)
				toCache.Write(tmp)
				w.Write(tmp)
				eventChunk = eventChunk[:0]
			}

		} else {
			eventChunk = append(eventChunk, line)
		}
	}
	if len(eventChunk) > 0 {
		hasError = hasError || sseEventHasError(eventChunk)
		completeEvent := strings.Join(eventChunk, "\n") + "\n\n"
		tmp := []byte(completeEvent)
		toCache.Write(tmp)
		w.Write(tmp)
	}
	if err := scanner.Err(); err != nil {
		// an incomplete stream must not be cached
		log.Debug().Err(err).Msg("failed to read the whole backend data stream")
		return
	}
	if hasError {
		log.Debug().Msg("backend data stream contains an error, not caching")
		return
	}
	if isCacheableStatusCode(ncw.boundResp.GetStatusCode()) {
		ncw.cache.Set(
			ncw.req,
			ncw.tag,
			cache.CacheEntry{
				Status:  http.StatusOK,
				Data:    toCache.Bytes(),
				Headers: ncw.boundResp.GetHeaders(),
			},
		)
	}
}

// WriteResponse
func (ncw *ThroughCacheResponse) WriteResponse(w http.ResponseWriter) {

	for k, v := range ncw.boundResp.GetHeaders() {
		w.Header().Add(k, v[0]) // TODO duplicated headers for content-type
	}
	w.WriteHeader(ncw.boundResp.GetStatusCode())
	defer ncw.boundResp.CloseBodyReader()

	if ncw.boundResp.IsDataStream() {
		ncw.writeSSEResponse(w)

	} else {
		data, err := io.ReadAll(ncw.boundResp.GetBodyReader())
		if err != nil {
			uniresp.WriteJSONErrorResponse(
				w, uniresp.NewActionErrorFrom(err), http.StatusInternalServerError)
			return
		}
		if isCacheableStatusCode(ncw.boundResp.GetStatusCode()) {
			if err := ncw.cache.Set(
				ncw.req,
				ncw.tag,
				cache.CacheEntry{
					Status:  http.StatusOK,
					Data:    data,
					Headers: w.Header(),
				},
				ncw.opts...,
			); err != nil {
				log.Error().Err(err).Msg("failed to cache response")
			}
		}
		w.Write(data)
	}
}

func (ncw *ThroughCacheResponse) Response() BackendResponse {
	if ncw.boundResp != nil {
		return ncw.boundResp
	}
	return &BackendZeroResponse{}
}

// Error returns any error that occurred
// while retrieving the cache value.
// This excludes CacheMiss errors but includes
// errors from the bound response (if present).
func (ncw *ThroughCacheResponse) Error() error {
	if ncw.error != nil {
		return ncw.error
	}
	if ncw.boundResp != nil && ncw.boundResp.Error() != nil {
		return ncw.boundResp.Error()
	}
	return nil
}

func (ncw *ThroughCacheResponse) IsCacheHit() bool {
	return false
}

func (ncw *ThroughCacheResponse) HandleCacheMiss(fn func() BackendResponse) {
	ncw.boundResp = fn()
}

func NewThroughCacheResponse(req *http.Request, tag string, cache cache.Cache, err error) *ThroughCacheResponse {
	return &ThroughCacheResponse{
		req:   req,
		tag:   tag,
		cache: cache,
		error: err,
	}
}

// -------

// DirectResponse handles response delivery by bypassing cache entirely,
// writing response data directly to client without caching.
type DirectResponse struct {
	error     error
	boundResp BackendResponse
}

func (ncw *DirectResponse) String() string {
	isDataStream := ncw.boundResp != nil && ncw.boundResp.IsDataStream()
	return fmt.Sprintf(
		"DirectResponse{err: %s, bound: %t, isDataStream: %t}",
		ncw.error, ncw.boundResp != nil, isDataStream,
	)
}

func (ncw *DirectResponse) ExportResponse() ([]byte, error) {
	data, err := io.ReadAll(ncw.boundResp.GetBodyReader())
	if err != nil {
		return nil, fmt.Errorf("failed to export response from DirectResponse: %w", err)
	}
	return data, nil
}

// DirectResponse
func (ncw *DirectResponse) WriteResponse(w http.ResponseWriter) {
	data, err := io.ReadAll(ncw.boundResp.GetBodyReader())
	if err != nil {
		uniresp.WriteJSONErrorResponse(
			w, uniresp.NewActionErrorFrom(err), http.StatusInternalServerError)
		return
	}
	jsonAns, err := json.Marshal(data)
	if err != nil {
		uniresp.WriteJSONErrorResponse(
			w, uniresp.NewActionErrorFrom(err), http.StatusInternalServerError)
		return
	}
	uniresp.WriteRawJSONResponse(w, jsonAns)
}

func (ncw *DirectResponse) Response() BackendResponse {
	if ncw.boundResp != nil {
		return ncw.boundResp
	}
	return &BackendZeroResponse{}
}

// Error returns any error that occurred
// while retrieving the cache value.
// This excludes CacheMiss errors but includes
// errors from the bound response (if present).
func (ncw *DirectResponse) Error() error {
	if ncw.error != nil {
		return ncw.error
	}
	if ncw.boundResp != nil && ncw.boundResp.Error() != nil {
		return ncw.boundResp.Error()
	}
	return nil
}

func (ncw *DirectResponse) IsCacheHit() bool {
	return false
}

func (ncw *DirectResponse) HandleCacheMiss(fn func() BackendResponse) {
	ncw.boundResp = fn()
}

func NewDirectResponse(resp BackendResponse, err error) *DirectResponse {
	if err != nil {
		return &DirectResponse{
			error: err,
		}
	}
	return &DirectResponse{
		boundResp: resp,
	}
}
