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
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/app-sre/aus-cli/pkg/output"
	sdk "github.com/openshift-online/ocm-sdk-go"
	csv1 "github.com/openshift-online/ocm-sdk-go/clustersmgmt/v1"
	ocmerrors "github.com/openshift-online/ocm-sdk-go/errors"
)

// MissingVersionGates asks OCM to validate the upgrade without scheduling it.
// OCM reports the applicable, unacknowledged gates in the validation error details.
func MissingVersionGates(cluster *csv1.Cluster, version string, connection *sdk.Connection) ([]*csv1.VersionGate, error) {
	if cluster.Hypershift().Enabled() {
		// OCM requires a future next_run for manual control-plane policies, even in dry runs.
		policy, err := csv1.NewControlPlaneUpgradePolicy().
			UpgradeType("ControlPlane").ScheduleType("manual").Version(version).
			NextRun(time.Now().UTC().Add(time.Hour)).Build()
		if err != nil {
			return nil, err
		}
		response, err := connection.ClustersMgmt().V1().Clusters().Cluster(cluster.ID()).
			ControlPlane().UpgradePolicies().Add().Parameter("dryRun", true).Body(policy).Send()
		return gatesFromValidation(response.Status(), err)
	}

	policy, err := csv1.NewUpgradePolicy().ScheduleType("manual").Version(version).Build()
	if err != nil {
		return nil, err
	}
	response, err := connection.ClustersMgmt().V1().Clusters().Cluster(cluster.ID()).
		UpgradePolicies().Add().Parameter("dryRun", true).Body(policy).Send()
	return gatesFromValidation(response.Status(), err)
}

func gatesFromValidation(status int, err error) ([]*csv1.VersionGate, error) {
	if err == nil {
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			return nil, fmt.Errorf("unexpected upgrade validation status %d", status)
		}
		return nil, nil
	}
	var apiError *ocmerrors.Error
	if status != http.StatusBadRequest || !errors.As(err, &apiError) {
		return nil, err
	}
	details, ok := apiError.GetDetails()
	if !ok {
		return nil, err
	}
	data, marshalErr := json.Marshal(details)
	if marshalErr != nil {
		return nil, err
	}
	gates, decodeErr := csv1.UnmarshalVersionGateList(data)
	if decodeErr != nil || len(gates) == 0 {
		return nil, err
	}
	for _, gate := range gates {
		if gate.ID() == "" {
			return nil, err
		}
	}
	return gates, nil
}

func AckVersionGate(cluster *csv1.Cluster, gate *csv1.VersionGate, connection *sdk.Connection, dryRun bool) (*csv1.VersionGateAgreement, error) {
	agreement, err := csv1.NewVersionGateAgreement().
		VersionGate(csv1.NewVersionGate().ID(gate.ID())).
		Build()
	if err != nil {
		return nil, err
	}

	output.Log(dryRun, "Apply agreement for gate %s to cluster %s\n", gate.ID(), cluster.Name())
	if dryRun {
		return agreement, nil
	}
	response, err := connection.ClustersMgmt().V1().Clusters().Cluster(cluster.ID()).
		GateAgreements().Add().Body(agreement).Send()
	if err != nil {
		return nil, err
	}
	if status := response.Status(); status < http.StatusOK || status >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("unexpected status %d acknowledging gate %s for cluster %s", status, gate.ID(), cluster.Name())
	}
	if created := response.Body(); created != nil {
		return created, nil
	}
	return agreement, nil
}
