/*
Copyright (c) 2023 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openshift-online/ocm-cli/pkg/config"
)

func TestGetGatesListsOnlyApplicableGatesAcrossClouds(t *testing.T) {
	const wifGateID = "a6b938ad-f0b5-11f0-a0b8-0a580a82028c"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/accounts_mgmt/v1/subscriptions":
			_, _ = fmt.Fprint(w, `{"items":[{"id":"gcp-sub","cluster_id":"gcp-cluster"},{"id":"aws-sub","cluster_id":"aws-cluster"}]}`)
		case "GET /api/clusters_mgmt/v1/clusters":
			_, _ = fmt.Fprint(w, `{"items":[
				{"id":"gcp-cluster","name":"gcp-cluster","cloud_provider":{"id":"gcp"},
				 "version":{"raw_id":"4.19.55","available_upgrades":["4.20.18"]}},
				{"id":"aws-cluster","name":"aws-cluster","cloud_provider":{"id":"aws"},"aws":{"sts":{"enabled":true}},
				 "hypershift":{"enabled":true},"version":{"raw_id":"4.19.55","available_upgrades":["4.20.46"]}}
			]}`)
		case "GET /api/accounts_mgmt/v1/organizations/test-org":
			_, _ = fmt.Fprint(w, `{"id":"test-org","name":"Test Organization"}`)
		case "GET /api/accounts_mgmt/v1/organizations/test-org/labels":
			_, _ = fmt.Fprint(w, `{"items":[]}`)
		case "POST /api/clusters_mgmt/v1/clusters/gcp-cluster/upgrade_policies":
			if r.URL.Query().Get("dryRun") != "true" {
				t.Error("Google Cloud upgrade validation must use dryRun=true")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprintf(w, `{"id":"400","reason":"missing gate agreements","details":[
				{"kind":"VersionGate","id":%q,"version_raw_id_prefix":"4.20","description":"Update WIF configuration"}
			]}`, wifGateID)
		case "POST /api/clusters_mgmt/v1/clusters/aws-cluster/control_plane/upgrade_policies":
			if r.URL.Query().Get("dryRun") != "true" {
				t.Error("hosted control plane upgrade validation must use dryRun=true")
			}
			var policy struct {
				NextRun time.Time `json:"next_run"`
			}
			if err := json.NewDecoder(r.Body).Decode(&policy); err != nil {
				t.Errorf("decode hosted control plane upgrade policy: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !policy.NextRun.After(time.Now()) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprint(w, `{"id":"400","code":"CLUSTERS-MGMT-400","reason":"Missing mandatory field 'next_run' when setting manual upgrade policy"}`)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected OCM request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	claims := fmt.Sprintf(`{"typ":"Bearer","exp":%d}`, time.Now().Add(time.Hour).Unix())
	token := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + "."
	cfg, err := json.Marshal(config.Config{URL: server.URL, TokenURL: server.URL + "/token", AccessToken: token})
	if err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(t.TempDir(), "ocm.json")
	if err := os.WriteFile(configFile, cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OCM_CONFIG", configFile)

	var output bytes.Buffer
	root.SetOut(&output)
	root.SetArgs([]string{"get", "gates", "--org-id", "test-org"})
	t.Cleanup(func() {
		root.SetOut(nil)
		root.SetArgs(nil)
	})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "aws-cluster") {
		t.Errorf("AWS cluster has no pending gate, got output:\n%s", &output)
	}
	if !strings.Contains(output.String(), "gcp-cluster") || !strings.Contains(output.String(), wifGateID) {
		t.Errorf("missing the Google Cloud WIF gate from output:\n%s", &output)
	}
}
