/*
Copyright 2026 maeshinshin.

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

package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
)

// DefaultUIEgressPolicyName is the CiliumNetworkPolicy that lets ichor-ui reach its external OIDC providers. It
// exists only while the ichor-ui Deployment names an issuer or a TalosCluster of the namespace names an upstream.
const DefaultUIEgressPolicyName = "ichor-ui-oidc-egress"

const (
	uiContainerName = "ichor-ui"
	uiPodLabelValue = "ui-backend"
	envOIDCIssuer   = "ICHOR_OIDC_ISSUER"
	argOIDCIssuer   = "--oidc-issuer="
	// uiEgressInterval is the time between two reads of the Deployment. The controller's Role has no
	// `watch` on Deployments, so a change is picked up on this interval.
	uiEgressInterval = 30 * time.Second
)

// UIEgress keeps the CiliumNetworkPolicy of ichor-ui's egress to its external OIDC providers current.
// The issuer is the one the live ichor-ui Deployment is configured with, so the policy cannot drift from what
// ichor-ui dials, on every install path; the upstream providers are the TalosClusters' of the namespace. It writes
// a Kubernetes object in its own namespace only.
type UIEgress struct {
	// Client reads and writes the policy (unstructured).
	Client client.Client
	// Reader lists the ichor-ui Deployments without the cache (the Role grants no watch).
	Reader client.Reader
	// Namespace is the controller's namespace; the Deployment and the policy live there.
	Namespace string
	// Disabled switches the whole thing off (--no-cilium-policies, --talos-egress-policy=false).
	Disabled bool
	// Settle is how long Start waits after writing, so the agents have the rule before ichor-ui retries.
	Settle time.Duration
	// Interval is the time between two passes; zero means uiEgressInterval.
	Interval time.Duration
}

// NeedLeaderElection makes the policy be written by the leader only.
func (u *UIEgress) NeedLeaderElection() bool { return true }

// Start syncs now and then on the interval, until ctx ends.
func (u *UIEgress) Start(ctx context.Context) error {
	interval := u.Interval
	if interval == 0 {
		interval = uiEgressInterval
	}

	log := logf.FromContext(ctx).WithName("uiegress")

	for {
		changed, err := u.Sync(ctx)

		switch {
		case err != nil:
			log.Info("Keeping ichor-ui's egress policy current failed; will retry", "error", err.Error())
		case changed:
			log.Info("Updated ichor-ui's egress policy", "policy", DefaultUIEgressPolicyName)
			// The pods retry the issuer on their own; give the agents the rule first.
			sleep(ctx, u.Settle)
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// +kubebuilder:rbac:groups=apps,namespace=ichor-system,resources=deployments,verbs=get;list

// Sync is the whole job: gate, read the providers, write or remove the policy. It reports whether it wrote.
// Without Ichor's own controller policy there is no default deny to open, so nothing is written (a lone
// egress rule would itself cut the pods off), and a stale rule is removed.
func (u *UIEgress) Sync(ctx context.Context) (bool, error) {
	if u.Disabled || u.Namespace == "" {
		return false, nil
	}

	app, err := controllerPolicyApp(ctx, u.Client, u.Namespace, DefaultUIEgressPolicyName)
	if err != nil {
		return false, err
	}

	if app == "" {
		return false, removePolicy(ctx, u.Client, u.Namespace, DefaultUIEgressPolicyName)
	}

	rules, err := u.rules(ctx, app)
	if err != nil {
		return false, err
	}

	if len(rules) == 0 {
		return false, removePolicy(ctx, u.Client, u.Namespace, DefaultUIEgressPolicyName)
	}

	return writePolicy(ctx, u.Client, u.Namespace, DefaultUIEgressPolicyName, app, uiEgressSpec(app, rules))
}

// rules are the egress rules to the Deployment's issuer and to every upstream provider, once each, in a stable order.
func (u *UIEgress) rules(ctx context.Context, app string) ([]any, error) {
	byText := map[string]any{}
	add := func(rule map[string]any) error {
		raw, err := json.Marshal(rule)
		byText[string(raw)] = rule

		return err
	}

	issuer, ok, err := u.issuer(ctx, app)
	if err != nil {
		return nil, err
	}

	if ok {
		if err := add(issuer.rule()); err != nil {
			return nil, err
		}
	}

	var clusters ichorv1alpha1.TalosClusterList
	if err := u.Client.List(ctx, &clusters, client.InNamespace(u.Namespace)); err != nil {
		return nil, fmt.Errorf("listing TalosClusters: %w", err)
	}

	for i := range clusters.Items {
		for _, t := range upstreamTargets(&clusters.Items[i]) {
			rule := t.rule()
			// Cilium applies ports after the Service translation, and the controller cannot read Services of
			// other namespaces to learn the target port: a Service rule names none.
			if _, _, local := clusterLocalService(t.host); local {
				delete(rule, keyToPorts)
			}

			if err := add(rule); err != nil {
				return nil, err
			}
		}
	}

	out := make([]any, 0, len(byText))
	for _, k := range slices.Sorted(maps.Keys(byText)) {
		out = append(out, byText[k])
	}

	return out, nil
}

// upstreamOf is the upstream provider of the cluster's Ichor issuer; nil unless that issuer is enabled.
func upstreamOf(c *ichorv1alpha1.TalosCluster) *ichorv1alpha1.TalosClusterUpstreamIssuer {
	if a := c.Spec.Authentication; a != nil && a.Ichor != nil && a.Ichor.Enabled {
		return a.Ichor.Upstream
	}

	return nil
}

// upstreamTargets are what ichor-ui dials for the cluster's upstream: address, else the issuer's host, and each
// of additionalHosts.
func upstreamTargets(c *ichorv1alpha1.TalosCluster) []urlTarget {
	up := upstreamOf(c)
	if up == nil {
		return nil
	}

	endpoints := []string{up.IssuerURL}
	if up.Address != "" {
		endpoints[0] = "https://" + up.Address
	}

	for _, h := range up.AdditionalHosts {
		endpoints = append(endpoints, "https://"+h)
	}

	var out []urlTarget

	for _, e := range endpoints {
		if t, ok := parseURLTarget(e); ok {
			out = append(out, t)
		}
	}

	return out
}

// issuer is the external OIDC issuer the ichor-ui Deployment is configured with, as a target; false when
// there is none or it is not a URL a rule can name.
func (u *UIEgress) issuer(ctx context.Context, app string) (urlTarget, bool, error) {
	var deployments appsv1.DeploymentList
	if err := u.Reader.List(ctx, &deployments, client.InNamespace(u.Namespace),
		client.MatchingLabels{controlPlaneLabel: uiPodLabelValue, nameLabel: app}); err != nil {
		return urlTarget{}, false, err
	}

	for i := range deployments.Items {
		if t, ok := parseURLTarget(oidcIssuerOf(&deployments.Items[i])); ok {
			return t, true, nil
		}
	}

	return urlTarget{}, false, nil
}

// oidcIssuerOf is the issuer URL of the ichor-ui container: the --oidc-issuer argument, which wins as the
// flag does in cmd/ichor-ui, else ICHOR_OIDC_ISSUER. An environment variable read from a Secret or a
// ConfigMap has no value here and counts as none.
func oidcIssuerOf(dep *appsv1.Deployment) string {
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name != uiContainerName {
			continue
		}

		for _, a := range c.Args {
			if v, ok := strings.CutPrefix(a, argOIDCIssuer); ok {
				return v
			}
		}

		for _, e := range c.Env {
			if e.Name == envOIDCIssuer {
				return e.Value
			}
		}
	}

	return ""
}

// uiEgressSpec is the policy: the ichor-ui pods to the providers. It selects ichor-ui only; the controller never
// dials an IdP.
func uiEgressSpec(app string, rules []any) map[string]any {
	return map[string]any{
		keyDescription: "Egress of ichor-ui to its external OIDC providers. Written by the controller from " +
			"the ichor-ui Deployment's issuer and the TalosClusters' upstream; edits are overwritten.",
		keySelector: map[string]any{keyMatchLabels: map[string]any{
			nameLabel: app, controlPlaneLabel: uiPodLabelValue,
		}},
		keyEgress: rules,
	}
}
