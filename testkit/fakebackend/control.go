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

package fakebackend

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// Control API (all paths are under ControlPathPrefix):
//
//	GET    /_control/rules          list rules
//	POST   /_control/rules          add a rule or an array of rules
//	PUT    /_control/rules          replace all the rules (a rule or an array)
//	DELETE /_control/rules          remove all the rules
//	DELETE /_control/rules/{id}     remove a rule
//	PUT    /_control/default        set the action for unmatched requests
//	GET    /_control/requests       list recorded requests (optional
//	                                filters: path, pathPrefix, pathContains, method)
//	DELETE /_control/requests       clear recorded requests
//	POST   /_control/reset          remove rules, requests and reset the default action
func (s *Server) serveControl(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, ControlPathPrefix)
	switch {
	case path == "rules" && req.Method == http.MethodGet:
		writeJSON(w, http.StatusOK, s.Rules())

	case path == "rules" && (req.Method == http.MethodPost || req.Method == http.MethodPut):
		rules, err := decodeRules(req.Body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if req.Method == http.MethodPut {
			s.ClearRules()
		}
		ids := make([]string, len(rules))
		for i, r := range rules {
			ids[i] = s.AddRule(r)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ids": ids})

	case path == "rules" && req.Method == http.MethodDelete:
		s.ClearRules()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case strings.HasPrefix(path, "rules/") && req.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "rules/")
		if !s.RemoveRule(id) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "rule not found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case path == "default" && req.Method == http.MethodPut:
		var a Action
		if err := json.NewDecoder(req.Body).Decode(&a); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		s.SetDefault(a)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case path == "requests" && req.Method == http.MethodGet:
		q := req.URL.Query()
		m := Match{
			Method:       q.Get("method"),
			Path:         q.Get("path"),
			PathPrefix:   q.Get("pathPrefix"),
			PathContains: q.Get("pathContains"),
		}
		writeJSON(w, http.StatusOK, s.Requests(m))

	case path == "requests" && req.Method == http.MethodDelete:
		s.ClearRequests()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	case path == "reset" && req.Method == http.MethodPost:
		s.Reset()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeJSON(
			w,
			http.StatusNotFound,
			map[string]string{"error": fmt.Sprintf("unknown control action %s %s", req.Method, req.URL.Path)},
		)
	}
}

// LoadRules adds rules from a JSON file (a rule or an array of rules)
func (s *Server) LoadRules(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	rules, err := decodeRules(f)
	if err != nil {
		return err
	}
	for _, r := range rules {
		s.AddRule(r)
	}
	return nil
}

// decodeRules accepts either a single rule or an array of rules
func decodeRules(body io.Reader) ([]Rule, error) {
	data, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '[' {
		var rules []Rule
		if err := json.Unmarshal(data, &rules); err != nil {
			return nil, fmt.Errorf("invalid rules: %w", err)
		}
		return rules, nil
	}
	var rule Rule
	if err := json.Unmarshal(data, &rule); err != nil {
		return nil, fmt.Errorf("invalid rule: %w", err)
	}
	return []Rule{rule}, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(value)
}
