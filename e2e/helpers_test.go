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
	"testing"

	"github.com/czcorpus/apiguard/testkit/harness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startMQuery starts APIGuard with a single MQuery service (ID 0)
// pointing to the fake backend. Optional conf overrides the service conf.
func startMQuery(t *testing.T, mode harness.Mode, conf map[string]any) *harness.Instance {
	t.Helper()
	return harness.Start(t, harness.Options{
		Mode:     mode,
		Services: []harness.Service{{Type: "mquery", Conf: conf}},
	})
}

// requireSingleTileError asserts that a tile received exactly one error
// event and returns it
func requireSingleTileError(t *testing.T, res *harness.StreamResult, tileID int) harness.TileError {
	t.Helper()
	errs := res.TileErrors(tileID, 0)
	require.Lenf(t, errs, 1, "expected a single error for tile %d, got:\n%s", tileID, res)
	return errs[0]
}

// requireTileData asserts that a tile received data (no error) and
// decodes the last data event into v
func requireTileData(t *testing.T, res *harness.StreamResult, tileID int, v any) {
	t.Helper()
	evts := res.Tile(tileID, 0)
	require.NotEmptyf(t, evts, "no data for tile %d:\n%s", tileID, res)
	assert.Emptyf(t, res.TileErrors(tileID, 0), "unexpected error for tile %d:\n%s", tileID, res)
	if v != nil {
		require.NoError(t, evts[len(evts)-1].JSON(v), "tile %d data: %s", tileID, evts[len(evts)-1].Data)
	}
}
