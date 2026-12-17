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

package interop

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWriteStreamingError(t *testing.T) {
	var buff bytes.Buffer
	err := WriteStreamingError(&buff, "DataTile-3.1", `backend "foo" failed`, http.StatusBadGateway)
	assert.NoError(t, err)
	assert.Equal(
		t,
		"event: DataTile-3.1\ndata: {\"error\":\"backend \\\"foo\\\" failed\",\"code\":502}\n\n",
		buff.String(),
	)
}
