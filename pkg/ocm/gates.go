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

package ocm

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/app-sre/aus-cli/pkg/output"
	sdk "github.com/openshift-online/ocm-sdk-go"
	csv1 "github.com/openshift-online/ocm-sdk-go/clustersmgmt/v1"
	ocmerrors "github.com/openshift-online/ocm-sdk-go/errors"
)

const versionGatePageSize = 100

// VersionGate includes cluster_condition, which the pinned OCM SDK does not decode.
type VersionGate struct {
	ID                 string `json:"id"`
	VersionRawIDPrefix string `json:"version_raw_id_prefix"`
	Description        string `json:"description"`
	DocumentationURL   string `json:"documentation_url"`
	STSOnly            bool   `json:"sts_only"`
	ClusterCondition   string `json:"cluster_condition"`
}

func GetVersionGates(connection *sdk.Connection) ([]VersionGate, error) {
	var gates []VersionGate
	for page := 1; ; page++ {
		response, err := connection.Get().Path("/api/clusters_mgmt/v1/version_gates").
			Parameter("page", page).Parameter("size", versionGatePageSize).Send()
		if err != nil {
			return nil, err
		}
		if response.Status() != http.StatusOK {
			apiError, err := ocmerrors.UnmarshalErrorStatus(response.Bytes(), response.Status())
			if err != nil {
				return nil, fmt.Errorf("list version gates returned HTTP %d: %w", response.Status(), err)
			}
			return nil, apiError
		}
		var result struct {
			Items []VersionGate `json:"items"`
		}
		if err := json.Unmarshal(response.Bytes(), &result); err != nil {
			return nil, fmt.Errorf("decode version gates: %w", err)
		}
		gates = append(gates, result.Items...)
		if len(result.Items) < versionGatePageSize {
			return gates, nil
		}
	}
}

func GetAgreedVersionGateIDs(clusterID string, connection *sdk.Connection) (map[string]bool, error) {
	agreements := connection.ClustersMgmt().V1().Clusters().Cluster(clusterID).GateAgreements()
	ids := make(map[string]bool)
	for page := 1; ; page++ {
		response, err := agreements.List().Page(page).Size(versionGatePageSize).Send()
		if err != nil {
			return nil, err
		}
		items := response.Items().Slice()
		for _, agreement := range items {
			ids[agreement.VersionGate().ID()] = true
		}
		if len(items) < versionGatePageSize {
			return ids, nil
		}
	}
}

// ClustersMatchingGateCondition asks OCM to evaluate the catalog's search
// expression. Limit the ID list per request to keep the URL short.
func ClustersMatchingGateCondition(clusterIDs []string, condition string, connection *sdk.Connection) (map[string]bool, error) {
	matching := make(map[string]bool)
	for batch := range slices.Chunk(clusterIDs, 25) {
		search := fmt.Sprintf("id in ('%s') and (%s)", strings.Join(batch, "', '"), condition)
		response, err := connection.ClustersMgmt().V1().Clusters().List().
			Search(search).Size(len(batch)).Parameter("fields", "id").Send()
		if err != nil {
			return nil, err
		}
		for _, cluster := range response.Items().Slice() {
			matching[cluster.ID()] = true
		}
	}
	return matching, nil
}

func AckVersionGate(cluster *csv1.Cluster, gate VersionGate, connection *sdk.Connection, dryRun bool) (*csv1.VersionGateAgreement, error) {
	agreement, err := csv1.NewVersionGateAgreement().
		VersionGate(csv1.NewVersionGate().ID(gate.ID)).
		Build()
	if err != nil {
		return nil, err
	}

	output.Log(dryRun, "Apply agreement for gate %s to cluster %s\n", gate.ID, cluster.Name())
	if dryRun {
		return agreement, nil
	}
	response, err := connection.ClustersMgmt().V1().Clusters().Cluster(cluster.ID()).
		GateAgreements().Add().Body(agreement).Send()
	if err != nil {
		return nil, err
	}
	if status := response.Status(); status < http.StatusOK || status >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("unexpected status %d acknowledging gate %s for cluster %s", status, gate.ID, cluster.Name())
	}
	if created := response.Body(); created != nil {
		return created, nil
	}
	return agreement, nil
}
