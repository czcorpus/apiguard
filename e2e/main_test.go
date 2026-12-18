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

// Package e2e contains end-to-end tests running a real APIGuard binary
// against a fake backend (see testkit). Run them with `make e2e`.
package e2e

import (
	"os"
	"testing"

	"github.com/czcorpus/apiguard/testkit/harness"
)

func TestMain(m *testing.M) {
	os.Exit(harness.RunMain(m, "github.com/czcorpus/apiguard"))
}
