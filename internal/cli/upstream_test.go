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

package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	pb "github.com/maeshinshin/ichor/gen/go/ichor/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/ichorauth"
)

func TestKubeconfigCarriesConnectToAndServerName(t *testing.T) {
	both := []string{"--connect-to", testConnectAddr, "--tls-server-name", testAltHost}

	for _, tc := range []struct {
		name       string
		args       []string
		connectTo  string
		serverName string
		ok         bool
	}{
		{"both written", both, testConnectAddr, testAltHost, true},
		{"old server, neither written", []string{"auth", "token"}, testConnectAddr, testAltHost, false},
		{"old server, no exec block", nil, testConnectAddr, "", false},
		{"server name missing", both[:2], testConnectAddr, testAltHost, false},
		{"connect-to missing", both[2:], testConnectAddr, testAltHost, false},
		{"another value", both, "192.0.2.2:8443", "", false},
		{"nothing asked for", nil, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeUserService{kubeArgs: tc.args}
			sess := &uiSession{Users: newUserClient(t, f), Issuer: testUIURL, Entry: &authCacheEntry{}}
			out := filepath.Join(t.TempDir(), "kc.yaml")

			var stdout, stderr bytes.Buffer

			for _, path := range []string{out, "-"} {
				err := runAuthKubeconfig(context.Background(), sess, path, "", tc.connectTo, tc.serverName, false, &stdout, &stderr)
				if (err == nil) != tc.ok {
					t.Fatalf("%s: err = %v, want ok=%v", path, err, tc.ok)
				}
			}

			if f.kubecfg.GetConnectTo() != tc.connectTo || f.kubecfg.GetTlsServerName() != tc.serverName {
				t.Errorf("sent %q, %q", f.kubecfg.GetConnectTo(), f.kubecfg.GetTlsServerName())
			}

			if _, err := os.Stat(out); (err == nil) != tc.ok {
				t.Errorf("file written: %v, want %v", err == nil, tc.ok)
			}

			if !tc.ok && stdout.Len() != 0 {
				t.Errorf("a refused kubeconfig was printed: %q", stdout.String())
			}
		})
	}
}

func TestEditUserUpstreamSubject(t *testing.T) {
	const sub = "sub-123"

	for _, tc := range []struct {
		name     string
		current  string
		value    string
		linkKept bool
		ok       bool
		sent     bool
	}{
		{"set", "", sub, true, true, true},
		{"set against an older ichor-ui", "", sub, false, false, true},
		{"remove", sub, "", true, true, true},
		// An older ichor-ui and a user without a link answer alike, so neither may report a removal.
		{"remove without a visible link", "", "", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetUserOpts(t)

			f := &fakeUserService{existing: &pb.User{Name: testUserAlice, UpstreamSubject: tc.current}, linkKept: tc.linkKept}
			cmd, _, _ := newUserCmd("")
			cmd.Flags().StringVar(&userOpts.upstreamSubject, "upstream-subject", "", "")

			if err := cmd.Flags().Set("upstream-subject", tc.value); err != nil {
				t.Fatal(err)
			}

			err := runUserUpdate(context.Background(), newUserClient(t, f), cmd, testUserAlice)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}

			if (f.updated != nil) != tc.sent {
				t.Fatalf("update sent = %v, want %v", f.updated != nil, tc.sent)
			}

			if tc.sent && (f.updated.UpstreamSubject == nil || f.updated.GetUpstreamSubject() != tc.value) {
				t.Errorf("sent %v", f.updated)
			}
		})
	}

	if editUserCmd.Flag("upstream-subject") == nil {
		t.Error("edit user has no --upstream-subject")
	}
}

func TestEditUserKeepsTheLinkUnset(t *testing.T) {
	resetUserOpts(t)

	f := &fakeUserService{existing: &pb.User{Name: testUserAlice, UpstreamSubject: "s"}}
	cmd, _, _ := newUserCmd("")
	cmd.Flags().StringVar(&userOpts.email, "email", "", "")

	if err := cmd.Flags().Set("email", "a@example.com"); err != nil {
		t.Fatal(err)
	}

	if err := runUserUpdate(context.Background(), newUserClient(t, f), cmd, testUserAlice); err != nil {
		t.Fatal(err)
	}

	if f.updated.UpstreamSubject != nil {
		t.Errorf("an unchanged link must be left unset: %v", f.updated)
	}
}

// A linked user without a password can sign in once the controller says so.
func TestUserStateOfALinkedUser(t *testing.T) {
	for status, want := range map[string]string{condTrue: userActive, condFalse: userNoPassword} {
		u := &pb.User{Conditions: []*pb.Condition{{Type: conditionReady, Status: status}}}
		if got := userState(u); got != want {
			t.Errorf("Ready %s: state %q, want %q", status, got, want)
		}
	}
}

func TestDescribeUserShowsTheLink(t *testing.T) {
	var out bytes.Buffer

	u := &pb.User{Name: testUserAlice, UpstreamIssuer: "https://idp.example.com", UpstreamSubject: "sub-123"}
	if err := renderUserGet(newHuman(&out), &pb.GetUserResponse{User: u}); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{u.GetUpstreamIssuer(), u.GetUpstreamSubject()} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("describe lacks %q:\n%s", want, out.String())
		}
	}
}

// An upstream-only user's entry holds refresh families and an empty hash: it is no password.
func TestCredentialEntryWithoutPassword(t *testing.T) {
	ctx := context.Background()
	old := ichorauth.Credential{
		Version: ichorauth.CredentialVersion, NotBefore: time.Unix(1, 0).UTC(),
		Families: map[string]ichorauth.RefreshFamily{"f": {JTI: "j", Exp: 1 << 40}},
	}

	raw, err := old.Marshal()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		entry    []byte
		password bool
	}{
		{"empty hash", raw, false},
		{"unreadable", []byte("not json"), true},
		{"unknown version", []byte(`{"v":99}`), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := adminWithoutPassword(t)

			var sec corev1.Secret
			key := types.NamespacedName{Namespace: ichorControllerNamespace, Name: ichorauth.CredentialsSecretName}

			if err := k.Get(ctx, key, &sec); err != nil {
				t.Fatal(err)
			}

			sec.Data = map[string][]byte{testAdminName: tc.entry}
			if err := k.Update(ctx, &sec); err != nil {
				t.Fatal(err)
			}

			if _, credential, err := adminState(ctx, k, ichorControllerNamespace, testAdminName); err != nil || credential != tc.password {
				t.Errorf("adminState credential = %v, %v, want %v", credential, err, tc.password)
			}

			if unfinished, err := signInUnfinished(ctx, k, ichorControllerNamespace); err != nil || unfinished == tc.password {
				t.Errorf("signInUnfinished = %v, %v, want %v", unfinished, err, !tc.password)
			}

			// An admin who has signed in through the upstream provider needs no password.
			var linked ichorv1alpha1.IchorUser
			if err := k.Get(ctx, types.NamespacedName{Namespace: ichorControllerNamespace, Name: testAdminName}, &linked); err != nil {
				t.Fatal(err)
			}

			linked.Spec.Upstream = &ichorv1alpha1.IchorUserUpstream{IssuerURL: "https://id.example.com", Subject: "sub-123"}
			if err := k.Update(ctx, &linked); err != nil {
				t.Fatal(err)
			}

			if unfinished, err := signInUnfinished(ctx, k, ichorControllerNamespace); err != nil || unfinished {
				t.Errorf("signInUnfinished with a linked admin = %v, %v, want false", unfinished, err)
			}

			// A second init keeps that admin: a password would end the sessions.
			if pw, err := ensureAdmin(ctx, k, ichorControllerNamespace, testAdminName, io.Discard); err != nil || pw != "" {
				t.Errorf("ensureAdmin reset a linked admin: password %v, %v", pw != "", err)
			}

			now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
			spec := userSpec{Name: testAdminName, Roles: []string{ichorauth.RoleAdmin}}

			err := createUserWithPassword(ctx, k, ichorControllerNamespace, spec, testUserPassword, now, io.Discard)
			if (err != nil) != tc.password {
				t.Fatalf("bootstrap: %v, want refused=%v", err, tc.password)
			}

			if err := k.Get(ctx, key, &sec); err != nil {
				t.Fatal(err)
			}

			if tc.password {
				if !bytes.Equal(sec.Data[testAdminName], tc.entry) {
					t.Error("the entry was overwritten")
				}

				return
			}

			// The new password ends the older sessions.
			cred, err := ichorauth.ParseCredential(sec.Data[testAdminName])
			if err != nil || cred.Hash == "" || len(cred.Families) != 0 || !cred.NotBefore.Equal(now) {
				t.Errorf("credential after bootstrap: %v, families %d, notBefore %v", err, len(cred.Families), cred.NotBefore)
			}
		})
	}
}
