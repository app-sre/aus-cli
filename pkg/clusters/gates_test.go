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
	"encoding/json"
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
		targetStream  = "4.20"
		targetPatch   = "4.20.10"
		ocpGateID     = "48cb649e-f0bc-11f0-a0b8-0a580a82028c"
		wifGateID     = "a6b938ad-f0b5-11f0-a0b8-0a580a82028c"
		majorStream   = "5.0"
		majorPatch    = "5.0.10"
	)
	gateResponse := func(gateID, prefix string) string {
		return fmt.Sprintf(`{"kind":"Error","id":"400","code":"CLUSTERS-MGMT-400","reason":"missing gate agreements","details":[{"kind":"VersionGate","id":%q,"version_raw_id_prefix":%q}]}`, gateID, prefix)
	}
	tests := []struct {
		name             string
		cloudProvider    string
		hcp              bool
		dryRun           bool
		stream           string
		patch            string
		validationStatus int
		validationBody   string
		writeStatus      int
		wantGateID       string
		wantWrites       int32
		wantError        string
	}{
		{
			name:          "AWS Classic acknowledges the OCP gate without selecting the WIF gate",
			cloudProvider: "aws",
			stream:        targetStream, patch: targetPatch, validationStatus: http.StatusBadRequest,
			validationBody: gateResponse(ocpGateID, targetStream), wantGateID: ocpGateID, wantWrites: 1,
		},
		{
			name:          "Google Cloud Classic acknowledges an applicable WIF gate",
			cloudProvider: "gcp",
			stream:        targetStream, patch: targetPatch, validationStatus: http.StatusBadRequest,
			validationBody: gateResponse(wifGateID, targetStream), wantGateID: wifGateID, wantWrites: 1,
		},
		{
			name:          "Google Cloud hosted control plane dry run reports a 5.0 gate",
			cloudProvider: "gcp", hcp: true, dryRun: true,
			stream: majorStream, patch: majorPatch, validationStatus: http.StatusBadRequest,
			validationBody: gateResponse(wifGateID, majorStream), wantGateID: wifGateID,
		},
		{
			name:          "hosted control plane acknowledges a 5.0 gate",
			cloudProvider: "aws", hcp: true,
			stream: majorStream, patch: majorPatch, validationStatus: http.StatusBadRequest,
			validationBody: gateResponse(ocpGateID, majorStream), wantGateID: ocpGateID, wantWrites: 1,
		},
		{
			name:   "later 4.2x minor has no pending gates",
			stream: "4.29", patch: "4.29.3", validationStatus: http.StatusNoContent,
		},
		{
			name:   "unavailable minor version performs no calls",
			stream: "4.22",
		},
		{
			name:   "validation error prevents gate writes",
			stream: targetStream, patch: targetPatch, validationStatus: http.StatusBadRequest,
			validationBody: `{"id":"400","reason":"upgrade not available","details":[{"version":"4.20.10"}]}`,
			wantError:      "upgrade not available",
		},
		{
			name:   "an empty acknowledgment error is still a failure",
			stream: targetStream, patch: targetPatch, validationStatus: http.StatusBadRequest,
			validationBody: gateResponse(ocpGateID, targetStream), wantGateID: ocpGateID,
			wantWrites: 1, writeStatus: http.StatusForbidden, wantError: "unexpected status 403 acknowledging gate",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var validations, writes atomic.Int32
			policyPath := clusterPath + "/upgrade_policies"
			if test.hcp {
				policyPath = clusterPath + "/control_plane/upgrade_policies"
			}
			connection := mockGateConnection(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodPost {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				switch r.URL.Path {
				case policyPath:
					validations.Add(1)
					var policy struct {
						Version      string `json:"version"`
						ScheduleType string `json:"schedule_type"`
						UpgradeType  string `json:"upgrade_type"`
					}
					if err := json.NewDecoder(r.Body).Decode(&policy); err != nil {
						t.Errorf("decode validation request: %v", err)
					}
					if r.URL.Query().Get("dryRun") != "true" || policy.Version != test.patch || policy.ScheduleType != "manual" {
						t.Errorf("unexpected validation request %s: %+v", r.URL, policy)
					}
					if test.hcp && policy.UpgradeType != "ControlPlane" {
						t.Errorf("unexpected upgrade type %q", policy.UpgradeType)
					}
					if test.validationStatus == 0 {
						t.Error("unexpected upgrade validation")
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					w.WriteHeader(test.validationStatus)
					if test.validationBody != "" {
						_, _ = fmt.Fprint(w, test.validationBody)
					}
				case agreementPath:
					writes.Add(1)
					agreement, err := csv1.UnmarshalVersionGateAgreement(r.Body)
					if err != nil {
						t.Errorf("decode gate agreement: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if agreement.VersionGate().ID() != test.wantGateID {
						t.Errorf("unexpected gate acknowledgment for %q", agreement.VersionGate().ID())
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if test.writeStatus != 0 {
						w.WriteHeader(test.writeStatus)
						return
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, `{"version_gate":{"id":%q}}`, test.wantGateID)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			cluster, err := csv1.NewCluster().ID("test-cluster").Name("test-cluster").
				CloudProvider(csv1.NewCloudProvider().ID(test.cloudProvider)).
				Hypershift(csv1.NewHypershift().Enabled(test.hcp)).
				Version(csv1.NewVersion().RawID("4.19.12").
					AvailableUpgrades("4.19.13", targetPatch, "4.20.9", "4.29.3", majorPatch, "5.0.9")).Build()
			if err != nil {
				t.Fatal(err)
			}
			agreements, err := AckAllGatesForYStream(&ClusterInfo{Cluster: cluster}, test.stream, connection, test.dryRun)
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Errorf("expected error containing %q, got %v", test.wantError, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if test.wantGateID != "" && test.wantError == "" {
				if len(agreements) != 1 || agreements[0].VersionGate().ID() != test.wantGateID {
					t.Errorf("expected one agreement for %s, got %v", test.wantGateID, agreements)
				}
			} else if len(agreements) != 0 {
				t.Errorf("expected no agreements, got %v", agreements)
			}
			if want := int32(1); test.validationStatus != 0 && validations.Load() != want {
				t.Errorf("made %d validation requests, want %d", validations.Load(), want)
			}
			if writes.Load() != test.wantWrites {
				t.Errorf("made %d gate agreement writes, want %d", writes.Load(), test.wantWrites)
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
