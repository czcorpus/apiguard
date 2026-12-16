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

package wagstream

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNormalizeUnirespJSON(t *testing.T) {
	ans := normalizeErrorResponse(
		http.StatusInternalServerError,
		[]byte(`{"code": 500, "error": "corpus not found", "details": ["foo"]}`),
	)
	assert.Equal(t, streamingError{Error: "corpus not found", Code: 500, Details: []string{"foo"}}, ans)
}

func TestNormalizeMultiErrorJSON(t *testing.T) {
	ans := normalizeErrorResponse(http.StatusBadRequest, []byte(`{"code": 400, "errors": ["a", "b"]}`))
	assert.Equal(t, "a; b", ans.Error)
	assert.Equal(t, 400, ans.Code)
}

func TestNormalizePlainText(t *testing.T) {
	ans := normalizeErrorResponse(http.StatusTooManyRequests, []byte("Too Many Requests\n"))
	assert.Equal(t, streamingError{Error: "Too Many Requests", Code: 429}, ans)
}

func TestNormalizeHTML(t *testing.T) {
	ans := normalizeErrorResponse(http.StatusBadGateway, []byte("<html><body>502 Bad Gateway</body></html>"))
	assert.Equal(t, streamingError{Error: "Bad Gateway", Code: 502}, ans)
}

func TestNormalizeTooLongText(t *testing.T) {
	ans := normalizeErrorResponse(http.StatusInternalServerError, []byte(strings.Repeat("x", maxPlainErrorMsgLength+1)))
	assert.Equal(t, "Internal Server Error", ans.Error)
}

func TestNormalizeEmptyBodyAndJSONWithoutError(t *testing.T) {
	assert.Equal(t, "Not Found", normalizeErrorResponse(http.StatusNotFound, nil).Error)
	assert.Equal(t, "Not Found", normalizeErrorResponse(http.StatusNotFound, []byte(`{"foo": 1}`)).Error)
}

func TestIsErrorStatus(t *testing.T) {
	assert.False(t, isErrorStatus(0))
	assert.False(t, isErrorStatus(http.StatusOK))
	assert.False(t, isErrorStatus(http.StatusCreated))
	assert.True(t, isErrorStatus(http.StatusNotFound))
	assert.True(t, isErrorStatus(http.StatusTooManyRequests))
}
