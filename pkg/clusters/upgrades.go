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
	"regexp"

	semver "github.com/Masterminds/semver/v3"
	"github.com/app-sre/aus-cli/pkg/versions"
)

func (c *ClusterInfo) blockedVersionExpressions() ([]*regexp.Regexp, error) {
	if c.Policy == nil {
		return nil, fmt.Errorf("cluster %s has no policy", c.Cluster.ID())
	}
	return versions.ParsedBlockedVersionExpressions(c.Policy.Conditions.BlockedVersions)
}

func (c *ClusterInfo) AvailableUpgrades(considerBlockedVersions bool, additionalBlockedVersions []*regexp.Regexp) []string {
	if considerBlockedVersions {
		return c.Cluster.Version().AvailableUpgrades()
	}

	var upgrades []string
	clusterBlockedVersionExpressions, err := c.blockedVersionExpressions()
	if err != nil {
		return nil
	}
	for _, version := range c.Cluster.Version().AvailableUpgrades() {
		// check if the version is blocked on the cluster
		if versions.IsVersionBlocked(version, clusterBlockedVersionExpressions) {
			continue
		}
		// check if the version is blocked by other blockers (e.g. org level blockers)
		if versions.IsVersionBlocked(version, additionalBlockedVersions) {
			continue
		}
		upgrades = append(upgrades, version)
	}
	return upgrades
}

func (c *ClusterInfo) yStreamUpgradeTargets() (map[string]*semver.Version, error) {
	targets := make(map[string]*semver.Version)
	upgrades := c.Cluster.Version().AvailableUpgrades()
	if len(upgrades) == 0 {
		return targets, nil
	}
	currentVersion, err := semver.NewVersion(c.Cluster.Version().RawID())
	if err != nil {
		return nil, fmt.Errorf("cluster %s has an invalid OpenShift version: %w", c.Cluster.Name(), err)
	}
	for _, upgrade := range upgrades {
		version, err := semver.NewVersion(upgrade)
		if err != nil {
			return nil, fmt.Errorf("cluster %s has an invalid upgrade target %q: %w", c.Cluster.Name(), upgrade, err)
		}
		if version.Prerelease() != "" || version.LessThan(currentVersion) ||
			(version.Major() == currentVersion.Major() && version.Minor() == currentVersion.Minor()) {
			continue
		}
		stream := fmt.Sprintf("%d.%d", version.Major(), version.Minor())
		if target := targets[stream]; target == nil || version.GreaterThan(target) {
			targets[stream] = version
		}
	}
	return targets, nil
}
