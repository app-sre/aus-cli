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

package clusters

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/openshift-online/ocm-sdk-go"
	csv1 "github.com/openshift-online/ocm-sdk-go/clustersmgmt/v1"
)

func TestAckAllGatesForYStream(t *testing.T) {
	const (
		clusterPath   = "/api/clusters_mgmt/v1/clusters/test-cluster"
		agreementPath = clusterPath + "/gate_agreements"
		condition     = "gcp.authentication.wif_config_id != ''"
		ocpGate       = "ocp-4.20"
		wifGate       = "wif-4.20"
		stsGate       = "sts-5.0"
	)
	tests := []struct {
		name                  string
		stream                string
		wif, sts, hcp, dryRun bool
		agreedGate            string
		wantGate              string
		matchError            bool
		writeError            bool
	}{
		{name: "AWS does not acknowledge the WIF gate", stream: "4.20", wantGate: ocpGate},
		{name: "Google Cloud acknowledges its WIF gate", stream: "4.20", wif: true, agreedGate: ocpGate, wantGate: wifGate},
		{name: "hosted control plane dry run finds a 5.0 STS gate", stream: "5.0", sts: true, hcp: true, dryRun: true, wantGate: stsGate},
		{name: "later 4.2x minor has no gates", stream: "4.29"},
		{name: "unavailable minor version performs no calls", stream: "4.22"},
		{name: "a condition lookup error stops before acknowledging anything", stream: "4.20", matchError: true},
		{name: "an empty acknowledgment error is still a failure", stream: "4.20", wantGate: ocpGate, writeError: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var writes atomic.Int32
			connection := mockGateConnection(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if test.stream == "4.22" {
					t.Errorf("unexpected request for unavailable upgrade: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch r.Method + " " + r.URL.Path {
				case "GET /api/clusters_mgmt/v1/version_gates":
					_, _ = fmt.Fprintf(w, `{"items":[
						{"id":%q,"version_raw_id_prefix":"4.20","cluster_condition":%q},
						{"id":%q,"version_raw_id_prefix":"4.20"},
						{"id":%q,"version_raw_id_prefix":"5.0","sts_only":true,"cluster_condition":%q}
					]}`, wifGate, condition, ocpGate, stsGate, condition)
				case "GET /api/clusters_mgmt/v1/clusters":
					if test.stream != "4.20" || r.URL.Query().Get("search") != "id in ('test-cluster') and ("+condition+")" {
						t.Errorf("unexpected condition lookup: %s", r.URL)
					}
					if test.matchError {
						w.WriteHeader(http.StatusBadRequest)
						_, _ = fmt.Fprint(w, `{"id":"400","reason":"invalid gate condition"}`)
						return
					}
					if test.wif {
						_, _ = fmt.Fprint(w, `{"items":[{"id":"test-cluster"}]}`)
					} else {
						_, _ = fmt.Fprint(w, `{"items":[]}`)
					}
				case "GET " + agreementPath:
					if test.agreedGate != "" {
						_, _ = fmt.Fprintf(w, `{"items":[{"id":"old-agreement","version_gate":{"id":%q}}]}`, test.agreedGate)
					} else {
						_, _ = fmt.Fprint(w, `{"items":[]}`)
					}
				case "POST " + agreementPath:
					writes.Add(1)
					agreement, err := csv1.UnmarshalVersionGateAgreement(r.Body)
					if err != nil {
						t.Errorf("decode gate agreement: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if agreement.VersionGate().ID() != test.wantGate {
						t.Errorf("acknowledged gate %q, want %q", agreement.VersionGate().ID(), test.wantGate)
					}
					if test.writeError {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, `{"version_gate":{"id":%q}}`, test.wantGate)
				default:
					t.Errorf("unexpected OCM request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			cluster, err := csv1.NewCluster().ID("test-cluster").Name("test-cluster").
				AWS(csv1.NewAWS().STS(csv1.NewSTS().Enabled(test.sts))).
				Hypershift(csv1.NewHypershift().Enabled(test.hcp)).
				Version(csv1.NewVersion().RawID("4.19.12").
					AvailableUpgrades("4.19.13", "4.20.9", "4.20.10", "4.29.3", "5.0.10")).Build()
			if err != nil {
				t.Fatal(err)
			}
			agreements, err := AckAllGatesForYStream(&ClusterInfo{Cluster: cluster}, test.stream, connection, test.dryRun)
			switch {
			case test.matchError:
				if err == nil || !strings.Contains(err.Error(), "invalid gate condition") {
					t.Errorf("expected the condition lookup error, got %v", err)
				}
			case test.writeError:
				if err == nil || !strings.Contains(err.Error(), "unexpected status 403 acknowledging gate") {
					t.Errorf("expected the acknowledgment error, got %v", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if test.wantGate != "" {
					if len(agreements) != 1 || agreements[0].VersionGate().ID() != test.wantGate {
						t.Errorf("expected one agreement for %s, got %v", test.wantGate, agreements)
					}
				} else if len(agreements) != 0 {
					t.Errorf("expected no agreements, got %v", agreements)
				}
			}
			var wantWrites int32
			if test.wantGate != "" && !test.dryRun {
				wantWrites = 1
			}
			if writes.Load() != wantWrites {
				t.Errorf("made %d gate agreement writes, want %d", writes.Load(), wantWrites)
			}
		})
	}
}

func mockGateConnection(t *testing.T, handler http.HandlerFunc) *sdk.Connection {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	// The SDK needs an unexpired access token. The mock server accepts any token.
	claims := fmt.Sprintf(`{"typ":"Bearer","exp":%d}`, time.Now().Add(time.Hour).Unix())
	token := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(claims)) + "."
	connection, err := sdk.NewConnectionBuilder().URL(server.URL).TokenURL(server.URL + "/token").Tokens(token).Build()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
	})
	return connection
}
