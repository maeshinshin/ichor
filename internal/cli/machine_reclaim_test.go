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
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/reclaim"
)

const testUUID = "AAAA-1"

const reclaimMarker = "TALOSCONFIG-MARKER-77"

type reclaimFakeNode struct {
	in     reclaim.Inspection
	resets []bool
}

func (f *reclaimFakeNode) Inspect(context.Context) (reclaim.Inspection, error) { return f.in, nil }
func (f *reclaimFakeNode) Close() error                                        { return nil }
func (f *reclaimFakeNode) Reset(_ context.Context, g bool) error {
	f.resets = append(f.resets, g)

	return nil
}

type reclaimHarness struct {
	node       *reclaimFakeNode
	out        bytes.Buffer
	registered []string
	deps       reclaimDeps
}

func newReclaimHarness(stdin string, known reclaim.Known) *reclaimHarness {
	h := &reclaimHarness{node: &reclaimFakeNode{in: reclaim.Inspection{
		Address: testEndpointAddr, UUID: testUUID, Hostname: "w1", ClusterName: "old", ClusterID: "cid", ClusterReachable: true,
		Volumes: []reclaim.Volume{{Name: "data", Location: "/dev/sdb1", Size: 10, Encrypted: true}},
	}}}

	h.deps = reclaimDeps{
		Credential: reclaim.NewCredential([]byte(reclaimMarker)),
		Dial: func(context.Context, reclaim.Credential, string, string) (reclaim.Node, error) {
			return h.node, nil
		},
		Known: func(context.Context) (reclaim.Known, error) { return known, nil },
		Probe: func(context.Context, string) (string, error) { return strings.ToLower(testUUID), nil },
		Register: func(_ context.Context, a string) error {
			h.registered = append(h.registered, a)

			return nil
		},
		In: strings.NewReader(stdin), Out: &h.out, Poll: time.Millisecond,
	}

	return h
}

func TestMachineReclaimTypedUUIDResets(t *testing.T) {
	h := newReclaimHarness("AAAA-1\n", reclaim.Known{})

	if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Wait: time.Second, Cluster: actionsNewCluster}); err != nil {
		t.Fatal(err)
	}

	if len(h.node.resets) != 1 || !h.node.resets[0] {
		t.Fatalf("want one graceful reset, got %v", h.node.resets)
	}

	if len(h.registered) != 1 || h.registered[0] != testEndpointAddr {
		t.Fatalf("want the address registered, got %v", h.registered)
	}

	out := h.out.String()
	for _, want := range []string{"ENCRYPTED", "/dev/sdb1", `"old"`, testUUID} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	if strings.Contains(out, reclaimMarker) {
		t.Fatal("the talosconfig was printed")
	}
}

// The reset is sent without a probe: with --wait 0 the output must say it is not confirmed, never that
// the machine is back in maintenance mode.
func TestMachineReclaimNoWaitDoesNotClaimTheWipe(t *testing.T) {
	h := newReclaimHarness("AAAA-1\n", reclaim.Known{})

	probed := false
	h.deps.Probe = func(context.Context, string) (string, error) {
		probed = true

		return strings.ToLower(testUUID), nil
	}

	if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Wait: 0}); err != nil {
		t.Fatal(err)
	}

	if probed {
		t.Error("--wait 0 probed the node")
	}

	if out := h.out.String(); !strings.Contains(out, "not verified") {
		t.Errorf("output does not say the reset is unverified:\n%s", out)
	}
}

// TestMachineReclaimYesDoesNotSatisfyConfirmation: the global --yes must not stand in for the UUID.
func TestMachineReclaimYesDoesNotSatisfyConfirmation(t *testing.T) {
	old := assumeYes
	assumeYes = true

	t.Cleanup(func() { assumeYes = old })

	for name, stdin := range map[string]string{"empty input": "", "y": "y\n", "wrong uuid": "BBBB-2\n"} {
		t.Run(name, func(t *testing.T) {
			h := newReclaimHarness(stdin, reclaim.Known{})

			if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Wait: time.Second}); err == nil {
				t.Fatal("want an error")
			}

			if len(h.node.resets) != 0 {
				t.Fatal("a reset was sent without the typed UUID")
			}
		})
	}
}

func TestMachineReclaimConfirmFlag(t *testing.T) {
	h := newReclaimHarness("", reclaim.Known{})

	if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Confirm: strings.ToLower(testUUID), Wait: time.Second}); err != nil {
		t.Fatal(err)
	}

	if len(h.node.resets) != 1 {
		t.Fatalf("resets = %v", h.node.resets)
	}
}

func TestMachineReclaimRefusesIchorMachine(t *testing.T) {
	h := newReclaimHarness("AAAA-1\n", reclaim.Known{MachineUUIDs: []string{strings.ToLower(testUUID)}})

	err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Confirm: testUUID})
	if err == nil || !strings.Contains(err.Error(), "already an Ichor node") {
		t.Fatalf("err = %v", err)
	}

	if len(h.node.resets) != 0 {
		t.Fatal("reset sent")
	}
}

func TestMachineReclaimQuorumNeedsForceAndClusterName(t *testing.T) {
	mk := func() *reclaimHarness {
		h := newReclaimHarness("", reclaim.Known{})
		h.node.in.ControlPlane, h.node.in.EtcdKnown = true, true
		h.node.in.EtcdMembers = []reclaim.EtcdMember{{ID: 1}}

		return h
	}

	h := mk()
	if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Confirm: testUUID}); err == nil || len(h.node.resets) != 0 {
		t.Fatalf("last control plane must be refused: %v", err)
	}

	h = mk()
	if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Confirm: testUUID, Force: true}); err == nil || len(h.node.resets) != 0 {
		t.Fatalf("--force without the cluster name must not reset: %v", err)
	}

	h = mk()
	if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr,
		reclaimFlags{Confirm: testUUID, Force: true, ConfirmCluster: "old"}); err != nil || len(h.node.resets) != 1 {
		t.Fatalf("forced reset failed: %v %v", err, h.node.resets)
	}
}

func TestMachineReclaimCannotVerifyIchorFleet(t *testing.T) {
	h := newReclaimHarness("AAAA-1\n", reclaim.Known{})
	h.deps.Known = func(context.Context) (reclaim.Known, error) { return reclaim.Known{}, errors.New("no cluster") }

	if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{}); err == nil || len(h.node.resets) != 0 {
		t.Fatalf("must refuse when Ichor's machines cannot be listed: %v", err)
	}
}

func TestMachineReclaimAddressChangeGivesHint(t *testing.T) {
	h := newReclaimHarness("AAAA-1\n", reclaim.Known{})
	h.deps.Probe = func(context.Context, string) (string, error) { return "", errors.New("no route") }

	err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Wait: 20 * time.Millisecond, Cluster: actionsNewCluster})
	if err == nil {
		t.Fatal("want an error")
	}

	if !strings.Contains(h.out.String(), "new address from DHCP") || len(h.registered) != 0 {
		t.Fatalf("want the DHCP hint and no registration:\n%s", h.out.String())
	}
}

// A control plane whose etcd is not running is
// refused without --force-ungraceful, and reset with it; the report says why there is no etcd membership.
func TestMachineReclaimEtcdDown(t *testing.T) {
	mk := func() *reclaimHarness {
		h := newReclaimHarness("", reclaim.Known{})
		h.node.in.ControlPlane, h.node.in.ClusterReachable = true, false
		h.node.in.EtcdProblem = "etcd member list did not answer within 20s"

		return h
	}

	h := mk()
	if err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Confirm: testUUID, ForceUngraceful: true}); err != nil {
		t.Fatalf("%v\n%s", err, h.out.String())
	}

	if len(h.node.resets) != 1 || h.node.resets[0] {
		t.Fatalf("want one ungraceful reset, got %v", h.node.resets)
	}

	for _, want := range []string{"Inspect", "gives up after", "not running or not answering", "treated as not existing"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, h.out.String())
		}
	}

	h = mk()

	err := runMachineReclaim(context.Background(), h.deps, testEndpointAddr, reclaimFlags{Confirm: testUUID})
	if err == nil || !strings.Contains(err.Error(), "--force-ungraceful") || len(h.node.resets) != 0 {
		t.Fatalf("err = %v, resets = %v", err, h.node.resets)
	}
}

// TestMachineReclaimClusterIsCheckedBeforeTheReset: --cluster names a TalosCluster that must exist, take the address and
// be updatable; any of them failing refuses before the node is touched, as does --wait 0, which never registers.
func TestMachineReclaimClusterIsCheckedBeforeTheReset(t *testing.T) {
	cluster := newTestCluster()
	cluster.Namespace, cluster.Name = "ns", actionsNewCluster

	for name, tc := range map[string]struct {
		k       client.Client
		address string
		wait    time.Duration
		want    string
	}{
		"missing cluster": {reviewAs(true, fake.NewClientBuilder().WithScheme(newTestScheme(t)).Build()), testEndpointAddr, time.Second, "getting TalosCluster ns/new"},
		"not IPv4":        {reviewAs(true, fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(cluster).Build()), "fd00::5", time.Second, "not an IPv4"},
		"no update right": {reviewAs(false, fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(cluster).Build()), testEndpointAddr, time.Second, "may not update"},
		"--wait 0":        {nil, testEndpointAddr, 0, "--wait 0"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newReclaimHarness("AAAA-1\n", reclaim.Known{})
			if tc.k != nil {
				h.deps.Check = func(ctx context.Context, a string) error {
					return checkRegisterTarget(ctx, tc.k, "ns", actionsNewCluster, a)
				}
			}

			err := runMachineReclaim(context.Background(), h.deps, tc.address, reclaimFlags{Wait: tc.wait, Cluster: actionsNewCluster})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}

			if len(h.node.resets) != 0 {
				t.Errorf("the node was reset before the refusal: %v", h.node.resets)
			}
		})
	}
}

func discoveryClusterClient(t *testing.T, updateErr func(n int) error) (client.Client, *int) {
	t.Helper()

	c := newTestCluster()
	updates := 0

	k := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(c).WithInterceptorFuncs(interceptor.Funcs{
		Update: func(ctx context.Context, cl client.WithWatch, obj client.Object, o ...client.UpdateOption) error {
			updates++
			if err := updateErr(updates); err != nil {
				return err
			}

			return cl.Update(ctx, obj, o...)
		},
	}).Build()

	return k, &updates
}

func TestRegisterDiscoveryAddress_RetriesAConflict(t *testing.T) {
	k, updates := discoveryClusterClient(t, func(n int) error {
		if n == 1 {
			return apierrors.NewConflict(schema.GroupResource{}, "c", errors.New("stale"))
		}

		return nil
	})
	c := newTestCluster()

	if err := registerDiscoveryAddress(context.Background(), k, c.Namespace, c.Name, "192.0.2.7"); err != nil {
		t.Fatalf("registerDiscoveryAddress: %v", err)
	}

	var got ichorv1alpha1.TalosCluster
	if err := k.Get(context.Background(), client.ObjectKeyFromObject(c), &got); err != nil {
		t.Fatal(err)
	}

	if got.Spec.Discovery == nil || !slices.Contains(got.Spec.Discovery.Addresses, "192.0.2.7") || *updates != 2 {
		t.Errorf("discovery = %+v after %d updates, want the address after 2", got.Spec.Discovery, *updates)
	}
}

func TestRegisterDiscoveryAddress_AFailureSaysHowToAddItByHand(t *testing.T) {
	k, _ := discoveryClusterClient(t, func(int) error {
		return apierrors.NewConflict(schema.GroupResource{}, "c", errors.New("stale"))
	})
	c := newTestCluster()

	err := registerDiscoveryAddress(context.Background(), k, c.Namespace, c.Name, "192.0.2.7")
	if err == nil || !strings.Contains(err.Error(), "spec.discovery.addresses") || !strings.Contains(err.Error(), "192.0.2.7") {
		t.Fatalf("error = %v, want the field and the address named", err)
	}
}
