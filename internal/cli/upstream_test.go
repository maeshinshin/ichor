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
	"os"
	"path/filepath"
	"strings"
	"testing"

	pb "github.com/maeshinshin/ichor/gen/go/ichor/v1alpha1"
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
				err := runAuthKubeconfig(context.Background(), sess, path, "", tc.connectTo, tc.serverName, &stdout, &stderr)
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
