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

package v1alpha1

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	corev1 "k8s.io/api/core/v1"
)

// An external prefix may not be ichor: or start with it, nor be a prefix of it: "ichor" plus an
// IdP group ":admin" is the Ichor group ichor:admin (ADR 0094).
var _ = Describe("TalosCluster spec.authentication.external prefixes", func() {
	create := func(usernamePrefix, groupsPrefix string) error {
		c := newCluster(corev1.LocalObjectReference{Name: literalSecrets}, 3, "true")
		c.Spec.Authentication = &TalosClusterAuthentication{External: []TalosClusterExternalIssuer{{
			IssuerURL: "https://idp.example.org", Audiences: []string{"ichor"},
			UsernamePrefix: usernamePrefix, GroupsPrefix: groupsPrefix,
		}}}

		return k8sClient.Create(context.Background(), c)
	}

	DescribeTable("groupsPrefix",
		func(prefix string, accepted bool) { expectAdmitted(create("oidc:", prefix), accepted) },
		Entry("ichor", "ichor", false),
		Entry("i", "i", false),
		Entry("ichor:", "ichor:", false),
		Entry("ichor:x", "ichor:x", false),
		Entry("oidc:", "oidc:", true),
		Entry("ich-", "ich-", true),
	)

	DescribeTable("usernamePrefix",
		func(prefix string, accepted bool) { expectAdmitted(create(prefix, "oidc:"), accepted) },
		Entry("ichor", "ichor", false),
		Entry("ichor:", "ichor:", false),
		Entry("oidc:", "oidc:", true),
		Entry("ich-", "ich-", true),
	)
})
