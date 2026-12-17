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

package mquery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/czcorpus/apiguard/proxy"
	"github.com/stretchr/testify/assert"
)

func TestBackendErrorFromBodyKeepsStatus(t *testing.T) {
	err := backendErrorFromBody(
		strings.NewReader(`{"code":500,"error":"worker failed"}`),
		http.StatusInternalServerError,
	)
	assert.Equal(t, "worker failed", err.Error())
	assert.Equal(t, http.StatusInternalServerError, errorStatus(err))
}

func TestBackendErrorFromBodyNonJSON(t *testing.T) {
	err := backendErrorFromBody(strings.NewReader("Bad request"), http.StatusBadRequest)
	assert.Equal(t, "backend responded with status 400", err.Error())
	assert.Equal(t, http.StatusBadRequest, errorStatus(err))
}

func TestErrorStatusWrapped(t *testing.T) {
	err := fmt.Errorf(
		"failed to get lemma freqs: %w",
		backendErrorFromBody(strings.NewReader(`{"error":"invalid query"}`), http.StatusUnprocessableEntity),
	)
	assert.Equal(t, http.StatusUnprocessableEntity, errorStatus(err))
}

func TestErrorStatusWithoutBackendResponse(t *testing.T) {
	assert.Equal(t, http.StatusGatewayTimeout, errorStatus(proxy.NewBackendError(context.DeadlineExceeded)))
	assert.Equal(t, http.StatusInternalServerError, errorStatus(errors.New("something failed")))
}

func TestMergedPartsFirstError(t *testing.T) {
	parts := mergedParts{
		{Corpname: "a"},
		{Corpname: "b", Error: "backend unavailable", Code: http.StatusBadGateway},
		{Corpname: "c", Error: "worker failed", Code: http.StatusInternalServerError},
	}
	msg, code := parts.firstError()
	assert.Equal(t, "backend unavailable", msg)
	assert.Equal(t, http.StatusBadGateway, code)

	msg, code = mergedParts{{Corpname: "a"}}.firstError()
	assert.Equal(t, "", msg)
	assert.Equal(t, 0, code)
}
