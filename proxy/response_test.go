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

package proxy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSSEEventHasError(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"data chunk", []string{`data: {"entries":{"freqs":[]},"chunkNum":1,"totalChunks":3}`}, false},
		{"empty error", []string{`data: {"entries":{},"error":""}`}, false},
		{"null error", []string{`data: {"error":null}`}, false},
		{"string error", []string{`data: {"error":"CorpInfoNotFound"}`}, true},
		{"chunk with error", []string{`event: DataTile-1.0`, `data: {"entries":{},"chunkNum":1,"error":"failed"}`}, true},
		{"object error", []string{`data: {"error":{"message":"failed"}}`}, true},
		{"multiline data", []string{`data: {"error":`, `data: "failed"}`}, true},
		{"not JSON", []string{`data: 1734430000`}, false},
		{"no data", []string{`event: close`}, false},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, sseEventHasError(c.lines), c.name)
	}
}
