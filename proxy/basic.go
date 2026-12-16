// Copyright 2022 Tomas Machalek <tomas.machalek@gmail.com>
// Copyright 2022 Martin Zimandl <martin.zimandl@gmail.com>
// Copyright 2022 Department of Linguistics,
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
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/czcorpus/cnc-gokit/httpclient"
	"github.com/czcorpus/klogproc-core/analysis"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func GetCookieValue(req *http.Request, cookieName string) string {
	var cookieValue string
	for _, cookie := range req.Cookies() {
		if cookie.Name == cookieName {
			cookieValue = cookie.Value
			break
		}
	}
	return cookieValue
}

// LogCookies logs all the cookies found in provided request
// using zerolog's Str() function. The names of cookies have
// added 'cookie_' prefixes for easier distinction.
// The function returns the same target as the provided one
// for convenient function chaining.
func LogCookies(req *http.Request, target *zerolog.Event) *zerolog.Event {
	for _, cookie := range req.Cookies() {
		target.Str(fmt.Sprintf("cookie_%s", cookie.Name), cookie.Value)
	}
	return target
}

// CoreProxy is a minimum common functionality needed
// to proxy requests to APIGuard to different backends/APIs.
// It has only methods for performing request and request stream
// (Server-side events).
type CoreProxy struct {
	BackendURL   *url.URL
	FrontendURL  *url.URL
	client       *http.Client
	apiReporting APIReportingConf
}

func (proxy *CoreProxy) transformRedirect(headers http.Header) error {
	for name, vals := range headers {
		if name == "Location" {
			redirectURL, err := url.Parse(vals[0])
			if err != nil {
				return err
			}
			// situations like this:
			// APIGuard provides access to KonText via http://localhost:3010/services/kontext
			// External KonText API URL is https://www.korpus.cz/kontext-api/v0.17
			// Now KonText wants to redirect to https://localhost:8195/kontext-api/v0.17/query
			// => we have to replace Host
			if redirectURL.Host == proxy.BackendURL.Host {
				redirectURL.Host = proxy.FrontendURL.Host
			}
			headers[name] = []string{redirectURL.String()}
			break
		}
	}
	return nil
}

// BackendError represents a failure to communicate with a backend
// (e.g. the backend is down or it does not respond in time). It carries
// a proper HTTP status for a gateway (502 or 504).
type BackendError struct {
	Err    error
	Status int
}

func (e *BackendError) Error() string {
	return e.Err.Error()
}

func (e *BackendError) Unwrap() error {
	return e.Err
}

// StatusClientClosedRequest is a non-standard status (introduced by nginx)
// for requests cancelled because the client closed the connection.
const StatusClientClosedRequest = 499

// IsCanceled tests whether the error was caused by a cancelled request
// (typically because the client closed the connection).
func IsCanceled(err error) bool {
	return errors.Is(err, context.Canceled)
}

// LogBackendError creates a log event for an error of a backend request.
// Requests cancelled by the client are not real errors (e.g. a user
// just left the page) so they are logged on the debug level only.
func LogBackendError(err error) *zerolog.Event {
	if IsCanceled(err) {
		return log.Debug().Err(err)
	}
	return log.Error().Err(err)
}

// NewBackendError wraps an error of a failed backend request (i.e. no HTTP
// response obtained) and sets a proper HTTP status for it.
func NewBackendError(err error) *BackendError {
	var netErr net.Error
	if IsCanceled(err) {
		return &BackendError{Err: err, Status: StatusClientClosedRequest}
	}
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &BackendError{Err: err, Status: http.StatusGatewayTimeout}
	}
	return &BackendError{Err: err, Status: http.StatusBadGateway}
}

// ErrorStatus provides a proper HTTP status for an error returned while
// proxying a request. For errors caused by an unavailable backend,
// it returns 502 (or 504 for timeouts), for any other error 500.
func ErrorStatus(err error) int {
	var bErr *BackendError
	if errors.As(err, &bErr) {
		return bErr.Status
	}
	return http.StatusInternalServerError
}

// Request sends a request to the backend. Once the ctx is cancelled
// (e.g. the client disconnected), the backend request is cancelled too.
func (proxy *CoreProxy) Request(
	ctx context.Context,
	urlPath string,
	args url.Values,
	method string,
	headers http.Header,
	rbody io.Reader,
) *BackendProxiedResponse {

	targetURL := proxy.BackendURL.JoinPath(urlPath)
	targetURL.RawQuery = args.Encode()
	req, err := http.NewRequestWithContext(ctx, method, targetURL.String(), rbody)
	if err != nil {
		return &BackendProxiedResponse{
			BodyReader: EmptyReadCloser{},
			Headers:    http.Header{},
			StatusCode: http.StatusInternalServerError,
			Err:        err,
		}
	}
	req.Header = headers
	resp, err := proxy.client.Do(req)
	if err != nil {
		bErr := NewBackendError(err)
		return &BackendProxiedResponse{
			BodyReader: EmptyReadCloser{},
			Headers:    http.Header{},
			StatusCode: bErr.Status,
			Err:        bErr,
		}
	}
	log.Debug().
		Str("url", targetURL.String()).
		Err(err).
		Int("status", resp.StatusCode).
		Msgf(">>> Proxy request >>>")

	ansHeaders := resp.Header
	proxy.transformRedirect(ansHeaders)
	return &BackendProxiedResponse{
		BodyReader: resp.Body,
		Headers:    ansHeaders,
		StatusCode: resp.StatusCode,
		Err:        nil,
	}
}

// RequestStream sends a request to the backend expecting a streamed
// response. Once the ctx is cancelled (e.g. the client disconnected),
// the backend request is cancelled too.
func (proxy *CoreProxy) RequestStream(
	ctx context.Context,
	urlPath string,
	args url.Values,
	method string,
	headers http.Header,
	rbody io.Reader,
) *BackendProxiedStreamResponse {

	targetURL := proxy.BackendURL.JoinPath(urlPath)
	targetURL.RawQuery = args.Encode()
	req, err := http.NewRequestWithContext(ctx, method, targetURL.String(), rbody)
	if err != nil {
		return &BackendProxiedStreamResponse{
			BodyReader: EmptyReadCloser{},
			Headers:    http.Header{},
			StatusCode: http.StatusInternalServerError,
			Err:        err,
		}
	}
	req.Header = headers
	resp, err := proxy.client.Do(req)
	if err != nil {
		bErr := NewBackendError(err)
		return &BackendProxiedStreamResponse{
			BodyReader: EmptyReadCloser{},
			Headers:    http.Header{},
			StatusCode: bErr.Status,
			Err:        bErr,
		}
	}
	log.Debug().
		Str("url", targetURL.String()).
		Err(err).
		Int("status", resp.StatusCode).
		Msgf(">>> Proxy request >>>")

	ansHeaders := resp.Header
	proxy.transformRedirect(ansHeaders)
	return &BackendProxiedStreamResponse{
		BodyReader: resp.Body,
		Headers:    ansHeaders,
		StatusCode: resp.StatusCode,
		Err:        nil,
	}
}

func (proxy *CoreProxy) IsFirstPartyAPICall(hd http.Header) bool {
	if proxy.apiReporting.HeaderName != "" {
		key := hd.Get(proxy.apiReporting.HeaderName)

		if proxy.apiReporting.Secret != "" {
			valid, err := analysis.ValidateAPIReportingKey(
				proxy.apiReporting.AppID,
				proxy.apiReporting.Secret,
				key,
				time.Now().UTC(),
				proxy.apiReporting.RefreshInterval,
			)
			if err != nil {
				log.Error().Err(err).Msg("failed to validate API reporting key")
				return false
			}
			return valid

		} else {
			return proxy.apiReporting.ExpectedValue != "" && proxy.apiReporting.ExpectedValue == key
		}

	} else {
		return false
	}
}

func NewCoreProxy(conf GeneralProxyConf) (*CoreProxy, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = httpclient.TransportMaxIdleConns
	transport.MaxConnsPerHost = httpclient.TransportMaxConnsPerHost
	transport.MaxIdleConnsPerHost = httpclient.TransportMaxIdleConnsPerHost
	transport.IdleConnTimeout = time.Duration(conf.IdleConnTimeoutSecs) * time.Second
	backendURL, err := url.Parse(conf.BackendURL)
	if err != nil {
		return nil, fmt.Errorf("failed to create APIProxy: %w", err)
	}
	frontendURL, err := url.Parse(conf.FrontendURL)
	if err != nil {
		return nil, fmt.Errorf("failed to create APIProxy: %w", err)
	}
	var apiReportingConf APIReportingConf
	if conf.APIReporting.HeaderName == "" {
		log.Warn().
			Str("backend", conf.BackendURL).
			Msg("apiReporting for a CoreProxy not set - it won't be able to report first party API use in logs")

	} else {
		apiReportingConf = conf.APIReporting
	}
	return &CoreProxy{
		BackendURL:  backendURL,
		FrontendURL: frontendURL,
		client: &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Timeout:   time.Duration(conf.ReqTimeoutSecs) * time.Second,
			Transport: transport,
		},
		apiReporting: apiReportingConf,
	}, nil
}
