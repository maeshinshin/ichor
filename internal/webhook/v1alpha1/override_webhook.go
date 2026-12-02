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
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/internal/etcdbackup"
	"github.com/maeshinshin/ichor/pkg/deleteguard"
	"github.com/maeshinshin/ichor/pkg/ichorconfig"
	"github.com/maeshinshin/ichor/pkg/render"
	"github.com/maeshinshin/ichor/pkg/upgrade"
)

// OverrideVerb is the RBAC verb that lets a user remove an Ichor finalizer from a deleting
// CR, run a destructive operation or override a per-object guard.
const OverrideVerb = "override"

const (
	opCreate = "CREATE"
	opUpdate = "UPDATE"
)

const (
	overrideWebhookPath  = "/validate-ichor-maesh-dev-v1alpha1-override"
	ichorFinalizerPrefix = "ichor.maesh.dev/"
	ichorGroup           = "ichor.maesh.dev"
)

var overridelog = logf.Log.WithName("override-webhook")

// +kubebuilder:webhook:path=/validate-ichor-maesh-dev-v1alpha1-override,mutating=false,failurePolicy=fail,timeoutSeconds=5,sideEffects=None,groups=ichor.maesh.dev,resources=talosmachines,verbs=update,versions=v1alpha1,name=voverride-v1alpha1.kb.io,admissionReviewVersions=v1
// +kubebuilder:webhook:path=/validate-ichor-maesh-dev-v1alpha1-override,mutating=false,failurePolicy=fail,timeoutSeconds=5,sideEffects=None,groups=ichor.maesh.dev,resources=talosoperations,verbs=create;update,versions=v1alpha1,name=voverrideop-v1alpha1.kb.io,admissionReviewVersions=v1
// +kubebuilder:webhook:path=/validate-ichor-maesh-dev-v1alpha1-override,mutating=false,failurePolicy=fail,timeoutSeconds=5,sideEffects=None,groups=ichor.maesh.dev,resources=talosclusters,verbs=create;update,versions=v1alpha1,name=vauthentication-v1alpha1.kb.io,admissionReviewVersions=v1
// +kubebuilder:webhook:path=/validate-ichor-maesh-dev-v1alpha1-override,mutating=false,failurePolicy=fail,timeoutSeconds=5,sideEffects=None,groups=ichor.maesh.dev,resources=talosetcdbackups,verbs=create;update,versions=v1alpha1,name=vsecretrefs-v1alpha1.kb.io,admissionReviewVersions=v1
// +kubebuilder:webhook:path=/validate-ichor-maesh-dev-v1alpha1-override,mutating=false,failurePolicy=fail,timeoutSeconds=5,sideEffects=None,groups=ichor.maesh.dev,resources=talosconfigpatches,verbs=create;update,versions=v1alpha1,name=vnoderoot-v1alpha1.kb.io,admissionReviewVersions=v1
// +kubebuilder:rbac:groups=authorization.k8s.io,resources=subjectaccessreviews,verbs=create

// OverrideOptions configures the override admission check.
type OverrideOptions struct {
	// ExemptUsers are the exact usernames never checked: Ichor's own
	// controller and the Kubernetes controllers that cascade deletions
	// (see DefaultExemptUsers).
	ExemptUsers []string
}

// DefaultExemptUsers names the identities whose writes the check must never
// stop, by exact username, never by group or
// namespace.
func DefaultExemptUsers(controllerNamespace, controllerServiceAccount string) []string {
	sa := func(ns, name string) string { return "system:serviceaccount:" + ns + ":" + name }

	users := []string{
		// A namespace or owner deletion cascades into Ichor's CRs.
		sa("kube-system", "namespace-controller"),
		sa("kube-system", "generic-garbage-collector"),
	}
	if controllerNamespace != "" && controllerServiceAccount != "" {
		users = append(users, sa(controllerNamespace, controllerServiceAccount))
	}

	return users
}

// OverrideHandler rejects the removal of an ichor.maesh.dev finalizer from
// a deleting CR unless the requesting user holds the override verb on that
// object.
type OverrideHandler struct {
	// Client is uncached: it creates SubjectAccessReviews.
	Client      client.Client
	ExemptUsers []string
	// StorageExtensionsUser writes spec.schematic.id; the TalosCluster webhook limits it to that one write.
	StorageExtensionsUser string
}

// SetupOverrideWebhookWithManager registers the check on the manager's webhook server.
func SetupOverrideWebhookWithManager(mgr ctrl.Manager, opts OverrideOptions) error {
	direct, err := client.New(mgr.GetConfig(), client.Options{Scheme: mgr.GetScheme()})
	if err != nil {
		return fmt.Errorf("creating the uncached client: %w", err)
	}

	h := &OverrideHandler{Client: direct, ExemptUsers: opts.ExemptUsers, StorageExtensionsUser: storageExtensionsUsername()}
	mgr.GetWebhookServer().Register(overrideWebhookPath, &admission.Webhook{Handler: h})

	return nil
}

// Handle implements admission.Handler.
func (h *OverrideHandler) Handle(ctx context.Context, req admission.Request) admission.Response {
	switch req.Resource.Resource {
	case "talosoperations":
		return h.handleOperation(ctx, req)
	case "talosclusters":
		return h.handleCluster(ctx, req)
	case "talosetcdbackups":
		return h.handleEtcdBackup(ctx, req)
	case "talosconfigpatches":
		return h.handlePatch(ctx, req)
	}

	return h.checkFinalizerRemoval(ctx, req)
}

// checkFinalizerRemoval refuses removing an ichor.maesh.dev finalizer from an object, deleting or live, unless
// the user holds override on it. Finalizers are the controller's: machine-removal on a
// TalosMachine, etcd-restore, ca-rotation and key-rotation on a TalosOperation.
func (h *OverrideHandler) checkFinalizerRemoval(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation != opUpdate {
		return admission.Allowed("")
	}

	if slices.Contains(h.ExemptUsers, req.UserInfo.Username) {
		return admission.Allowed("exempt: Ichor's controller or a Kubernetes cascading-delete controller")
	}

	var old, updated unstructured.Unstructured
	if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the stored object: %w", err))
	}

	if err := json.Unmarshal(req.Object.Raw, &updated); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the new object: %w", err))
	}

	if !removesIchorFinalizer(&old, &updated) {
		return admission.Allowed("")
	}

	if r := h.require(ctx, req, OverrideVerb, req.Resource.Resource, "", req.Name,
		fmt.Sprintf("removing an %s* finalizer from a %s is refused unless you hold the %q verb "+
			"(the controller is still working on it: this orphans a node or an etcd member)", ichorFinalizerPrefix, req.Resource.Resource, OverrideVerb)); r != nil {
		return *r
	}

	overridelog.Info("write admitted under override", "user", req.UserInfo.Username, "name", req.Name, "operation", req.Operation)

	return admission.Allowed("")
}

// handlePatch gates the node-root fields of a TalosConfigPatch (ADR 0176): setting or changing one needs
// update on talosconfigpatches/node-root-fields, asked as the requesting user. A write that leaves them as
// they were, removes them, or deletes the patch is not asked. The controller (ExemptUsers) is never stopped.
func (h *OverrideHandler) handlePatch(ctx context.Context, req admission.Request) admission.Response {
	if resp := h.checkFinalizerRemoval(ctx, req); !resp.Allowed {
		return resp
	}

	if slices.Contains(h.ExemptUsers, req.UserInfo.Username) || (req.Operation != opCreate && req.Operation != opUpdate) {
		return admission.Allowed("")
	}

	var updated, old ichorv1alpha1.TalosConfigPatch
	if err := json.Unmarshal(req.Object.Raw, &updated); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the patch: %w", err))
	}

	if req.Operation == opUpdate {
		if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the stored patch: %w", err))
		}
	}

	// A patch of Ichor v0.2 not migrated yet holds its settings in spec.documents: the migration to spec.config
	// (ichor migrate patches, the installer) writes what is already there, so it is compared with that.
	oldConfig, convErr := storedConfig(&old)

	fields := ichorv1alpha1.NodeRootFieldsChanged(oldConfig, updated.Spec.Config)
	verbReason := "setting or changing %s needs the %q verb on talosconfigpatches/%s (ichor-admin holds it): " +
		"these fields run code or reach host paths and keys on every node the patch selects"

	// Retargeting a patch that already holds node-root fields sends them to other nodes: it is the same right.
	if held := ichorv1alpha1.NodeRootFieldsChanged(nil, oldConfig); len(fields) == 0 && len(held) > 0 && retargeted(&old.Spec, &updated.Spec) {
		fields = held
		verbReason = "retargeting a patch that carries node-root fields (%s) needs the %q verb on talosconfigpatches/%s (ichor-admin holds it): " +
			"it would apply them to other nodes"
	}

	// Documents Ichor cannot convert are rendered as stored, so they may hold anything: fail closed.
	if convErr != nil && len(fields) == 0 && retargeted(&old.Spec, &updated.Spec) {
		fields = []string{"documents Ichor cannot convert"}
		verbReason = "retargeting a patch whose documents Ichor cannot convert (%s) needs the %q verb on talosconfigpatches/%s (ichor-admin holds it): " +
			"they may hold node-root fields, so an administrator must retarget it or migrate it by hand"
	}

	if len(fields) == 0 {
		return admission.Allowed("")
	}

	if r := h.require(ctx, req, ichorv1alpha1.NodeRootFieldsVerb, "talosconfigpatches", ichorv1alpha1.NodeRootFieldsSubresource, req.Name,
		fmt.Sprintf(verbReason, strings.Join(fields, ", "), ichorv1alpha1.NodeRootFieldsVerb, ichorv1alpha1.NodeRootFieldsSubresource)); r != nil {
		return *r
	}

	overridelog.Info("node-root fields changed", "user", req.UserInfo.Username, "patch", req.Name, "fields", fields)

	return admission.Allowed("")
}

// storedConfig is the settings a stored patch holds, whether in spec.config or in the deprecated spec.documents.
// The error means the documents cannot be converted: the renderer applies them as stored, so callers treat the
// patch as holding node-root fields.
func storedConfig(p *ichorv1alpha1.TalosConfigPatch) (*ichorconfig.Config, error) {
	if p.Spec.Config == nil && len(p.Spec.Documents) > 0 {
		return ichorv1alpha1.ConfigFromDocuments(p.Spec.Documents)
	}

	return p.Spec.Config, nil
}

// retargeted reports whether a patch update changes which nodes the patch reaches.
func retargeted(old, updated *ichorv1alpha1.TalosConfigPatchSpec) bool {
	return old.ClusterRef != updated.ClusterRef || old.Layer != updated.Layer || old.Priority != updated.Priority ||
		!apiequality.Semantic.DeepEqual(old.Target, updated.Target)
}

// handleOperation guards the dangerous operations, an etcd restore and the node action reset, wherever
// the TalosOperation comes from: the CLI and UI check override too, but a user
// with `create` on talosoperations can write the CR by hand. The
// typed-name confirmation is a CRD rule (confirm == machineRef.name), so it
// needs no copy here.
func (h *OverrideHandler) handleOperation(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation == opUpdate {
		return h.checkFinalizerRemoval(ctx, req)
	}

	if req.Operation != opCreate {
		return admission.Allowed("")
	}

	if err := refuseSystemNamespace("TalosOperation", req.Namespace); err != nil {
		return admission.Denied(err.Error())
	}

	var op ichorv1alpha1.TalosOperation
	if err := json.Unmarshal(req.Object.Raw, &op); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the operation: %w", err))
	}

	// There is no Ichor-owned CNI to operate on an unmanaged cluster, for any user.
	if op.Spec.Kind == ichorv1alpha1.TalosOperationKindCNI {
		var cluster ichorv1alpha1.TalosCluster

		key := client.ObjectKey{Namespace: req.Namespace, Name: op.Spec.ClusterRef.Name}
		if err := h.Client.Get(ctx, key, &cluster); client.IgnoreNotFound(err) != nil {
			return admission.Errored(http.StatusServiceUnavailable, fmt.Errorf("reading cluster %q: %w", key.Name, err))
		} else if err == nil && cluster.Spec.CNI.Preset == presetUnmanaged {
			return admission.Denied(ichorv1alpha1.CNINotManagedMessage)
		}
	}

	// Helm moves an install it owns, never the installer Job, for any user.
	if op.Spec.Kind == ichorv1alpha1.TalosOperationKindIchor {
		var inst ichorv1alpha1.IchorInstallation

		err := h.Client.Get(ctx, client.ObjectKey{Name: ichorv1alpha1.IchorInstallationName}, &inst)
		if client.IgnoreNotFound(err) != nil {
			return admission.Errored(http.StatusServiceUnavailable, fmt.Errorf("reading the IchorInstallation: %w", err))
		} else if err == nil && inst.HelmManaged() {
			return admission.Denied(ichorv1alpha1.IchorHelmManagedMessage)
		}
	}

	// Dropping the old service-account key before pods have refreshed their projected tokens locks out Ichor's
	// own controller and the CNI (hardware amendment), for any user.
	if why := op.Spec.KeyRotation.TokenSettleRefusal(); why != "" {
		return admission.Denied(why)
	}

	if slices.Contains(h.ExemptUsers, req.UserInfo.Username) {
		return admission.Allowed("")
	}

	// A destructive start needs the verb start on its subresource, on top of
	// the override requirements below. `create` on talosoperations cannot say which kind it is.
	if sub := op.Spec.StartSubresource(); sub != "" {
		if r := h.require(ctx, req, ichorv1alpha1.OperationStartVerb, "talosoperations", sub, req.Name,
			fmt.Sprintf("a %s operation needs the %q verb on talosoperations/%s", op.Spec.Kind, ichorv1alpha1.OperationStartVerb, sub)); r != nil {
			return *r
		}
	}

	// An etcd restore rewinds the whole cluster to a snapshot: it needs the verb on the cluster.
	if op.Spec.Kind == ichorv1alpha1.TalosOperationKindEtcdRestore {
		cluster := op.Spec.ClusterRef.Name

		if r := h.require(ctx, req, OverrideVerb, "talosclusters", "", cluster,
			fmt.Sprintf("an etcd restore rewinds the whole cluster: it needs the %q verb on talosclusters/%s", OverrideVerb, cluster)); r != nil {
			return *r
		}

		overridelog.Info("etcd restore admitted under override", "user", req.UserInfo.Username, "cluster", cluster)

		return admission.Allowed("")
	}

	if op.Spec.Kind != ichorv1alpha1.TalosOperationKindNode || op.Spec.Node == nil {
		return admission.Allowed("")
	}

	// A reset wipes the node; an override on any other action overrides the last-worker guard. Either
	// needs the verb on the machine (no reason is asked for).
	reset := op.Spec.Node.Action == ichorv1alpha1.NodeActionReset
	if !reset && !op.Spec.Node.Overrides() {
		return admission.Allowed("")
	}

	machine := op.Spec.Node.MachineRef.Name

	what := "a reset wipes the node"
	if !reset {
		what = "spec.node.override overrides the last-worker guard"
	}

	if r := h.require(ctx, req, OverrideVerb, "talosmachines", "", machine,
		fmt.Sprintf("%s: it needs the %q verb on talosmachines/%s", what, OverrideVerb, machine)); r != nil {
		return *r
	}

	overridelog.Info("node action admitted under override", "user", req.UserInfo.Username, "machine", machine, "action", op.Spec.Node.Action)

	return admission.Allowed("")
}

// removesIchorFinalizer reports whether updated drops an ichor.maesh.dev/*
// finalizer that old carries, deleting or not: dropping it on a live object and then deleting skips
// the controller's ordered removal.
func removesIchorFinalizer(old, updated *unstructured.Unstructured) bool {
	for _, f := range old.GetFinalizers() {
		if strings.HasPrefix(f, ichorFinalizerPrefix) && !slices.Contains(updated.GetFinalizers(), f) {
			return true
		}
	}

	return false
}

// require returns nil when the requesting user holds verb on resource (and subresource, when set),
// else the 503 for a failed check or a denial with the given message.
func (h *OverrideHandler) require(ctx context.Context, req admission.Request, verb, resource, subresource, name, denied string) *admission.Response {
	allowed, err := h.mayDo(ctx, req.UserInfo, verb, resource, subresource, name, req.Namespace)

	var r admission.Response

	switch {
	case err != nil:
		r = admission.Errored(http.StatusServiceUnavailable, fmt.Errorf("cannot check the %s right: %w", verb, err))
	case !allowed:
		r = admission.Denied(denied)
	default:
		return nil
	}

	return &r
}

// mayDo asks Kubernetes, with a SubjectAccessReview on the requesting user, whether they hold
// verb on resource (and subresource, when set).
func (h *OverrideHandler) mayDo(ctx context.Context, user authnv1.UserInfo, verb, resource, subresource, name, namespace string) (bool, error) {
	sar := &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User:   user.Username,
			UID:    user.UID,
			Groups: user.Groups,
			Extra:  extraOf(user.Extra),
			ResourceAttributes: &authzv1.ResourceAttributes{
				Group:       ichorGroup,
				Resource:    resource,
				Subresource: subresource,
				Verb:        verb,
				Name:        name,
				Namespace:   namespace,
			},
		},
	}

	if err := h.Client.Create(ctx, sar); err != nil {
		return false, err
	}

	return sar.Status.Allowed, nil
}

// AuthenticationVerb and AuthenticationSubresource are the RBAC right that gates a change to
// TalosCluster.spec.authentication: verb update on talosclusters/authentication.
const (
	AuthenticationVerb        = "update"
	AuthenticationSubresource = "authentication"
)

// ciliumValuesChanged reports whether updated carries Cilium values that differ from old's (the
// zero value on create). Values are compared as decoded JSON, so spacing and key order are no
// change. A layer that does not decode is compared by its bytes.
func ciliumValuesChanged(old, updated *ichorv1alpha1.TalosCluster) bool {
	a, errA := ciliumUserValues(old)
	b, errB := ciliumUserValues(updated)

	if errA != nil || errB != nil {
		return !reflect.DeepEqual(old.Spec.CNI.Cilium, updated.Spec.CNI.Cilium)
	}

	return (len(a) != 0 || len(b) != 0) && !reflect.DeepEqual(a, b)
}

// handleCluster gates a change to spec.authentication. An operator who could repoint the IdP could
// break sign-in for everyone, so the change needs `update` on talosclusters/authentication (asked as
// the requesting user, so a hand-written CR obeys it too), and the new value must be one the
// kube-apiserver will accept: the contract is v1.14 or later and the configuration it renders passes
// the apiserver's own validation. A write that leaves spec.authentication as it was is not checked,
// and the controller (ExemptUsers) is never stopped.
func (h *OverrideHandler) handleCluster(ctx context.Context, req admission.Request) admission.Response {
	if slices.Contains(h.ExemptUsers, req.UserInfo.Username) {
		return admission.Allowed("")
	}

	if req.Operation != opCreate && req.Operation != opUpdate {
		return admission.Allowed("")
	}

	var updated ichorv1alpha1.TalosCluster
	if err := json.Unmarshal(req.Object.Raw, &updated); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the cluster: %w", err))
	}

	var old ichorv1alpha1.TalosCluster

	if req.Operation == opUpdate {
		if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the stored cluster: %w", err))
		}
	}

	if resp := h.gateSecretReferences(ctx, req, "talosclusters", clusterSecretRefChanges(&old, &updated)); resp != nil {
		return *resp
	}

	if registriesLoosened(&old, &updated) {
		if r := h.require(ctx, req, ichorv1alpha1.RegistriesVerb, "talosclusters", ichorv1alpha1.RegistriesSubresource, req.Name,
			fmt.Sprintf("adding or changing a spec.registries entry needs the %q verb on talosclusters/%s (ichor-admin holds it): "+
				"a mirror endpoint decides which image every node pulls", ichorv1alpha1.RegistriesVerb, ichorv1alpha1.RegistriesSubresource)); r != nil {
			return *r
		}

		overridelog.Info("spec.registries changed", "user", req.UserInfo.Username, "cluster", req.Name)
	}

	// The storage-extensions identity writes spec.schematic.id; the TalosCluster webhook limits it to that one write.
	if imageSourceLoosened(&old, &updated) && (h.StorageExtensionsUser == "" || req.UserInfo.Username != h.StorageExtensionsUser) {
		if r := h.require(ctx, req, ichorv1alpha1.ImageSourceVerb, "talosclusters", ichorv1alpha1.ImageSourceSubresource, req.Name,
			fmt.Sprintf("setting or changing spec.imageFactoryURL or spec.schematic.id needs the %q verb on talosclusters/%s (ichor-admin holds it): "+
				"they choose the installer image every node boots", ichorv1alpha1.ImageSourceVerb, ichorv1alpha1.ImageSourceSubresource)); r != nil {
			return *r
		}

		overridelog.Info("the image source changed", "user", req.UserInfo.Username, "cluster", req.Name)
	}

	if ciliumValuesChanged(&old, &updated) {
		if r := h.require(ctx, req, ichorv1alpha1.CiliumValuesVerb, "talosclusters", ichorv1alpha1.CiliumValuesSubresource, req.Name,
			fmt.Sprintf("changing spec.cni.cilium.values needs the %q verb on talosclusters/%s (ichor-admin holds it): "+
				"the chart can run privileged pods on every node", ichorv1alpha1.CiliumValuesVerb, ichorv1alpha1.CiliumValuesSubresource)); r != nil {
			return *r
		}

		overridelog.Info("spec.cni.cilium.values changed", "user", req.UserInfo.Username, "cluster", req.Name)

		// After the verb is held, so a caller who lacks it is told about the verb and a caller who has it is told
		// to say so. A whole-object write that omits spec.cni.cilium, or sends cni as {}, reads the same after
		// defaulting as one that means to keep the values; clearing is spec.cni.cilium as {}.
		if stored, _ := ciliumUserValues(&old); len(stored) != 0 && updated.Spec.CNI.Cilium == nil {
			return admission.Denied("this update would drop spec.cni.cilium and the Cilium values in it; keep spec.cni.cilium.values, " +
				"or set spec.cni.cilium to {} (`ichor apply cni-values` with an empty file) to clear them on purpose")
		}
	}

	if reflect.DeepEqual(old.Spec.Authentication, updated.Spec.Authentication) {
		return admission.Allowed("")
	}

	if r := h.require(ctx, req, AuthenticationVerb, "talosclusters", AuthenticationSubresource, req.Name,
		fmt.Sprintf("changing spec.authentication needs the %q verb on talosclusters/%s: "+
			"it decides who can sign in to the Kubernetes API", AuthenticationVerb, AuthenticationSubresource)); r != nil {
		return *r
	}

	if err := render.ValidateAuthentication(&updated); err != nil {
		return admission.Denied(err.Error())
	}

	overridelog.Info("spec.authentication changed", "user", req.UserInfo.Username, "cluster", req.Name)

	return admission.Allowed("")
}

// SecretReferencesVerb and SecretReferencesSubresource are the RBAC right that gates setting or
// changing a field naming a Secret the controller (or the UI backend) reads with its own, broader
// privileges: verb update on <resource>/secret-references.
const (
	SecretReferencesVerb        = "update"
	SecretReferencesSubresource = "secret-references"
)

// imageSourceLoosened reports whether updated sets spec.imageFactoryURL or spec.schematic.id to a value other
// than old's that is not the default. Unset, or the stock factory and schematic, is the way back and is not listed.
func imageSourceLoosened(old, updated *ichorv1alpha1.TalosCluster) bool {
	schematic := func(c *ichorv1alpha1.TalosCluster) string {
		if c.Spec.Schematic == nil {
			return ""
		}

		return c.Spec.Schematic.ID
	}

	url, id := updated.Spec.ImageFactoryURL, schematic(updated)

	return url != old.Spec.ImageFactoryURL && url != "" && url != ichorv1alpha1.DefaultImageFactoryURL ||
		id != schematic(old) && id != "" && id != upgrade.DefaultSchematic
}

// registriesLoosened reports whether updated has a spec.registries entry that old does not hold unchanged
// (everything on create). Dropping an entry, or just its authSecretRef, is not listed.
func registriesLoosened(old, updated *ichorv1alpha1.TalosCluster) bool {
	for _, n := range updated.Spec.Registries {
		if !slices.ContainsFunc(old.Spec.Registries, func(o ichorv1alpha1.TalosClusterRegistry) bool {
			if n.AuthSecretRef == nil {
				o.AuthSecretRef = nil
			}

			return reflect.DeepEqual(o, n)
		}) {
			return true
		}
	}

	return false
}

// clusterSecretRefChanges lists the Secret references updated sets or changes relative to old
// (the zero value on create). A reference that is removed, or kept as it was, is not listed.
func clusterSecretRefChanges(old, updated *ichorv1alpha1.TalosCluster) []string {
	var changed []string

	if updated.Spec.SecretsRef != old.Spec.SecretsRef {
		changed = append(changed, "spec.secretsRef")
	}

	// A registry's credential goes to its endpoints, so a changed endpoint list counts as much as a
	// changed Secret name. hadPair remembers the (host, Secret) pairs to tell the two apart.
	had, hadPair := map[string]bool{}, map[string]bool{}

	for _, r := range old.Spec.Registries {
		if r.AuthSecretRef != nil {
			pair := r.Host + "\x00" + r.AuthSecretRef.Name
			hadPair[pair] = true
			had[pair+"\x00"+strings.Join(r.Endpoints, "\x00")] = true
		}
	}

	for _, r := range updated.Spec.Registries {
		if r.AuthSecretRef == nil {
			continue
		}

		pair := r.Host + "\x00" + r.AuthSecretRef.Name
		if had[pair+"\x00"+strings.Join(r.Endpoints, "\x00")] {
			continue
		}

		if hadPair[pair] {
			changed = append(changed, "spec.registries[].endpoints")
		} else {
			changed = append(changed, "spec.registries[].authSecretRef")
		}

		break
	}

	return changed
}

// handleEtcdBackup gates spec.destination.s3.credentialsSecretRef the same way, and the rest of the
// destination (where the credentials and the snapshots go), and refuses plain http without insecure.
func (h *OverrideHandler) handleEtcdBackup(ctx context.Context, req admission.Request) admission.Response {
	if req.Operation == opCreate {
		if err := refuseSystemNamespace("TalosEtcdBackup", req.Namespace); err != nil {
			return admission.Denied(err.Error())
		}
	}

	if (req.Operation != opCreate && req.Operation != opUpdate) || slices.Contains(h.ExemptUsers, req.UserInfo.Username) {
		return admission.Allowed("")
	}

	var updated, old ichorv1alpha1.TalosEtcdBackup
	if err := json.Unmarshal(req.Object.Raw, &updated); err != nil {
		return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the backup: %w", err))
	}

	if req.Operation == opUpdate {
		if err := json.Unmarshal(req.OldObject.Raw, &old); err != nil {
			return admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the stored backup: %w", err))
		}
	}

	var changed []string

	if updated.Spec.Destination.S3.CredentialsSecretRef != old.Spec.Destination.S3.CredentialsSecretRef {
		changed = append(changed, "spec.destination.s3.credentialsSecretRef")
	}

	// Where the credentials and snapshots go is as sensitive as which credentials.
	n, o := updated.Spec.Destination.S3, old.Spec.Destination.S3
	if n.Endpoint != o.Endpoint || n.Bucket != o.Bucket || n.Prefix != o.Prefix || n.Region != o.Region || n.Insecure != o.Insecure {
		changed = append(changed, "spec.destination.s3 (endpoint, bucket, prefix, region, insecure)")
	}

	// Plain http sends the access key id and the session token in clear: only with insecure: true.
	// Judged when the endpoint or the flag changes, so a backup that predates this keeps working.
	if (n.Endpoint != o.Endpoint || n.Insecure != o.Insecure) && strings.HasPrefix(strings.ToLower(n.Endpoint), "http://") && !n.Insecure {
		return admission.Denied("spec.destination.s3.endpoint is a plain http:// URL, which sends the credentials in clear; " +
			"use https:// or set spec.destination.s3.insecure to true")
	}

	if resp := h.gateSecretReferences(ctx, req, "talosetcdbackups", changed); resp != nil {
		return *resp
	}

	if req.Operation == opCreate {
		if resp := h.refuseSharedBackupPrefix(ctx, req); resp != nil {
			return *resp
		}
	}

	return admission.Allowed("")
}

// refuseSharedBackupPrefix denies a create whose endpoint, bucket and prefix another TalosEtcdBackup already
// writes. Retention prunes by prefix and the object key names no writer, so two backups on one prefix would
// delete each other's snapshots (ADR 0047). Create only: backups that already share a prefix keep working.
func (h *OverrideHandler) refuseSharedBackupPrefix(ctx context.Context, req admission.Request) *admission.Response {
	var nb ichorv1alpha1.TalosEtcdBackup
	if err := json.Unmarshal(req.Object.Raw, &nb); err != nil {
		r := admission.Errored(http.StatusBadRequest, fmt.Errorf("decoding the backup: %w", err))

		return &r
	}

	var all ichorv1alpha1.TalosEtcdBackupList
	if err := h.Client.List(ctx, &all); err != nil {
		r := admission.Errored(http.StatusInternalServerError, fmt.Errorf("listing the backups: %w", err))

		return &r
	}

	for i := range all.Items {
		if etcdbackup.SharesDestination(&nb, &all.Items[i]) {
			n := nb.Spec.Destination.S3
			r := admission.Denied(fmt.Sprintf("TalosEtcdBackup %s/%s already writes to bucket %q prefix %q: a second backup on one prefix "+
				"would prune its snapshots; use another spec.destination.s3.prefix", all.Items[i].Namespace, all.Items[i].Name, n.Bucket, n.Prefix))

			return &r
		}
	}

	return nil
}

// gateSecretReferences returns a denial (or an error) unless changed is empty or the requesting
// user holds update on <resource>/secret-references. nil means "carry on".
func (h *OverrideHandler) gateSecretReferences(ctx context.Context, req admission.Request, resource string, changed []string) *admission.Response {
	if len(changed) == 0 {
		return nil
	}

	if r := h.require(ctx, req, SecretReferencesVerb, resource, SecretReferencesSubresource, req.Name,
		fmt.Sprintf("setting or changing %s needs the %q verb on %s/%s: "+
			"the Secret it names is read with Ichor's own privileges", strings.Join(changed, ", "), SecretReferencesVerb, resource, SecretReferencesSubresource)); r != nil {
		return r
	}

	overridelog.Info("secret reference changed", "user", req.UserInfo.Username, "resource", resource, "name", req.Name, "fields", changed)

	return nil
}

// RightCheck tells whether the user behind the admission request in ctx holds verb on resource
// (and subresource, when set). Outside an admission request there is no user, so the answer is no.
type RightCheck func(ctx context.Context, verb, resource, subresource, name, namespace string) (bool, error)

// rightCheckFor asks Kubernetes with a SubjectAccessReview on the requesting user.
func rightCheckFor(c client.Client) RightCheck {
	h := &OverrideHandler{Client: c}

	return func(ctx context.Context, verb, resource, subresource, name, namespace string) (bool, error) {
		req, err := admission.RequestFromContext(ctx)
		if err != nil {
			return false, nil //nolint:nilerr // no admission request, no user to hold the verb
		}

		return h.mayDo(ctx, req.UserInfo, verb, resource, subresource, name, namespace)
	}
}

// checkLastWorker is deleteguard.CheckLastWorker with the override override: it asks the verb only
// when the guard would refuse, so ordinary requests cost no SubjectAccessReview. A failed check
// refuses (fail closed).
func (c RightCheck) checkLastWorker(ctx context.Context, workersAfter int, resource, name, namespace string) error {
	err := deleteguard.CheckLastWorker(true, workersAfter, false)
	if err == nil || c == nil {
		return err
	}

	allowed, aerr := c(ctx, OverrideVerb, resource, "", name, namespace)
	if aerr != nil {
		return fmt.Errorf("%w (and the %s right could not be checked: %w)", err, OverrideVerb, aerr)
	}

	if !allowed {
		return err
	}

	overridelog.Info("last-worker guard overridden under override", "resource", resource, "name", name)

	return deleteguard.CheckLastWorker(true, workersAfter, true)
}

func extraOf(in map[string]authnv1.ExtraValue) map[string]authzv1.ExtraValue {
	if in == nil {
		return nil
	}

	out := make(map[string]authzv1.ExtraValue, len(in))
	for k, v := range in {
		out[k] = authzv1.ExtraValue(v)
	}

	return out
}
