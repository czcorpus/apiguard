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

// Command fakebackend runs a fake backend standing in for any API
// proxied by APIGuard. Its behavior is controlled via the HTTP control
// API (see the testkit/fakebackend package), e.g.:
//
//	fakebackend -addr :8090 -rules rules.json
//	curl -X POST localhost:8090/_control/rules \
//	  -d '{"match": {"pathPrefix": "/freqs"}, "action": {"status": 500, "json": {"error": "failed"}}}'
//	curl localhost:8090/_control/requests
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/czcorpus/apiguard/testkit/fakebackend"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "address to listen on")
	rulesPath := flag.String("rules", "", "a JSON file with initial rules (a rule or an array of rules)")
	flag.Parse()

	srv := fakebackend.New()
	if *rulesPath != "" {
		if err := srv.LoadRules(*rulesPath); err != nil {
			fmt.Fprintf(os.Stderr, "failed to load rules: %s\n", err)
			os.Exit(1)
		}
	}
	log.Printf("fake backend listening at %s (control API: %s)", *addr, fakebackend.ControlPathPrefix)
	if err := http.ListenAndServe(*addr, srv); err != nil {
		log.Fatal(err)
	}
}
