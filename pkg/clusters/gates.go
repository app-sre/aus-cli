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
	"fmt"

	"github.com/app-sre/aus-cli/pkg/ocm"
	sdk "github.com/openshift-online/ocm-sdk-go"
	csv1 "github.com/openshift-online/ocm-sdk-go/clustersmgmt/v1"
)

// MissingGateAgreements returns the applicable, unacknowledged gates by cluster ID.
// An empty yStream checks every available minor upgrade.
func MissingGateAgreements(clusters []*ClusterInfo, yStream string, connection *sdk.Connection) (map[string][]ocm.VersionGate, error) {
	eligible := make(map[string][]*csv1.Cluster)
	var clusterIDs []string
	for _, info := range clusters {
		streams, err := info.availableMinorUpgrades()
		if err != nil {
			return nil, err
		}
		if yStream != "" {
			if !streams[yStream] {
				continue
			}
			streams = map[string]bool{yStream: true}
		}
		if len(streams) == 0 {
			continue
		}
		clusterIDs = append(clusterIDs, info.Cluster.ID())
		for stream := range streams {
			eligible[stream] = append(eligible[stream], info.Cluster)
		}
	}

	missing := make(map[string][]ocm.VersionGate)
	if len(eligible) == 0 {
		return missing, nil
	}
	gates, err := ocm.GetVersionGates(connection)
	if err != nil {
		return nil, err
	}
	matches := make(map[string]map[string]bool)
	for _, gate := range gates {
		candidates := eligible[gate.VersionRawIDPrefix]
		if len(candidates) == 0 {
			continue
		}
		var matchingIDs map[string]bool
		// OCM ignores cluster_condition for STS-only gates.
		if condition := gate.ClusterCondition; condition != "" && !gate.STSOnly {
			matchingIDs = matches[condition]
			if matchingIDs == nil {
				matchingIDs, err = ocm.ClustersMatchingGateCondition(clusterIDs, condition, connection)
				if err != nil {
					return nil, fmt.Errorf("check applicability of gate %s: %w", gate.ID, err)
				}
				matches[condition] = matchingIDs
			}
		}
		for _, cluster := range candidates {
			if gate.STSOnly && !cluster.AWS().STS().Enabled() {
				continue
			}
			if matchingIDs != nil && !matchingIDs[cluster.ID()] {
				continue
			}
			missing[cluster.ID()] = append(missing[cluster.ID()], gate)
		}
	}

	for _, info := range clusters {
		id := info.Cluster.ID()
		gates := missing[id]
		if len(gates) == 0 {
			continue
		}
		agreed, err := ocm.GetAgreedVersionGateIDs(id, connection)
		if err != nil {
			return nil, fmt.Errorf("get gate agreements for cluster %s: %w", info.Cluster.Name(), err)
		}
		pending := gates[:0]
		for _, gate := range gates {
			if !agreed[gate.ID] {
				pending = append(pending, gate)
			}
		}
		missing[id] = pending
	}
	return missing, nil
}

func AckAllGatesForYStream(cluster *ClusterInfo, yStream string, connection *sdk.Connection, dryRun bool) ([]*csv1.VersionGateAgreement, error) {
	agreements := []*csv1.VersionGateAgreement{}
	if yStream == "" {
		return agreements, nil
	}
	pending, err := MissingGateAgreements([]*ClusterInfo{cluster}, yStream, connection)
	if err != nil {
		return nil, err
	}
	for _, gate := range pending[cluster.Cluster.ID()] {
		agreement, err := ocm.AckVersionGate(cluster.Cluster, gate, connection, dryRun)
		if err != nil {
			return nil, err
		}
		agreements = append(agreements, agreement)
	}
	return agreements, nil
}
