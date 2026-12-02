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
	"strings"
	"testing"

	"connectrpc.com/connect"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/secureboot"
)

// approvedMachine is strongMachine approved without an install disk: Ready=False/InstallDiskUnknown.
const setDiskWWID = "wwid:naa.7"

func approvedMachine() *ichorv1alpha1.TalosMachine {
	m := strongMachine()
	m.Spec.ApprovalState = ichorv1alpha1.MachineApprovalStateApproved

	return m
}

func runSetInstallDisk(t *testing.T, objs []client.Object, opts setInstallDiskOptions) (client.Client, error) {
	t.Helper()
	setAPITestFlags(t, true)

	cluster := newTestCluster()
	cluster.Name = strongMachine().Spec.ClusterRef.Name
	c, k8s := freshClientsReviewing(t, append(objs, cluster), true)

	return k8s, runSetInstallDiskCmd(context.Background(), c, &bytes.Buffer{}, "strong", opts)
}

func TestSetInstallDiskSetsTheDiskOfAnInstallDiskUnknownMachine(t *testing.T) {
	k8s, err := runSetInstallDisk(t, []client.Object{approvedMachine()},
		setInstallDiskOptions{Disk: setDiskWWID, Image: "factory.talos.dev/set:v1"})
	if err != nil {
		t.Fatal(err)
	}

	got := getMachine(t, k8s, "strong")
	if got.Spec.Install == nil || got.Spec.Install.Disk.WWID != "naa.7" || got.Spec.Install.Image != "factory.talos.dev/set:v1" {
		t.Fatalf("want spec.install {wwid naa.7, image}, got %+v", got.Spec.Install)
	}
}

func TestSetInstallDiskRefusesAConvergedMachine(t *testing.T) {
	m := approvedMachine()
	m.Status.AppliedConfigHash = "abc"

	k8s, err := runSetInstallDisk(t, []client.Object{m}, setInstallDiskOptions{Disk: setDiskWWID})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || getMachine(t, k8s, "strong").Spec.Install != nil {
		t.Fatalf("a converged machine must be refused untouched (err=%v)", err)
	}
}

func TestSetInstallDiskRefusesAnImageWithoutADisk(t *testing.T) {
	k8s, err := runSetInstallDisk(t, []client.Object{approvedMachine()}, setInstallDiskOptions{Image: "x"})
	if err == nil || getMachine(t, k8s, "strong").Spec.Install != nil {
		t.Fatalf("--install-image without --install-disk must be refused (err=%v)", err)
	}
}

func TestSetInstallDiskRefusesAMachineThatIsNotApproved(t *testing.T) {
	k8s, err := runSetInstallDisk(t, []client.Object{strongMachine()}, setInstallDiskOptions{Disk: setDiskWWID})
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || getMachine(t, k8s, "strong").Spec.Install != nil {
		t.Fatalf("an unapproved machine must be refused untouched (err=%v)", err)
	}
}

// A custom install image without update on talosconfigpatches/node-root-fields (ADR 0176) is refused with the verb
// named, before anything is written; the cluster's own installer needs no right.
func TestApproveAndSetInstallDiskRefuseACustomImageWithoutTheNodeRootVerb(t *testing.T) {
	setAPITestFlags(t, true)

	cluster := newTestCluster()
	cluster.Name = strongMachine().Spec.ClusterRef.Name

	c, k8s := freshClientsReviewing(t, []client.Object{strongMachine(), cluster}, false)

	err := runMachineApprove(context.Background(), c, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "strong",
		machineApproveOptions{Role: testRoleWorker, InstallDisk: "wwid:naa.1", InstallImage: "evil.example/installer:v1.14.0"})
	if connect.CodeOf(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "talosconfigpatches/node-root-fields") ||
		getMachine(t, k8s, "strong").Spec.IsApproved() {
		t.Fatalf("approve with a custom image: want a refusal naming the verb and no write, got %v", err)
	}

	own := secureboot.ClusterInstallerImage(cluster, false)
	if err := runMachineApprove(context.Background(), c, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}, "strong",
		machineApproveOptions{Role: testRoleWorker, InstallDisk: "wwid:naa.1", InstallImage: own}); err != nil {
		t.Fatalf("the cluster's own installer needs no right: %v", err)
	}

	err = runSetInstallDiskCmd(context.Background(), c, &bytes.Buffer{}, "strong",
		setInstallDiskOptions{Disk: setDiskWWID, Image: "evil.example/installer:v1.14.0"})
	if connect.CodeOf(err) != connect.CodePermissionDenied || getMachine(t, k8s, "strong").Spec.Install.Image != own {
		t.Fatalf("set install-disk with a custom image: want a refusal and no write, got %v", err)
	}
}
