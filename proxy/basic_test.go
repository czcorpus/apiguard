// Copyright 2026 Martin Zimandl <martin.zimandl@gmail.com>
// Copyright 2026 Department of Linguistics,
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
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestBackendErrorUnavailable(t *testing.T) {
	err := NewBackendError(errors.New("connect: connection refused"))
	assert.Equal(t, http.StatusBadGateway, err.Status)
	assert.Equal(t, "connect: connection refused", err.Error())
}

func TestBackendErrorTimeout(t *testing.T) {
	err := NewBackendError(&url.Error{Op: "Get", URL: "http://foo", Err: context.DeadlineExceeded})
	assert.Equal(t, http.StatusGatewayTimeout, err.Status)
}

func TestBackendErrorCanceled(t *testing.T) {
	err := NewBackendError(&url.Error{Op: "Get", URL: "http://foo", Err: context.Canceled})
	assert.Equal(t, StatusClientClosedRequest, err.Status)
	assert.True(t, IsCanceled(err))
	assert.True(t, IsCanceled(fmt.Errorf("failed to proxy request: %w", err)))
	assert.False(t, IsCanceled(NewBackendError(errors.New("connection refused"))))
}

func TestErrorStatus(t *testing.T) {
	bErr := NewBackendError(errors.New("connection refused"))
	assert.Equal(t, http.StatusBadGateway, ErrorStatus(bErr))
	// wrapped errors are recognized too
	assert.Equal(t, http.StatusBadGateway, ErrorStatus(fmt.Errorf("failed to process: %w", bErr)))
	assert.Equal(t, http.StatusInternalServerError, ErrorStatus(errors.New("some other error")))
}

func TestRequestToUnavailableBackend(t *testing.T) {
	backendURL, _ := url.Parse("http://127.0.0.1:1") // nothing listens here
	p := &CoreProxy{
		BackendURL: backendURL,
		client:     &http.Client{Timeout: time.Second},
	}
	resp := p.Request(context.Background(), "/foo", url.Values{}, http.MethodGet, http.Header{}, nil)
	assert.Error(t, resp.Error())
	assert.Equal(t, http.StatusBadGateway, resp.GetStatusCode())
	assert.Equal(t, http.StatusBadGateway, ErrorStatus(resp.Error()))
}
