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
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
)

var _ = Describe("removal follows etcd membership, not spec.role", func() {
	// removeWithReset gives every machine its finalizer, then sets m's role (m ends as role) and the reset
	// annotation, deletes it and reconciles once. The webhook refuses a re-role; the envtest API has none.
	removeWithReset := func(r *TalosMachineReconciler, all []*ichorv1alpha1.TalosMachine, m *ichorv1alpha1.TalosMachine, host, role string) {
		GinkgoHelper()

		newTestNode(host, true)
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, &corev1.Node{Name: host}) })

		got := fetchMachine(m)
		got.Annotations = map[string]string{resetOnDeleteAnnotation: resetOnDeleteValue}
		controllerutil.AddFinalizer(got, machineRemovalFinalizer) // a worker gets it from the node action that asks for a reset
		Expect(k8sClient.Update(ctx, got)).To(Succeed())

		reconcileEach(r, all)

		got = fetchMachine(m)
		got.Spec.Role = role
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
		Expect(k8sClient.Delete(ctx, got)).To(Succeed())

		_, _ = reconcileMachine(r, m)
	}

	It("removing a machine that is still an etcd member removes it from etcd before any reset, whatever its spec role", func() {
		cps := newThreeControlPlanes()
		setHostname(cps[0], "node-m1")
		fake := &fakeTalosClient{etcdMembers: []EtcdMember{{ID: 7, Hostname: "node-m1"}}}
		r := newTestReconciler(fake)

		removeWithReset(r, cps, cps[0], "node-m1", roleWorker)

		Expect(fake.etcdLeaveCalls+len(fake.etcdRemoveIDs)).To(Equal(1), "the member leaves etcd")
		Expect(fake.resetCalls).To(Equal(1))
	})

	It("does not reset a machine while its etcd membership cannot be read", func() {
		cps := newThreeControlPlanes()
		setHostname(cps[0], "node-m2")
		fake := &fakeTalosClient{etcdMembersErr: errors.New("etcd unreachable")}
		r := newTestReconciler(fake)

		removeWithReset(r, cps, cps[0], "node-m2", roleWorker)

		Expect(fake.resetCalls).To(BeZero())
		expectRemoval(fetchMachine(cps[0]), reasonEtcdMemberRemoveFail)
	})

	It("drains and resets a real worker that is not in etcd, with no etcd call", func() {
		cps := newThreeControlPlanes()
		w := newOpTestMachine(cps[0].Spec.ClusterRef.Name, roleWorker, "member-w")
		setHostname(w, "node-w1")
		fake := &fakeTalosClient{etcdMembers: []EtcdMember{{ID: 7, Hostname: "node-m3"}}}
		r := newTestReconciler(fake)

		removeWithReset(r, append(cps, w), w, "node-w1", roleWorker)

		Expect(fake.etcdLeaveCalls).To(BeZero())
		Expect(fake.etcdRemoveIDs).To(BeEmpty())
		Expect(fake.resetCalls).To(Equal(1))
	})

	It("removes a dead worker whose Node is gone without waiting on its etcd name", func() {
		cps := newThreeControlPlanes()
		// No spec.hostname, no recorded node name, no Node, and the worker cannot be dialed at all.
		w := newOpTestMachine(cps[0].Spec.ClusterRef.Name, roleWorker, "member-dead")
		survivor := &fakeTalosClient{etcdMembers: []EtcdMember{{ID: 7, Hostname: "node-other", PeerURLs: []string{"https://10.9.9.9:2380"}}}}
		r := newTestReconciler(survivor)
		r.TalosClient = perMachineClientFactory(map[string]*fakeTalosClient{cps[1].Name: survivor, cps[2].Name: survivor})

		got := fetchMachine(w)
		got.Annotations = map[string]string{resetOnDeleteAnnotation: resetOnDeleteValue}
		controllerutil.AddFinalizer(got, machineRemovalFinalizer)
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
		Expect(k8sClient.Delete(ctx, got)).To(Succeed())

		_, _ = reconcileMachine(r, w)

		Expect(machineGone(w)).To(BeTrue(), "a dead worker is removed, not held for a name it cannot give")
		Expect(survivor.etcdRemoveIDs).To(BeEmpty())
	})

	// peerURLRemoval re-roles cps[0] (no spec.hostname, not dialable, no Node) and removes it with a reset; the
	// one etcd member the survivors list has peer URL peer, under a hostname that is none of the machine's.
	peerURLRemoval := func(peer string) *fakeTalosClient {
		cps := newThreeControlPlanes() // cps[0]'s endpoint is 10.0.2.1:50000
		survivor := &fakeTalosClient{etcdMembers: []EtcdMember{{ID: 7, Hostname: "talos-unrelated", PeerURLs: []string{peer}}}}
		r := newTestReconciler(survivor)

		got := fetchMachine(cps[0])
		got.Annotations = map[string]string{resetOnDeleteAnnotation: resetOnDeleteValue}
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
		reconcileEach(r, cps)

		got = fetchMachine(cps[0])
		got.Spec.Role = roleWorker
		Expect(k8sClient.Update(ctx, got)).To(Succeed())
		Expect(k8sClient.Delete(ctx, got)).To(Succeed())

		r.TalosClient = perMachineClientFactory(map[string]*fakeTalosClient{cps[1].Name: survivor, cps[2].Name: survivor})
		_, _ = reconcileMachine(r, cps[0])

		return survivor
	}

	It("removes a machine from etcd by the peer URL of its address when no hostname matches", func() {
		Expect(peerURLRemoval("https://10.0.2.1:2380").etcdRemoveIDs).To(Equal([]uint64{7}))
	})

	It("does not take a member out of etcd when its peer URL is another address", func() {
		Expect(peerURLRemoval("https://10.0.2.99:2380").etcdRemoveIDs).To(BeEmpty())
	})
})

var _ = Describe("removal counts etcd members, not approved control planes", func() {
	// Two approved control planes, one etcd member: node-a is in etcd, node-b never joined (its first boot failed).
	newPair := func() (*TalosMachineReconciler, *ichorv1alpha1.TalosMachine, *ichorv1alpha1.TalosMachine) {
		GinkgoHelper()

		cluster := newTestClusterWithCount(3, newTestSecret(newTestBundle("v1.14")).Name)
		a := newMemberControlPlane(cluster.Name, "61")
		b := newMemberControlPlane(cluster.Name, "62")
		setHostname(a, "node-a")
		setHostname(b, "node-b")

		b = fetchMachine(b)
		b.Status.AppliedConfigHash = ""
		Expect(k8sClient.Status().Update(ctx, b)).To(Succeed())

		fake := &fakeTalosClient{etcdMembers: []EtcdMember{{ID: 1, Hostname: "node-a"}}}
		r := newTestReconciler(fake)
		reconcileEach(r, []*ichorv1alpha1.TalosMachine{a, b})

		return r, a, b
	}

	It("removes the control plane that never joined etcd", func() {
		r, _, b := newPair()

		Expect(k8sClient.Delete(ctx, fetchMachine(b))).To(Succeed())
		_, _ = reconcileMachine(r, b)

		Expect(machineGone(b)).To(BeTrue(), "a machine that is not an etcd member takes nothing from quorum")
	})

	It("still refuses the one etcd member", func() {
		r, a, _ := newPair()

		Expect(k8sClient.Delete(ctx, fetchMachine(a))).To(Succeed())
		_, _ = reconcileMachine(r, a)

		cond := expectRemoval(fetchMachine(a), reasonRemovalRefused)
		Expect(cond.Message).To(ContainSubstring("last control plane"))
	})
})
