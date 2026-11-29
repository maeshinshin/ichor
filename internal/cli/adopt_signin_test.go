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
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/pkg/ichorauth"
	"github.com/maeshinshin/ichor/pkg/render"
)

// signInManifest is the part of Ichor's install manifest sign-in edits: the ichor-ui and controller
// Deployments and the ichor-ui Service, named the way kustomize names them.
var signInManifest = fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: %[1]s
  namespace: %[3]s
  labels: {%[4]s: %[5]s}
spec:
  selector: {matchLabels: {app: ui}}
  template:
    metadata: {labels: {app: ui}}
    spec:
      containers:
      - {name: %[6]s, image: ui, args: ["--addr=:8080"]}
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: %[2]s
  namespace: %[3]s
  labels: {%[7]s: %[8]s}
spec:
  selector: {matchLabels: {app: controller}}
  template:
    metadata: {labels: {app: controller}}
    spec:
      containers:
      - {name: %[9]s, image: controller, args: ["--leader-elect"]}
---
apiVersion: v1
kind: Service
metadata:
  name: %[10]s
  namespace: %[3]s
  labels: {%[4]s: %[5]s}
spec:
  clusterIP: %[11]s
  ports: [{name: http, port: 8080}]
`, testPrefixedUIDeployment, testControllerDeployment, ichorControllerNamespace, uiComponentLabel, uiComponentValue, uiContainer,
	controllerLabel, controllerLabelValue, controllerContainer, testUIServiceName, testUIClusterIP)

// signInFlow is the no-CNI adopt of noCNIFlow with an Ichor install that carries ichor-ui, and
// sign-in left at its default.
func signInFlow(t *testing.T) *noCNIFlow {
	t.Helper()

	f := newNoCNIFlow(t)
	f.deps.Ichor = &adoptWriteIchor{Namespace: ichorControllerNamespace, Manifest: []byte(signInManifest)}

	return f
}

func (f *noCNIFlow) runSignIn() error {
	return runAdopt(context.Background(), f.env.cluster.Name, ichorControllerNamespace, f.deps)
}

func (f *noCNIFlow) uiArgs(t *testing.T) []string {
	t.Helper()

	var dep appsv1.Deployment

	key := types.NamespacedName{Namespace: ichorControllerNamespace, Name: testPrefixedUIDeployment}
	if err := f.env.k8s.Get(context.Background(), key, &dep); err != nil {
		t.Fatal(err)
	}

	return dep.Spec.Template.Spec.Containers[0].Args
}

func (f *noCNIFlow) cluster(t *testing.T) ichorv1alpha1.TalosCluster {
	t.Helper()

	var c ichorv1alpha1.TalosCluster
	if err := f.env.k8s.Get(context.Background(), client.ObjectKey{Namespace: ichorControllerNamespace, Name: f.env.cluster.Name}, &c); err != nil {
		t.Fatal(err)
	}

	return c
}

// TestAdoptSignIn_LeavesIchorUIRequiringSignInWithAnAdmin: an adopt that completes, with no sign-in
// flag, leaves ichor-ui requiring sign-in with an administrator, the issuer set on the TalosCluster,
// and all of it after the holds were released.
func TestAdoptSignIn_LeavesIchorUIRequiringSignInWithAnAdmin(t *testing.T) {
	f := signInFlow(t)

	if err := f.runSignIn(); err != nil {
		t.Fatalf("runAdopt: %v\n%s", err, f.env.stderr.String())
	}

	var u ichorv1alpha1.IchorUser
	if err := f.env.k8s.Get(context.Background(), client.ObjectKey{Namespace: ichorControllerNamespace, Name: defaultAdminUser}, &u); err != nil {
		t.Fatalf("no administrator was created: %v", err)
	}

	args := f.uiArgs(t)
	if !slices.Contains(args, "--users-enabled=true") || !slices.Contains(args, "--external-url="+defaultUIURL) ||
		slices.Contains(args, "--allow-unauthenticated=true") {
		t.Errorf("ichor-ui args = %v, want sign-in on at %s and no open flag", args, defaultUIURL)
	}

	if a := f.cluster(t).Spec.Authentication; a == nil || a.Ichor == nil || !a.Ichor.Enabled || a.Ichor.URL != defaultUIURL {
		t.Errorf("spec.authentication = %+v, want the issuer %s", a, defaultUIURL)
	}

	// The zero-drift release first, then the administrator, then the authenticator.
	ev := f.events()
	release := slices.IndexFunc(ev, func(e string) bool { return strings.HasPrefix(e, "patch uuid-") })
	admin := slices.Index(ev, "create "+defaultAdminUser)
	authn := slices.Index(ev, "patch "+f.env.cluster.Name)

	if release < 0 || admin < release || authn < admin {
		t.Errorf("want release (%d) < administrator (%d) < authenticator (%d); events: %v", release, admin, authn, ev)
	}
}

// TestAdoptSignIn_ConsentNamesTheAPIServerRestartBeforeAnythingIsWritten: the prompt says what the
// authenticator costs, and declining it leaves the cluster exactly as it was.
func TestAdoptSignIn_ConsentNamesTheAPIServerRestartBeforeAnythingIsWritten(t *testing.T) {
	f := signInFlow(t)
	f.deps.AssumeYes = false
	f.deps.Stdin = strings.NewReader("n\n")

	err := f.runSignIn()
	if err == nil || !strings.Contains(err.Error(), "aborted") {
		t.Fatalf("runAdopt = %v, want the abort", err)
	}

	// The plan already says it; the question that is answered must say it too.
	var prompt string

	for l := range strings.SplitSeq(f.env.stderr.String(), "\n") {
		if strings.Contains(l, "[y/N]") {
			prompt = l
		}
	}

	for _, want := range []string{"set Ichor's sign-in up", "APIServerRestartRequired", "kube-apiserver restarts on each control plane", "ichor rollout config"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, prompt)
		}
	}

	if ev := f.events(); len(ev) != 0 || len(f.calls()) != 0 {
		t.Errorf("something was written before consent: %v", ev)
	}
}

// TestAdoptSignIn_TheGeneratedPasswordIsShownOnce: in the plain output and in the steps a person
// reads, the password appears once, and it is the last thing adopt prints before its next steps.
func TestAdoptSignIn_TheGeneratedPasswordIsShownOnce(t *testing.T) {
	for name, output := range map[string]string{"plain": outputYAML, "steps": outputHuman} {
		t.Run(name, func(t *testing.T) {
			f := signInFlow(t)
			f.deps.Output = output

			if err := f.runSignIn(); err != nil {
				t.Fatalf("runAdopt: %v\n%s", err, f.env.stderr.String())
			}

			out := f.env.stderr.String()
			pw := generatedAdminPassword(t, out)

			if pw == "" || strings.Count(out, pw) != 1 {
				t.Fatalf("the password %q must appear exactly once:\n%s", pw, out)
			}

			if _, after, _ := strings.Cut(out, pw); strings.Contains(after, caRotationAdvice) || strings.Contains(after, authRolloutNotice) {
				t.Errorf("the password is buried above other output:\n%s", out)
			}
		})
	}
}

// TestAdoptSignIn_FlagsAreCheckedBeforeAnythingIsWritten: a bad issuer URL, or --ui-url with the
// open flag, stops the plan with nothing written.
func TestAdoptSignIn_FlagsAreCheckedBeforeAnythingIsWritten(t *testing.T) {
	for name, mutate := range map[string]func(*adoptDeps){
		"http url":            func(d *adoptDeps) { d.UIURL = strings.Replace(testUIURL, "https", "http", 1) },
		"bad admin user name": func(d *adoptDeps) { d.AdminUser = "Root User" },
	} {
		t.Run(name, func(t *testing.T) {
			f := signInFlow(t)
			mutate(&f.deps)

			err := f.runSignIn()
			if err == nil {
				t.Fatalf("runAdopt = %v, want a refusal", err)
			}

			if ev := f.events(); len(ev) != 0 {
				t.Errorf("something was written: %v", ev)
			}
		})
	}
}

// TestAdoptSignIn_RerunFinishesWhatStoppedAtTheAuthenticator: when the authenticator could not be
// set, the administrator exists and ichor-ui is at sign-in; running adopt again sets the authenticator
// and creates no second administrator.
func TestAdoptSignIn_RerunFinishesWhatStoppedAtTheAuthenticator(t *testing.T) {
	f := signInFlow(t)
	real := f.deps.K8s
	failing := true

	wc, ok := f.env.k8s.(client.WithWatch)
	if !ok {
		t.Fatal("the fake client does not watch")
	}

	f.deps.K8s = interceptor.NewClient(wc, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, o ...client.PatchOption) error {
			if _, isCluster := obj.(*ichorv1alpha1.TalosCluster); isCluster && failing {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "talosclusters"}, obj.GetName(), nil)
			}

			return c.Patch(ctx, obj, p, o...)
		},
	})

	if err := f.runSignIn(); err == nil {
		t.Fatal("the first run succeeded although the authenticator could not be set")
	}

	if pw := generatedAdminPassword(t, f.env.stderr.String()); pw == "" {
		t.Fatal("the password was not shown although the administrator exists")
	}

	failing = false
	f.deps.K8s = real
	f.env.stderr.Reset()

	if err := f.runSignIn(); err != nil {
		t.Fatalf("second run: %v\n%s", err, f.env.stderr.String())
	}

	if strings.Contains(f.env.stderr.String(), "must change it at the first sign-in") {
		t.Errorf("the second run created another administrator:\n%s", f.env.stderr.String())
	}

	if a := f.cluster(t).Spec.Authentication; a == nil || a.Ichor == nil || !a.Ichor.Enabled {
		t.Errorf("spec.authentication = %+v after the rerun, want the issuer", a)
	}
}

// TestBuildAdoptPlan_AcceptsTheIssuerTheClusterItselfRenders: once adopt has turned sign-in on, the
// nodes carry Ichor's jwt entry; adopting them again (or adding a node back) is not a foreign
// authenticator.
func TestBuildAdoptPlan_AcceptsTheIssuerTheClusterItselfRenders(t *testing.T) {
	bundle := newTestBundle(t)
	cluster := newTestCluster()
	cluster.Spec.Authentication = &ichorv1alpha1.TalosClusterAuthentication{Ichor: &ichorv1alpha1.TalosClusterIchorIssuer{Enabled: true, URL: defaultUIURL}}

	machine := newTestMachine(cluster.Name)
	machine.Spec.Role = roleControlPlane

	certFile, _, _ := writeTestKeyPair(t)

	caPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}

	sys := &render.SystemInputs{OIDCTrust: &render.OIDCTrust{
		DiscoveryURL: testDiscoveryURL, CAPEM: string(caPEM),
	}}

	currentCfg, _, err := render.Render(cluster, machine, bundle, nil, sys)
	if err != nil {
		t.Fatalf("rendering the live configuration: %v", err)
	}

	if _, err := buildAdoptPlan(cluster, machine, bundle, nil, currentCfg, sys, ownership{}); err != nil {
		t.Fatalf("buildAdoptPlan refused the issuer the cluster itself renders: %v", err)
	}
}

// seedOIDCTrust publishes the ConfigMap the controller makes once Ichor's issuer is set up, which a render with
// spec.authentication.ichor needs. The stand-in controller of these tests does not make it.
func seedOIDCTrust(t *testing.T, k client.Client) {
	t.Helper()

	cert, _, _ := writeTestKeyPair(t)

	ca, err := os.ReadFile(cert)
	if err != nil {
		t.Fatal(err)
	}

	cm := &corev1.ConfigMap{
		Name: render.OIDCTrustConfigMap, Namespace: ichorControllerNamespace,
		Data: map[string]string{render.OIDCTrustKeyDiscoveryURL: "https://ichor-ui.ichor-system.svc:8444/.well-known/openid-configuration", render.OIDCTrustKeyCA: string(ca)},
	}
	if err := k.Create(context.Background(), cm); err != nil {
		t.Fatal(err)
	}
}

// TestAdoptSignIn_IchorUIIsCreatedWithSignInOn: the ichor-ui Deployment adopt installs has sign-in on when it
// is created, not after the last step, so the pod never runs without one (and never crash-loops on it).
func TestAdoptSignIn_IchorUIIsCreatedWithSignInOn(t *testing.T) {
	f := signInFlow(t)

	var atCreate []string

	f.deps.K8s = interceptor.NewClient(f.env.k8s.(client.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, o ...client.CreateOption) error {
			// The install manifest is created as unstructured objects.
			if u, ok := obj.(*unstructured.Unstructured); ok && u.GetKind() == kindDeployment && u.GetName() == testPrefixedUIDeployment {
				cs, _, _ := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
				args, _, _ := unstructured.NestedStringSlice(cs[0].(map[string]any), "args")
				atCreate = args
			}

			return c.Create(ctx, obj, o...)
		},
	})

	if err := f.runSignIn(); err != nil {
		t.Fatalf("runAdopt: %v\n%s", err, f.env.stderr.String())
	}

	if !slices.Contains(atCreate, "--users-enabled=true") || !slices.Contains(atCreate, "--external-url="+defaultUIURL) {
		t.Errorf("ichor-ui was created with args %v, want sign-in on at %s", atCreate, defaultUIURL)
	}

	if strings.Contains(f.env.stderr.String(), "switch ichor-ui") {
		t.Errorf("adopt says it switches an ichor-ui it installed with sign-in:\n%s", f.env.stderr.String())
	}
}

// TestAdoptSignIn_RerunAfterAStopBeforeTheAdministratorCreatesIt: the first run installs ichor-ui with sign-in on and
// stops at the release of the holds; the re-run finds users on and still creates the administrator.
func TestAdoptSignIn_RerunAfterAStopBeforeTheAdministratorCreatesIt(t *testing.T) {
	f := signInFlow(t)
	dial := f.deps.DialTalos
	failing := true

	f.deps.DialTalos = func(ctx context.Context, endpoint string) (talosConfigReader, error) {
		var ms ichorv1alpha1.TalosMachineList

		if err := f.env.k8s.List(ctx, &ms); err == nil && failing {
			for _, m := range ms.Items {
				if m.Annotations[ichorv1alpha1.TalosMachineHoldApplyAnnotation] == annotationTrue {
					return nil, errors.New("the node does not answer")
				}
			}
		}

		return dial(ctx, endpoint)
	}

	if err := f.runSignIn(); err == nil {
		t.Fatal("the first run did not stop at the release of the holds")
	}

	var u ichorv1alpha1.IchorUser

	key := types.NamespacedName{Namespace: ichorControllerNamespace, Name: defaultAdminUser}
	if err := f.env.k8s.Get(context.Background(), key, &u); err == nil {
		t.Fatal("the administrator exists before the holds are released")
	}

	failing = false

	if err := f.runSignIn(); err != nil {
		t.Fatalf("second run: %v\n%s", err, f.env.stderr.String())
	}

	if err := f.env.k8s.Get(context.Background(), key, &u); err != nil {
		t.Fatalf("no administrator after the re-run: %v", err)
	}

	var sec corev1.Secret
	if err := f.env.k8s.Get(context.Background(), types.NamespacedName{Namespace: ichorControllerNamespace, Name: ichorauth.CredentialsSecretName}, &sec); err != nil || len(sec.Data[defaultAdminUser]) == 0 {
		t.Fatalf("no credentials for the administrator after the re-run: %v", err)
	}
}

// TestAdoptSignIn_RerunOnAHealthyInstallWithAnotherAdminChangesNothing: adopt again on an install whose
// administrator is not called admin makes no admin, keeps ichor-ui as it is, and leaves a disabled issuer disabled.
func TestAdoptSignIn_RerunOnAHealthyInstallWithAnotherAdminChangesNothing(t *testing.T) {
	setVersion(t, testReleasedVersion)
	f := signInFlow(t)
	ctx := context.Background()

	if err := f.runSignIn(); err != nil {
		t.Fatalf("first run: %v\n%s", err, f.env.stderr.String())
	}

	if err := f.env.k8s.Delete(ctx, &ichorv1alpha1.IchorUser{Namespace: ichorControllerNamespace, Name: defaultAdminUser}); err != nil {
		t.Fatal(err)
	}

	for _, o := range aliceAdmin() {
		if sec, ok := o.(*corev1.Secret); ok {
			if err := f.env.k8s.Delete(ctx, &corev1.Secret{Namespace: sec.Namespace, Name: sec.Name}); err != nil {
				t.Fatal(err)
			}
		}

		if err := f.env.k8s.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}

	c := f.cluster(t)
	c.Spec.Authentication.Ichor.Enabled = false

	if err := f.env.k8s.Update(ctx, &c); err != nil {
		t.Fatal(err)
	}

	before := slices.Clone(f.uiArgs(t))

	f.env.stderr.Reset()

	if err := f.runSignIn(); err != nil {
		t.Fatalf("second run: %v\n%s", err, f.env.stderr.String())
	}

	if strings.Contains(f.env.stderr.String(), "must change it at the first sign-in") {
		t.Errorf("a second administrator was made:\n%s", f.env.stderr.String())
	}

	if err := f.env.k8s.Get(ctx, types.NamespacedName{Namespace: ichorControllerNamespace, Name: defaultAdminUser}, &ichorv1alpha1.IchorUser{}); err == nil {
		t.Error("the default admin came back")
	}

	if !slices.Equal(f.uiArgs(t), before) {
		t.Errorf("ichor-ui args changed: %v -> %v", before, f.uiArgs(t))
	}

	if a := f.cluster(t).Spec.Authentication; a == nil || a.Ichor == nil || a.Ichor.Enabled {
		t.Errorf("spec.authentication = %+v, want the issuer left disabled", a)
	}
}

// TestAdoptSignIn_LeftoverIchorInstallationIsNamed: an IchorInstallation of a removed install, with no
// controller Deployment, is reported as that and not as a missing ichor-ui Deployment.
func TestAdoptSignIn_LeftoverIchorInstallationIsNamed(t *testing.T) {
	f := signInFlow(t)

	inst := &ichorv1alpha1.IchorInstallation{}
	inst.Name = ichorv1alpha1.IchorInstallationName
	if err := f.env.k8s.Create(context.Background(), inst); err != nil {
		t.Fatal(err)
	}

	err := f.runSignIn()
	if err == nil || !strings.Contains(err.Error(), "left over from a removed install") ||
		!strings.Contains(err.Error(), "kubectl delete ichorinstallation "+ichorv1alpha1.IchorInstallationName) {
		t.Fatalf("runAdopt error = %v, want the leftover IchorInstallation named with how to remove it", err)
	}
}

// TestAdoptSignIn_UnlistedDeploymentsAreNotLeftOver: an operator who may not list Deployments is told
// that, never that the IchorInstallation is left over (deleting it would bypass the version guard).
func TestAdoptSignIn_UnlistedDeploymentsAreNotLeftOver(t *testing.T) {
	f := signInFlow(t)

	inst := &ichorv1alpha1.IchorInstallation{}
	inst.Name = ichorv1alpha1.IchorInstallationName
	if err := f.env.k8s.Create(context.Background(), inst); err != nil {
		t.Fatal(err)
	}

	wc, _ := f.env.k8s.(client.WithWatch)
	f.deps.K8s = forbidDeploymentList(wc)

	err := f.runSignIn()
	if err == nil || strings.Contains(err.Error(), "left over") || !strings.Contains(err.Error(), "list deployments") {
		t.Fatalf("runAdopt error = %v, want a refusal naming the missing list deployments permission, not \"left over\"", err)
	}
}

// TestAdoptSignIn_SignInUnfinishedWhenTheAdminHasNoPassword: after a full sign-in, deleting the admin's
// entry from the credentials Secret makes the sign-in unfinished again.
func TestAdoptSignIn_SignInUnfinishedWhenTheAdminHasNoPassword(t *testing.T) {
	f := signInFlow(t)
	ctx := context.Background()

	if err := f.runSignIn(); err != nil {
		t.Fatalf("first run: %v\n%s", err, f.env.stderr.String())
	}

	if done, err := signInUnfinished(ctx, f.env.k8s, ichorControllerNamespace); err != nil || done {
		t.Fatalf("signInUnfinished after a full run = %v, %v, want false", done, err)
	}

	sec := &corev1.Secret{Namespace: ichorControllerNamespace, Name: ichorauth.CredentialsSecretName}
	if err := f.env.k8s.Patch(ctx, sec, client.RawPatch(types.MergePatchType, []byte(`{"data":{"`+defaultAdminUser+`":null}}`))); err != nil {
		t.Fatal(err)
	}

	if done, err := signInUnfinished(ctx, f.env.k8s, ichorControllerNamespace); err != nil || !done {
		t.Fatalf("signInUnfinished with the entry deleted = %v, %v, want true", done, err)
	}
}

// TestAdoptSignIn_RerunFinishesAnAdminWhoseCredentialPatchFailed: the first run creates the admin and its
// credential patch fails; the re-run, on an install that has an IchorInstallation, stores the password.
func TestAdoptSignIn_RerunFinishesAnAdminWhoseCredentialPatchFailed(t *testing.T) {
	f := signInFlow(t)
	ctx := context.Background()
	real := f.deps.K8s
	failing := true

	f.deps.K8s = interceptor.NewClient(f.env.k8s.(client.WithWatch), interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, p client.Patch, o ...client.PatchOption) error {
			if _, isSecret := obj.(*corev1.Secret); isSecret && failing {
				return apierrors.NewForbidden(schema.GroupResource{}, obj.GetName(), nil)
			}

			return c.Patch(ctx, obj, p, o...)
		},
	})

	if err := f.runSignIn(); err == nil {
		t.Fatal("the first run succeeded although the credential could not be stored")
	}

	// The install the first run made is what a re-run finds: an IchorInstallation next to the controller.
	inst := &ichorv1alpha1.IchorInstallation{}
	inst.Name = ichorv1alpha1.IchorInstallationName

	if err := f.env.k8s.Create(ctx, inst); err != nil {
		t.Fatal(err)
	}

	failing = false
	f.deps.K8s = real
	f.env.stderr.Reset()

	if err := f.runSignIn(); err != nil {
		t.Fatalf("second run: %v\n%s", err, f.env.stderr.String())
	}

	var sec corev1.Secret
	if err := f.env.k8s.Get(ctx, types.NamespacedName{Namespace: ichorControllerNamespace, Name: ichorauth.CredentialsSecretName}, &sec); err != nil || len(sec.Data[defaultAdminUser]) == 0 {
		t.Fatalf("no credential for the administrator after the re-run: %v", err)
	}
}
