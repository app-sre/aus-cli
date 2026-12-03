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
	"maps"
	"slices"

	"github.com/app-sre/aus-cli/pkg/ocm"
	sdk "github.com/openshift-online/ocm-sdk-go"
	csv1 "github.com/openshift-online/ocm-sdk-go/clustersmgmt/v1"
)

// MissingGateAgreements checks the latest available patch in each eligible minor
// stream, or just the requested stream when one is specified.
func (c *ClusterInfo) MissingGateAgreements(yStream string, connection *sdk.Connection) ([]*csv1.VersionGate, error) {
	targets, err := c.yStreamUpgradeTargets()
	if err != nil {
		return nil, err
	}

	var missing []*csv1.VersionGate
	seen := make(map[string]bool)
	for _, stream := range slices.Sorted(maps.Keys(targets)) {
		if yStream != "" && stream != yStream {
			continue
		}
		target := targets[stream].Original()
		gates, err := ocm.MissingVersionGates(c.Cluster, target, connection)
		if err != nil {
			return nil, fmt.Errorf("check upgrade to %s for cluster %s: %w", target, c.Cluster.Name(), err)
		}
		for _, gate := range gates {
			if prefix := gate.VersionRawIDPrefix(); yStream != "" && prefix != "" && prefix != yStream {
				continue
			}
			if !seen[gate.ID()] {
				seen[gate.ID()] = true
				missing = append(missing, gate)
			}
		}
	}
	return missing, nil
}

func AckAllGatesForYStream(cluster *ClusterInfo, yStream string, connection *sdk.Connection, dryRun bool) ([]*csv1.VersionGateAgreement, error) {
	agreements := []*csv1.VersionGateAgreement{}
	if yStream == "" {
		return agreements, nil
	}
	unackedGates, err := cluster.MissingGateAgreements(yStream, connection)
	if err != nil {
		return nil, err
	}
	for _, gate := range unackedGates {
		agreement, err := ocm.AckVersionGate(cluster.Cluster, gate, connection, dryRun)
		if err != nil {
			return nil, err
		}
		agreements = append(agreements, agreement)
	}
	return agreements, nil
}
