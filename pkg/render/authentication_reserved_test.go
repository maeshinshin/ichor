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

package render

import (
	"context"
	"testing"

	celgo "github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	apiserverv1 "k8s.io/apiserver/pkg/apis/apiserver/v1"
	authenticationcel "k8s.io/apiserver/pkg/authentication/cel"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
)

const ichorAdmin = "ichor:admin"

type userRule string

func (r userRule) GetExpression() string      { return string(r) }
func (r userRule) ReturnTypes() []*celgo.Type { return []*celgo.Type{celgo.BoolType} }

// admits compiles every user validation rule of one jwt entry the way kube-apiserver does and
// reports whether all of them accept the user.
func admits(t *testing.T, jwt apiserverv1.JWTAuthenticator, username string, groups []string) bool {
	t.Helper()

	compiler := authenticationcel.NewDefaultCompiler()
	user := types.NewStringInterfaceMap(types.DefaultTypeAdapter, map[string]any{
		"username": username, "uid": "", "groups": groups, "extra": map[string][]string{},
	})

	for _, rule := range jwt.UserValidationRules {
		res, err := compiler.CompileUserExpression(userRule(rule.Expression))
		if err != nil {
			t.Fatalf("compiling %q: %v", rule.Expression, err)
		}

		out, _, err := res.Program.ContextEval(context.Background(), map[string]any{"user": user})
		if err != nil {
			t.Fatalf("evaluating %q: %v", rule.Expression, err)
		}

		if out.Value() != true {
			return false
		}
	}

	return true
}

// TestExternalIdPCannotReachIchor: a prefix that is not "ichor:" itself but combines with an IdP
// value into "ichor:..." must still be refused by the rendered rules (ADR 0094).
func TestExternalIdPCannotReachIchor(t *testing.T) {
	render := func(usernamePrefix, groupsPrefix string) *apiserverv1.AuthenticationConfiguration {
		ext := externalIssuer()
		ext.UsernamePrefix, ext.GroupsPrefix = usernamePrefix, groupsPrefix

		cfg, err := AuthenticationConfiguration(&ichorv1alpha1.TalosClusterAuthentication{
			Ichor:    &ichorv1alpha1.TalosClusterIchorIssuer{Enabled: true, URL: authIchorURL},
			External: []ichorv1alpha1.TalosClusterExternalIssuer{ext},
		}, &OIDCTrust{DiscoveryURL: authDiscovery})
		if err != nil {
			t.Fatal(err)
		}

		return cfg
	}

	cfg := render("ichor", "ichor")
	ichor, external := cfg.JWT[0], cfg.JWT[1]

	if admits(t, external, ichorAdmin, []string{ichorAdmin}) {
		t.Error("external entry admits a user and group in ichor:")
	}

	// the prefix "ichor" plus the IdP group ":admin" is the group ichor:admin
	if admits(t, external, "oidc:x", []string{ichorAdmin}) {
		t.Error("groupsPrefix ichor: external group ichor:admin was admitted")
	}

	if admits(t, external, "ichor:x", []string{"oidc:g"}) {
		t.Error("usernamePrefix ichor: external user ichor:x was admitted")
	}

	if !admits(t, external, "oidc:alice", []string{"oidc:admins"}) {
		t.Error("external entry refuses an ordinary oidc: user and group")
	}

	if !admits(t, ichor, "ichor:alice", []string{ichorAdmin}) {
		t.Error("Ichor's own entry refuses ichor: identities")
	}
}
