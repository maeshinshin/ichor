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
	"fmt"
	"reflect"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/deleteguard"
	"github.com/maeshinshin/ichor/pkg/endpointguard"
	"github.com/maeshinshin/ichor/pkg/render"
	"github.com/maeshinshin/ichor/pkg/secureboot"
)

var talosmachinelog = logf.Log.WithName("talosmachine-resource")

// SetupTalosMachineWebhookWithManager registers the webhook for TalosMachine in the manager.
func SetupTalosMachineWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &ichorv1alpha1.TalosMachine{}).
		WithValidator(&TalosMachineCustomValidator{
			APIReader: mgr.GetAPIReader(), Can: rightCheckFor(mgr.GetClient()), ControllerUser: controllerUsername(),
		}).
		Complete()
}

// +kubebuilder:webhook:path=/validate-ichor-maesh-dev-v1alpha1-talosmachine,mutating=false,failurePolicy=fail,timeoutSeconds=5,sideEffects=None,groups=ichor.maesh.dev,resources=talosmachines,verbs=create;update;delete,versions=v1alpha1,name=vtalosmachine-v1alpha1.kb.io,admissionReviewVersions=v1

// TalosMachineCustomValidator struct is responsible for validating the TalosMachine resource
// when it is created, updated, or deleted.
//
// NOTE: The +kubebuilder:object:generate=false marker prevents controller-gen from generating DeepCopy methods,
// as this struct is used only for temporary operations and does not need to be deeply copied.
type TalosMachineCustomValidator struct {
	// APIReader lists sibling TalosMachines to count live control planes
	// for the quorum check, bypassing the manager's cache: a cached read
	// can still report a control plane deleted moments ago, drifting the
	// count high -- the dangerous direction, since it is what lets a
	// second, concurrent deletion look safe when it is not. Every count goes through pkg/deleteguard's Count*
	// functions, the one place machines are listed for counting. It also
	// reads the machine's TalosCluster (count, schedulable).
	APIReader client.Reader
	// Can asks whether the requesting user holds a verb: approve on talosmachines/approval,
	// update on talosmachines/endpoint for an address the cluster does not declare,
	// and override on the machine for the last-worker guard.
	// nil means nobody does.
	Can RightCheck
	// ControllerUser is the controller's own username; it is never asked for the install-image right.
	ControllerUser string
}

// ValidateCreate implements webhook.CustomValidator so a webhook will be registered for the type TalosMachine.
func (v *TalosMachineCustomValidator) ValidateCreate(ctx context.Context, obj *ichorv1alpha1.TalosMachine) (admission.Warnings, error) {
	talosmachinelog.Info("Validation for TalosMachine upon creation", "name", obj.GetName())

	if err := refuseSystemNamespace("TalosMachine", obj.Namespace); err != nil {
		return nil, err
	}

	// A machine created already approved is an approval too.
	if err := v.checkEndpoint(ctx, nil, obj); err != nil {
		return nil, err
	}

	if err := v.checkApprover(ctx, nil, obj); err != nil {
		return nil, err
	}

	if err := v.checkInstallImage(ctx, nil, obj); err != nil {
		return nil, err
	}

	warns, err := v.secureBootInstallerWarnings(ctx, nil, obj)
	if err != nil {
		return nil, err
	}

	return append(approvalWarnings(nil, obj), warns...), v.checkApprovalCap(ctx, nil, obj)
}

// secureBootInstallerWarnings warns when a cluster that requires SecureBoot meets an
// approved machine whose install image is explicit and not the SecureBoot installer: the stock
// one installs an unsigned UKI that a SecureBoot firmware refuses. Ichor cannot tell a mirror of a
// custom-key installer from a stock one by name, so this only warns. Only a write that sets or
// changes the image is judged.
func (v *TalosMachineCustomValidator) secureBootInstallerWarnings(
	ctx context.Context, oldObj, newObj *ichorv1alpha1.TalosMachine,
) (admission.Warnings, error) {
	in := newObj.Spec.Install
	if !newObj.Spec.IsApproved() || in == nil || in.Image == "" || secureboot.IsSecureBootInstaller(in.Image) ||
		oldObj != nil && oldObj.Spec.Install != nil && oldObj.Spec.Install.Image == in.Image {
		return nil, nil
	}

	cluster, err := v.getCluster(ctx, newObj)
	if err != nil || cluster == nil || secureboot.Mode(cluster.Spec.Security) != ichorv1alpha1.SecureBootRequired {
		return nil, err
	}

	return admission.Warnings{fmt.Sprintf("spec.install.image %q is not a SecureBoot installer but cluster %s requires SecureBoot: the stock "+
		"installer writes an unsigned UKI that a SecureBoot firmware will not boot; use factory.talos.dev/metal-installer-secureboot/<schematic>:<version> "+
		"(or leave the image unset to install from the SecureBoot ISO you booted)", in.Image, cluster.Name)}, nil
}

// approvalWarnings are the DiscoveryWarnings of an approval whose picks are being written: a machine
// created approved, or an update that moves its install disk, NIC or disk roles. Nothing else
// is judged, so an unrelated edit to an approved machine gets no repeated warning.
func approvalWarnings(oldObj, newObj *ichorv1alpha1.TalosMachine) admission.Warnings {
	if !newObj.Spec.IsApproved() {
		return nil
	}

	if oldObj != nil && oldObj.Spec.IsApproved() &&
		reflect.DeepEqual(oldObj.Spec.Install, newObj.Spec.Install) &&
		reflect.DeepEqual(oldObj.Spec.Network, newObj.Spec.Network) &&
		reflect.DeepEqual(oldObj.Spec.Disks, newObj.Spec.Disks) {
		return nil
	}

	return admission.Warnings(newObj.DiscoveryWarnings())
}

// ValidateUpdate implements webhook.CustomValidator so a webhook will be registered for the type TalosMachine.
func (v *TalosMachineCustomValidator) ValidateUpdate(ctx context.Context, oldObj, newObj *ichorv1alpha1.TalosMachine) (admission.Warnings, error) {
	talosmachinelog.Info("Validation for TalosMachine upon update", "name", newObj.GetName())

	if isApprovedRole(oldObj, roleControlPlane) {
		if err := v.checkControlPlaneLeaves(ctx, oldObj, newObj); err != nil {
			return nil, err
		}
	}

	if err := v.checkEndpoint(ctx, oldObj, newObj); err != nil {
		return nil, err
	}

	if err := v.checkApprover(ctx, oldObj, newObj); err != nil {
		return nil, err
	}

	if err := v.checkRelabel(ctx, oldObj, newObj); err != nil {
		return nil, err
	}

	if err := v.checkInstallImage(ctx, oldObj, newObj); err != nil {
		return nil, err
	}

	if err := v.checkApprovalCap(ctx, oldObj, newObj); err != nil {
		return nil, err
	}

	// An approved worker that stops being one (rejected, re-roled, moved to
	// another cluster) leaves its old cluster just like a delete does.
	stillWorker := isApprovedRole(newObj, roleWorker) && sameCluster(oldObj, newObj)
	if isApprovedRole(oldObj, roleWorker) && !stillWorker {
		return approvalWarnings(oldObj, newObj), v.checkWorkerLeaves(ctx, oldObj)
	}

	sbWarns, err := v.secureBootInstallerWarnings(ctx, oldObj, newObj)
	if err != nil {
		return nil, err
	}

	return append(approvalWarnings(oldObj, newObj), sbWarns...), nil
}

const (
	roleControlPlane = "controlplane"
	roleWorker       = "worker"
)

func isApprovedRole(m *ichorv1alpha1.TalosMachine, role string) bool {
	return m != nil && m.Spec.Role == role && m.Spec.IsApproved()
}

func sameCluster(a, b *ichorv1alpha1.TalosMachine) bool {
	return a.Spec.ClusterRef.Name == b.Spec.ClusterRef.Name
}

// getCluster reads the machine's TalosCluster directly. A missing or
// deleting cluster returns nil, nil: there is nothing to compare against, and
// a cluster teardown must be able to cascade into its machines.
func (v *TalosMachineCustomValidator) getCluster(ctx context.Context, m *ichorv1alpha1.TalosMachine) (*ichorv1alpha1.TalosCluster, error) {
	var c ichorv1alpha1.TalosCluster
	if err := v.APIReader.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.ClusterRef.Name}, &c); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if !c.DeletionTimestamp.IsZero() {
		return nil, nil
	}

	return &c, nil
}

// can asks the requesting user's right; a missing checker or a failed check refuses.
func (v *TalosMachineCustomValidator) can(ctx context.Context, verb, sub string, m *ichorv1alpha1.TalosMachine) error {
	var ok bool

	if v.Can != nil {
		var err error
		if ok, err = v.Can(ctx, verb, "talosmachines", sub, m.Name, m.Namespace); err != nil {
			return fmt.Errorf("cannot check the %q right on talosmachines/%s: %w", verb, sub, err)
		}
	}

	if !ok {
		return fmt.Errorf("you need the %q verb on talosmachines/%s", verb, sub)
	}

	return nil
}

// checkApprover requires approve on talosmachines/approval for the transition into approved, and for a move or a promotion to control plane of an approved machine (at
// creation too): the controller then pushes the cluster's rendered configuration, with its CA keys,
// to the machine, on the requester's behalf.
func (v *TalosMachineCustomValidator) checkApprover(ctx context.Context, oldObj, newObj *ichorv1alpha1.TalosMachine) error {
	if !newObj.Spec.IsApproved() {
		return nil
	}

	reason := "approving a node hands it the cluster's configuration"

	if oldObj != nil && oldObj.Spec.IsApproved() {
		switch {
		case !sameCluster(oldObj, newObj):
			reason = "moving an approved node to another cluster is a new approval: it hands the node that cluster's configuration"
		case newObj.Spec.Role == roleControlPlane && oldObj.Spec.Role != roleControlPlane:
			reason = "promoting an approved node to control plane is a new approval: it hands the node the control-plane secrets"
		default:
			return nil
		}
	}

	if err := v.can(ctx, ichorv1alpha1.MachineApproveVerb, ichorv1alpha1.MachineApprovalSubresource, newObj); err != nil {
		return fmt.Errorf("%s: %w", reason, err)
	}

	return nil
}

// checkInstallImage keeps spec.install.image, the per-machine form of machine.install.image, behind the node-root
// verb (ADR 0176): an image other than the cluster's own installer (stock or SecureBoot variant) makes the node
// install an OS of the writer's choosing with the cluster's configuration. Empty, the default and an unchanged
// image need no verb. A cluster that cannot be read refuses.
func (v *TalosMachineCustomValidator) checkInstallImage(ctx context.Context, oldObj, newObj *ichorv1alpha1.TalosMachine) error {
	if newObj.Spec.Install == nil || newObj.Spec.Install.Image == "" {
		return nil
	}

	image := newObj.Spec.Install.Image
	if oldObj != nil && oldObj.Spec.Install != nil && oldObj.Spec.Install.Image == image && sameCluster(oldObj, newObj) {
		return nil
	}

	req, err := admission.RequestFromContext(ctx)
	if err == nil && v.ControllerUser != "" && req.UserInfo.Username == v.ControllerUser {
		return nil
	}

	cluster, err := v.getCluster(ctx, newObj)
	if err != nil {
		return fmt.Errorf("spec.install.image %q needs the cluster's default installer to compare with, and cluster %q could not be read: %w",
			image, newObj.Spec.ClusterRef.Name, err)
	}

	if cluster != nil && secureboot.TracksCluster(cluster, image) {
		return nil
	}

	var ok bool

	if v.Can != nil {
		if ok, err = v.Can(ctx, ichorv1alpha1.NodeRootFieldsVerb, "talosconfigpatches", ichorv1alpha1.NodeRootFieldsSubresource, "", newObj.Namespace); err != nil {
			return fmt.Errorf("cannot check the %q right on talosconfigpatches/%s: %w", ichorv1alpha1.NodeRootFieldsVerb, ichorv1alpha1.NodeRootFieldsSubresource, err)
		}
	}

	if !ok {
		return fmt.Errorf("spec.install.image %q is not the installer of cluster %q: a node installs whatever OS it names, with the cluster's configuration, "+
			"so only an administrator may set it: you need the %q verb on talosconfigpatches/%s (ADR 0176)",
			image, newObj.Spec.ClusterRef.Name, ichorv1alpha1.NodeRootFieldsVerb, ichorv1alpha1.NodeRootFieldsSubresource)
	}

	return nil
}

// checkRelabel stops spec.nodeLabels from being a way round the node-root gate (ADR 0176): a label change or a
// cluster move that makes the machine newly match a selector-layer patch holding node-root fields needs the
// node-root verb on that patch, as writing it would. "Before" is the old cluster's patches against the old
// labels, "after" the new cluster's against the new. The renderer matches a labelSelector against
// spec.nodeLabels only (render.selectorMatches).
func (v *TalosMachineCustomValidator) checkRelabel(ctx context.Context, oldObj, newObj *ichorv1alpha1.TalosMachine) error {
	if reflect.DeepEqual(oldObj.Spec.NodeLabels, newObj.Spec.NodeLabels) && sameCluster(oldObj, newObj) {
		return nil
	}

	var patches ichorv1alpha1.TalosConfigPatchList
	if err := v.APIReader.List(ctx, &patches, client.InNamespace(newObj.Namespace)); err != nil {
		return fmt.Errorf("listing the patches to check the new labels: %w", err)
	}

	oldCluster := &ichorv1alpha1.TalosCluster{Name: oldObj.Spec.ClusterRef.Name, Namespace: oldObj.Namespace}
	newCluster := &ichorv1alpha1.TalosCluster{Name: newObj.Spec.ClusterRef.Name, Namespace: newObj.Namespace}

	for i := range patches.Items {
		p := patches.Items[i : i+1]
		cfg, convErr := storedConfig(&p[0])
		if p[0].Spec.Layer != "selector" || (convErr == nil && len(ichorv1alpha1.NodeRootFieldsChanged(nil, cfg)) == 0) {
			continue
		}

		before, err := render.SelectPatches(oldCluster, oldObj, p)
		if err != nil {
			continue // an invalid selector matches nothing
		}

		after, err := render.SelectPatches(newCluster, newObj, p)
		if err != nil || len(after) == 0 || len(before) > 0 {
			continue
		}

		var ok bool

		if v.Can != nil {
			var err error
			if ok, err = v.Can(ctx, ichorv1alpha1.NodeRootFieldsVerb, "talosconfigpatches", ichorv1alpha1.NodeRootFieldsSubresource, p[0].Name, p[0].Namespace); err != nil {
				return fmt.Errorf("cannot check the %q right on talosconfigpatches/%s: %w", ichorv1alpha1.NodeRootFieldsVerb, ichorv1alpha1.NodeRootFieldsSubresource, err)
			}
		}

		if !ok {
			return fmt.Errorf("the new nodeLabels or cluster bring this machine under patch %q, which carries node-root fields (they run code or reach host paths "+
				"and keys on every node it selects): you need the %q verb on talosconfigpatches/%s",
				p[0].Name, ichorv1alpha1.NodeRootFieldsVerb, ichorv1alpha1.NodeRootFieldsSubresource)
		}
	}

	return nil
}

// checkEndpoint judges spec.endpoint when a machine is created, changes endpoint, or changes
// cluster: never loopback, link-local, unspecified, multicast or inside the cluster's own pod or
// service ranges; and only an address the cluster's spec.discovery declares, unless the user holds
// update on talosmachines/endpoint. An update that leaves both alone is not judged, so a machine
// whose address was declared once stays editable.
func (v *TalosMachineCustomValidator) checkEndpoint(ctx context.Context, oldObj, newObj *ichorv1alpha1.TalosMachine) error {
	if oldObj != nil && oldObj.Spec.Endpoint == newObj.Spec.Endpoint && sameCluster(oldObj, newObj) {
		return nil
	}

	cluster, err := v.getCluster(ctx, newObj)
	if err != nil {
		return err
	}

	if cluster == nil {
		cluster = &ichorv1alpha1.TalosCluster{}
	}

	if err := endpointguard.Forbidden(newObj.Spec.Endpoint, cluster); err != nil {
		return fmt.Errorf("spec.endpoint %q is refused: %w", newObj.Spec.Endpoint, err)
	}

	if endpointguard.InDiscovery(newObj.Spec.Endpoint, cluster) {
		return nil
	}

	if err := v.can(ctx, ichorv1alpha1.MachineEndpointVerb, ichorv1alpha1.MachineEndpointSubresource, newObj); err != nil {
		return fmt.Errorf("spec.endpoint %q is not an address of the cluster's spec.discovery (addresses, cidrs): %w", newObj.Spec.Endpoint, err)
	}

	return nil
}

// checkApprovalCap enforces "no approving more control planes than
// configured": only on the transition into an approved
// control plane of a cluster (oldObj nil on create).
func (v *TalosMachineCustomValidator) checkApprovalCap(ctx context.Context, oldObj, newObj *ichorv1alpha1.TalosMachine) error {
	if !isApprovedRole(newObj, roleControlPlane) {
		return nil
	}
	if isApprovedRole(oldObj, roleControlPlane) && sameCluster(oldObj, newObj) {
		return nil
	}

	cluster, err := v.getCluster(ctx, newObj)
	if err != nil || cluster == nil {
		return err
	}

	// newObj is not stored as an approved control plane yet, so the count
	// excludes it.
	current, err := deleteguard.CountApprovedControlPlanes(ctx, v.APIReader, newObj.Namespace, newObj.Spec.ClusterRef.Name)
	if err != nil {
		return err
	}

	return deleteguard.CheckControlPlaneApproval(current, int(cluster.Spec.ControlPlane.Count))
}

// checkWorkerLeaves refuses removing the last approved worker of a cluster
// whose control planes are unschedulable. m is stored approved, so the count
// includes it.
func (v *TalosMachineCustomValidator) checkWorkerLeaves(ctx context.Context, m *ichorv1alpha1.TalosMachine) error {
	cluster, err := v.getCluster(ctx, m)
	if err != nil || cluster == nil || !isUnschedulable(cluster) {
		return err
	}

	workers, err := deleteguard.CountApprovedWorkers(ctx, v.APIReader, m.Namespace, m.Spec.ClusterRef.Name)
	if err != nil {
		return err
	}

	return v.Can.checkLastWorker(ctx, workers-1, "talosmachines", m.Name, m.Namespace)
}

// checkControlPlaneLeaves guards an approved control plane against leaving its cluster by an update.
// A converged control plane cannot change cluster or role in place (ADR 0128), so a re-role or a move
// is refused outright; an un-approve is a removal and runs the checks a delete runs.
func (v *TalosMachineCustomValidator) checkControlPlaneLeaves(ctx context.Context, oldObj, newObj *ichorv1alpha1.TalosMachine) error {
	if newObj.Spec.Role != roleControlPlane || !sameCluster(oldObj, newObj) {
		return fmt.Errorf("approved control plane %q cannot change its role or cluster: it is an etcd member "+
			"(remove the machine with `ichor` remove or reset, then add it again)", newObj.Name)
	}

	if newObj.Spec.IsApproved() {
		return nil
	}

	return v.checkControlPlaneRemoval(ctx, oldObj)
}

// ValidateDelete implements webhook.CustomValidator so a webhook will be registered for the type TalosMachine.
func (v *TalosMachineCustomValidator) ValidateDelete(ctx context.Context, obj *ichorv1alpha1.TalosMachine) (admission.Warnings, error) {
	talosmachinelog.Info("Validation for TalosMachine upon deletion", "name", obj.GetName())

	if err := checkDelete(ctx, obj.GetAnnotations()); err != nil {
		return nil, err
	}

	if isApprovedRole(obj, roleWorker) {
		return nil, v.checkWorkerLeaves(ctx, obj)
	}

	// Only an approved control plane has ever joined etcd (design: approval is
	// what lets the controller render and apply config); any other machine
	// cannot affect quorum, so the annotation check above is the whole story.
	if !isApprovedRole(obj, roleControlPlane) {
		return nil, nil
	}

	return nil, v.checkControlPlaneRemoval(ctx, obj)
}

// checkControlPlaneRemoval runs the quorum, last-control-plane and declared-count checks for an
// approved control plane leaving; obj is stored approved, so the count includes it.
func (v *TalosMachineCustomValidator) checkControlPlaneRemoval(ctx context.Context, obj *ichorv1alpha1.TalosMachine) error {
	// The quorum guard protects a cluster that still exists (ADR 0010). With its TalosCluster gone or
	// deleting, nothing is managed any more and the machine is released: the allow-delete check above
	// is all that applies. getCluster answers nil for both.
	if cluster, err := v.getCluster(ctx, obj); err != nil || cluster == nil {
		return err
	}

	// Note: two concurrent deletes of different control planes in the
	// same cluster can both List before either delete commits, so both see
	// the pre-deletion count and both get admitted, together breaking
	// quorum. This is not a lock problem: admission is never serialized
	// with the commit it's gatekeeping, so no lock around this List closes
	// it -- counting objects can't enforce a cross-request invariant by
	// itself.
	//
	// The real fix -- design's "Nodes" ordered removal sequence -- now
	// exists (internal/controller/removal.go): a finalizer intercepts the
	// actual deletion and recounts under the per-cluster lock, where a
	// concurrent sibling removal has to wait its turn rather than racing.
	// This check stays anyway (not replaced):
	// it is the only one of the two that can refuse synchronously, at
	// admission time, with a message `kubectl delete` shows immediately,
	// and it still correctly refuses the single-delete case on its own.
	// removal.go's check is the authoritative one for the case this one
	// cannot see -- concurrent deletes of different control planes -- and
	// is what actually decides whether the object ever stops existing.
	//
	// A control plane that never converged is not an etcd member, so its removal takes nothing from
	// quorum, and it is not counted as one of the members the others would leave behind. The webhook
	// cannot ask etcd; the removal finalizer confirms against the live member list.
	if deleteguard.NeverConverged(obj) {
		return nil
	}

	controlPlanes, err := deleteguard.CountControlPlaneMembers(ctx, v.APIReader, obj.Namespace, obj.Spec.ClusterRef.Name, obj.Name)
	if err != nil {
		return err
	}

	return deleteguard.CheckControlPlaneQuorum(controlPlanes)
}
