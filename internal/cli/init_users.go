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
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/mod/semver"
	appsv1 "k8s.io/api/apps/v1"
	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/internal/installer"
	"github.com/maeshinshin/ichor/pkg/ichorauth"
)

// `ichor init --ui-url https://... [--admin-user NAME]`.
//
// init installs Ichor from the embedded kustomize manifest, not from the Helm
// chart, so "turning users on" applies in place what ichorUI.users.enabled
// renders into the chart: the flags, port and Secret volumes of the ichor-ui
// Deployment, the internal port of its Service, and the credentials Secret.
// The kube-apiserver side is spec.authentication.ichor on the TalosCluster.

const (
	// initUsersMinContract is the first Talos contract with KubeAuthenticationConfig.
	initUsersMinContract = "v1.14"
	defaultAdminUser     = "admin"
	// defaultUIURL is the issuer when --ui-url is left out: the address `ichor ui` serves ichor-ui on
	// (its port-forward uses the Service's port, uiHTTPSPort).
	defaultUIURL = "https://localhost:8443"
	// Container names are the same on every install path; object names are not (kustomize
	// prefixes them), so objects are found by label.
	uiContainer          = installer.UIContainer
	controllerContainer  = installer.ControllerContainer
	controllerLabel      = "control-plane"
	controllerLabelValue = "controller-manager"
	schemeHTTPS          = "https"
	appNameIchor         = "ichor"
)

// uiSettings is what init customizes, in the form the installer re-derives on every upgrade.
// The customizing functions are the installer package's, so the two cannot drift.
func (o initOptions) uiSettings() installer.UISettings {
	s := installer.UISettings{
		ExternalURL: o.UIURL, KubeAPIServerURL: o.KubeAPIServerURL, KubeAPITLSServerName: o.KubeAPITLSServerName,
	}
	if o.uiTLSOn() {
		s.TLSSecretName = o.uiTLSSecretName()
	}

	return s
}

// prepareInitUsers fills in the sign-in defaults and then validates them. It runs before anything
// irreversible, so a bad URL or an old contract costs nothing. cmd ("init" or "adopt") prefixes the
// refusals: both commands set sign-in up through these functions, so the two cannot drift. Sign-in is
// always on; there is nothing to turn it off.
func prepareInitUsers(cmd string, opts initOptions) (initOptions, error) {
	opts.cmd = cmd
	opts.UIURL = cmp.Or(opts.UIURL, defaultUIURL)
	opts.AdminUser = cmp.Or(opts.AdminUser, defaultAdminUser)

	return opts, validateInitUsers(cmd, opts)
}

func validateInitUsers(cmd string, opts initOptions) error {
	if err := validateInitUIExtras(opts); err != nil {
		return err
	}

	u, err := url.Parse(opts.UIURL)
	if err != nil || u.Scheme != schemeHTTPS || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%s: --ui-url %q must be the https URL of ichor-ui, without query, fragment or credentials", cmd, opts.UIURL)
	}

	if semver.Compare(opts.VersionContract, initUsersMinContract) < 0 {
		return fmt.Errorf("%s: sign-in is always on and needs version contract %s or later (the kube-apiserver can trust Ichor's issuer "+
			"only through Talos's KubeAuthenticationConfig); %s is older. Use Talos %s or later (with adopt, upgrade Talos first)",
			cmd, initUsersMinContract, opts.VersionContract, initUsersMinContract)
	}

	return errors.Join(ichorauth.ValidateUserName(opts.AdminUser))
}

// ensureCredentialsSecret creates the empty store of password hashes ichor-ui's
// ServiceAccount may patch but cannot create. An existing Secret is kept.
func ensureCredentialsSecret(ctx context.Context, k client.Client, ns string, progress io.Writer) error {
	sec := &corev1.Secret{
		Namespace: ns, Name: ichorauth.CredentialsSecretName,
		Labels: map[string]string{"app.kubernetes.io/name": appNameIchor, "app.kubernetes.io/component": "ui"},
		Type:   corev1.SecretTypeOpaque,
	}

	err := createRetrying(ctx, k, sec, progress)
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("sign-in: creating the credentials Secret: %w", err)
	}

	return nil
}

// uiTargets are the three objects turning users on edits, already modified in
// memory. They are found by label and built before anything is written, so a
// missing or odd object fails init before the admin user exists.
type uiTargets struct {
	ui, controller *appsv1.Deployment
	svc            *corev1.Service

	// The edits made to each object, kept so a retried Update can redo them on a fresh copy.
	uiMut, ctrlMut func(*appsv1.Deployment) error
	svcMut         func(*corev1.Service) error
}

// findDeploymentByLabel returns the first Deployment in ns with label key=value.
func findDeploymentByLabel(ctx context.Context, k client.Reader, ns, key, value string) (*appsv1.Deployment, error) {
	var list appsv1.DeploymentList
	if err := k.List(ctx, &list, client.InNamespace(ns), client.MatchingLabels{key: value}); err != nil {
		return nil, fmt.Errorf("sign-in: listing Deployments labelled %s=%s in %s: %w", key, value, ns, err)
	}

	if len(list.Items) == 0 {
		return nil, fmt.Errorf("sign-in: no Deployment labelled %s=%s in namespace %s", key, value, ns)
	}

	return &list.Items[0], nil
}

// prepareUITargets finds and edits (in memory) the ichor-ui Deployment and
// Service and the controller Deployment: the in-place equivalent of the
// chart's ichorUI.users.enabled.
func prepareUITargets(ctx context.Context, k client.Client, ns string, s installer.UISettings) (*uiTargets, error) {
	ui, err := findDeploymentByLabel(ctx, k, ns, uiComponentLabel, uiComponentValue)
	if err != nil {
		return nil, err
	}

	mgr, err := findDeploymentByLabel(ctx, k, ns, controllerLabel, controllerLabelValue)
	if err != nil {
		return nil, err
	}

	svc, err := findUIService(ctx, k, ns)
	if err != nil {
		return nil, fmt.Errorf("sign-in: %w", err)
	}

	t := &uiTargets{ui: ui, controller: mgr, svc: svc}
	t.uiMut = func(d *appsv1.Deployment) error { return installer.CustomizeUI(d, s) }
	t.ctrlMut = func(d *appsv1.Deployment) error { return installer.CustomizeController(d, s) }
	t.svcMut = func(v *corev1.Service) error { installer.CustomizeService(v, s); return nil }

	if err := t.uiMut(ui); err != nil {
		return nil, err
	}

	if err := t.ctrlMut(mgr); err != nil {
		return nil, err
	}

	_ = t.svcMut(svc)

	return t, nil
}

func (t *uiTargets) apply(ctx context.Context, k client.Client, progress io.Writer) error {
	if err := updateRetrying(ctx, k, t.ui, t.uiMut, progress); err != nil {
		return fmt.Errorf("sign-in: updating the ichor-ui Deployment: %w", err)
	}

	if err := updateRetrying(ctx, k, t.svc, t.svcMut, progress); err != nil {
		return fmt.Errorf("sign-in: updating the ichor-ui Service: %w", err)
	}

	if err := updateRetrying(ctx, k, t.controller, t.ctrlMut, progress); err != nil {
		return fmt.Errorf("sign-in: updating the controller Deployment: %w", err)
	}

	return nil
}

// setClusterAuthentication turns on Ichor's issuer in the kube-apiserver
// (spec.authentication.ichor). It is a merge patch after the cluster exists, so
// the first configuration is the plain one and the rollout is a separate step.
func setClusterAuthentication(
	ctx context.Context, k client.Client, cluster *ichorv1alpha1.TalosCluster, externalURL string, progress io.Writer,
) error {
	if externalURL == "" {
		return nil
	}

	type specPatch struct {
		Authentication *ichorv1alpha1.TalosClusterAuthentication `json:"authentication"`
	}

	patch, err := json.Marshal(struct {
		Spec specPatch `json:"spec"`
	}{specPatch{&ichorv1alpha1.TalosClusterAuthentication{Ichor: &ichorv1alpha1.TalosClusterIchorIssuer{Enabled: true, URL: externalURL}}}})
	if err != nil {
		return err
	}

	err = retryInit(ctx, progress, func() error { return k.Patch(ctx, cluster, client.RawPatch(types.MergePatchType, patch)) })
	if err != nil {
		return fmt.Errorf("sign-in: setting spec.authentication.ichor on TalosCluster %q: %w", cluster.Name, err)
	}

	return nil
}

// checkAuthenticationAccess asks, read-only, whether the caller may update talosclusters/authentication, the
// right setClusterAuthentication needs, so a denial refuses before the first write.
func checkAuthenticationAccess(ctx context.Context, k client.Client, ns string) error {
	ssar := &authzv1.SelfSubjectAccessReview{Spec: authzv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authzv1.ResourceAttributes{
		Namespace: ns, Verb: "update", Group: ichorv1alpha1.GroupVersion.Group,
		Resource: resourceTalosClusters, Subresource: "authentication",
	}}}
	if err := k.Create(ctx, ssar); err != nil {
		return fmt.Errorf("sign-in: checking the right to set spec.authentication: %w", err)
	}

	if !ssar.Status.Allowed {
		return errors.New("sign-in: you may not update talosclusters/authentication, which setting spec.authentication.ichor needs: " +
			"ask for that right (nothing was changed)")
	}

	return nil
}

// hasPassword reports whether a credentials entry holds a password. A user who signs in only through the upstream
// provider has an entry with an empty hash. An unreadable entry counts, so that it is never overwritten.
func hasPassword(entry []byte) bool {
	c, err := ichorauth.ParseCredential(entry)

	return len(entry) > 0 && (err != nil || c.Hash != "")
}

// canSignIn reports whether u has a password, or a link it has signed in with, given its credentials entry.
func canSignIn(u *ichorv1alpha1.IchorUser, entry []byte) bool {
	return hasPassword(entry) || (u.Spec.Upstream != nil && len(entry) > 0)
}

// adminState reports whether the IchorUser name exists and can sign in, or has a password without a user.
func adminState(ctx context.Context, k client.Reader, ns, name string) (user, credential bool, err error) {
	var u ichorv1alpha1.IchorUser

	switch err := k.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &u); {
	case err == nil:
		user = true
	case !apierrors.IsNotFound(err):
		return false, false, fmt.Errorf("sign-in: reading the IchorUser %q: %w", name, err)
	}

	var sec corev1.Secret

	switch err := k.Get(ctx, types.NamespacedName{Namespace: ns, Name: ichorauth.CredentialsSecretName}, &sec); {
	case err == nil:
		credential = canSignIn(&u, sec.Data[name])
	case !apierrors.IsNotFound(err):
		return false, false, fmt.Errorf("sign-in: reading the credentials Secret: %w", err)
	}

	return user, credential, nil
}

// signInUnfinished is the evidence of a part-failed sign-in run on an ichor-ui that has users on: no IchorUser
// holds the admin role at all (whatever its name), the credentials Secret is missing, or no admin has a password
// in it or has signed in through the upstream provider.
func signInUnfinished(ctx context.Context, k client.Reader, ns string) (bool, error) {
	var users ichorv1alpha1.IchorUserList
	if err := k.List(ctx, &users, client.InNamespace(ns)); err != nil {
		return false, fmt.Errorf("sign-in: listing the IchorUsers: %w", err)
	}

	admins := slices.DeleteFunc(users.Items, func(u ichorv1alpha1.IchorUser) bool { return !slices.Contains(u.Spec.Roles, ichorauth.RoleAdmin) })
	if len(admins) == 0 {
		return true, nil
	}

	var sec corev1.Secret

	err := k.Get(ctx, types.NamespacedName{Namespace: ns, Name: ichorauth.CredentialsSecretName}, &sec)
	if err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("sign-in: reading the credentials Secret: %w", err)
	}

	return err != nil || !slices.ContainsFunc(admins, func(u ichorv1alpha1.IchorUser) bool {
		return canSignIn(&u, sec.Data[u.Name])
	}), nil
}

// ensureAdmin makes the first administrator whole and returns the generated password, or "" when the
// administrator already has its password (a re-run after a part-failed run reuses it, never resets it).
func ensureAdmin(ctx context.Context, k client.Client, ns, name string, errw io.Writer) (string, error) {
	user, credential, err := adminState(ctx, k, ns, name)
	if err != nil {
		return "", err
	}

	if user && credential {
		_, _ = fmt.Fprintf(errw, "sign-in: administrator %q exists already, so it is kept\n", name)

		return "", nil
	}

	password, err := ichorauth.GeneratePassword()
	if err != nil {
		return "", fmt.Errorf("sign-in: generating the admin password: %w", err)
	}

	if user { // created by a run that stopped before storing its password
		cred, err := ichorauth.NewCredential(password, true, time.Now())
		if err != nil {
			return "", fmt.Errorf("sign-in: hashing the admin password: %w", err)
		}

		if err := patchCredential(ctx, k, ns, name, cred); err != nil {
			return "", fmt.Errorf("sign-in: storing the admin password: %w", err)
		}

		return password, nil
	}

	spec := userSpec{Name: name, DisplayName: name, Roles: []string{ichorauth.RoleAdmin}}
	if err := createUserWithPassword(ctx, k, ns, spec, password, time.Now(), errw); err != nil {
		return "", fmt.Errorf("sign-in: creating the first admin: %w", err)
	}

	return password, nil
}

// initUsers runs the --ui-url half of init after Ichor is installed and before
// the TalosCluster exists: credentials Secret, first admin (before the switch,
// so nobody is locked out), then the switch. It returns the generated password.
func initUsers(ctx context.Context, opts initOptions, k client.Client, errw io.Writer) (password string, err error) {
	ns := opts.ichorNS()

	// Everything that can fail on the cluster's shape is checked before the first write.
	targets, err := prepareUITargets(ctx, k, ns, opts.uiSettings())
	if err != nil {
		return "", err
	}

	if err := checkUITLSSecret(ctx, k, ns, opts); err != nil {
		return "", err
	}

	if err := storeUITLSSecret(ctx, k, ns, opts, errw); err != nil {
		return "", err
	}

	if err := ensureCredentialsSecret(ctx, k, ns, errw); err != nil {
		return "", err
	}

	password, err = ensureAdmin(ctx, k, ns, opts.AdminUser, errw)
	if err != nil {
		return "", err
	}

	if err := targets.apply(ctx, k, errw); err != nil {
		return password, err
	}

	_, _ = fmt.Fprintf(errw, "sign-in: users are on in ichor-ui (issuer %s); first admin %q created\n", opts.UIURL, opts.AdminUser)

	return password, nil
}

// authRolloutNotice is what init and adopt say once spec.authentication.ichor is set: the restart
// is not automatic, it waits for the operator's rollout.
const authRolloutNotice = "spec.authentication.ichor is set; the controller renders the kube-apiserver authentication " +
	"config next. Applying it restarts kube-apiserver on each control plane, so nodes report APIServerRestartRequired " +
	"until you run `ichor rollout config` (or Apply in the Overview page's attention list), which rolls one control plane at a time"

// uiReachNotice asks for the https address the issuer URL names: Ichor installs nothing at it.
func uiReachNotice(uiURL string) string {
	return fmt.Sprintf("make ichor-ui reachable at %s over https (an Ingress, Gateway or LoadBalancer in front of "+
		"the ichor-ui Service (label %s=%s), or ichorUI.tls.secretName); Ichor installs none", uiURL, uiComponentLabel, uiComponentValue)
}

// initEpilogue ends init's output: on success how long it took, then what the operator has to do
// (the steps that follow the sign-in, and the generated
// password, once, verbatim), then the commands to run next. A failed run prints no total and no
// next steps, but still the password: by then the user exists and nothing else could show it.
func initEpilogue(p *progress, opts initOptions, password string, ok, rolledOut bool) {
	if opts.DryRun {
		return // a dry run has nothing to hand over
	}

	if ok {
		p.Done()
	}

	p.Info(fmt.Sprintf("Helm equivalent: ichorUI.users.enabled=true, ichorUI.users.externalURL=%s", opts.UIURL))

	if opts.UIURL != defaultUIURL {
		p.Warn(uiReachNotice(opts.UIURL))
	}

	if !rolledOut {
		p.Warn(authRolloutNotice)
	}

	if password != "" {
		printGeneratedPassword(p, opts.AdminUser, password)
	}

	if ok {
		cmds := []string{"ichor get cluster " + opts.Cluster, "ichor get nodes", "ichor ui"}

		if opts.mergedContext != "" {
			p.Info(fmt.Sprintf("kubectl and ichor now use context %s", opts.mergedContext))
		} else {
			p.Info("kubectl and ichor need the new cluster's kubeconfig; `ichor init --merge-kubeconfig` merges it into yours")

			cmds = append([]string{"export KUBECONFIG=~/.ichor/clusters/" + opts.Cluster + "/" + kubeconfigFilename}, cmds...)
		}

		p.Info(fmt.Sprintf("An os:admin talosconfig is in ~/.ichor/clusters/%s/%s; `ichor move credentials %s` moves it and "+
			"the kubeconfig there into your own files", opts.Cluster, talosconfigFilename, opts.Cluster))

		p.Next(cmds...)
	}
}

// flagAllowUnauthenticated is the removed open mode. init and adopt still register it, hidden, so that
// using it is refused with what to do instead; an unknown flag would say nothing of the kind.
const flagAllowUnauthenticated = "allow-unauthenticated"

func bindRemovedOpenMode(flags *pflag.FlagSet) {
	flags.Bool(flagAllowUnauthenticated, false, "REMOVED: ichor-ui always has sign-in")
	_ = flags.MarkHidden(flagAllowUnauthenticated)
}

// refuseRemovedOpenMode refuses the flag whether it came from the command line or from an init file.
func refuseRemovedOpenMode(cmd *cobra.Command) error {
	if !cmd.Flags().Changed(flagAllowUnauthenticated) {
		return nil
	}

	return fmt.Errorf("%s: --allow-unauthenticated was removed: ichor-ui no longer runs without sign-in, so there is no way to leave it open. "+
		"Leave the flag out; sign-in is on by default (--ui-url sets the https URL of the issuer, %s if left out, and --admin-user names the first administrator)",
		cmd.Name(), defaultUIURL)
}

// who is the command the refusals name: init, unless adopt set the sign-in up.
func (o initOptions) who() string { return cmp.Or(o.cmd, "init") }

// ichorNS is the namespace of Ichor's controller for these options: init and adopt keep the default, an upgrade sets
// Namespace from --ichor-namespace.
func (o initOptions) ichorNS() string { return cmp.Or(o.Namespace, ichorControllerNamespace) }
