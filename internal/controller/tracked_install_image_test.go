package controller

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
)

// After a Talos upgrade a machine whose install image follows the cluster renders a new installer image that the
// running node never had. Every operation that refuses on a rendered-vs-running difference must ignore it; a pinned
// image keeps its refusal.
var _ = Describe("a tracked install image after a Talos upgrade", func() {
	setInstall := func(m *ichorv1alpha1.TalosMachine, image string) *ichorv1alpha1.TalosMachine {
		got := fetchMachine(m)
		got.Spec.Install = &ichorv1alpha1.TalosMachineInstall{Disk: ichorv1alpha1.TalosMachineDisk{DevPath: provDisk}, Image: image}
		Expect(k8sClient.Update(ctx, got)).To(Succeed())

		return fetchMachine(m)
	}

	bumpTalos := func(cluster *ichorv1alpha1.TalosCluster) {
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		cluster.Spec.TalosVersion = patchB
		Expect(k8sClient.Update(ctx, cluster)).To(Succeed())
	}

	k8sCase := func(suffix, pin string) error {
		cluster, w, fake := k8sWorkerFixture(testK8sTarget, suffix, true)
		w = setInstall(w, pin)
		fake.current = renderAt(cluster, w, testK8sOld)

		if pin == "" {
			bumpTalos(cluster)
		} else {
			w = setInstall(w, pin+"-other")
		}

		_, err := newKubernetesAdvancer(fake, &fakeKubernetesAdmin{}).Advance(ctx, cluster, w, opAtStage(ichorv1alpha1.KubernetesStageKubelets))

		return err
	}

	It("TestKubernetesUpgradeIgnoresTrackedInstallImage: does not pause on the installer image", func() {
		err := k8sCase("ti1", "")
		if err != nil {
			Expect(err.Error()).NotTo(ContainSubstring("installer.image"))
		}
	})

	It("TestKubernetesUpgradeKeepsPinnedInstallImageRefusal", func() {
		Expect(k8sCase("ti2", "registry.invalid/installer:v1.0.0")).To(MatchError(ContainSubstring("installer.image")))
	})

	rolloutCase := func(host, pin string) error {
		f, m := newRolloutNode(host, true)
		m = setInstall(m, pin)
		fake := &fakeTalosClient{current: f.before(m), bootID: testBootIDBefore}

		if pin == "" {
			bumpTalos(f.cluster)
		} else {
			m = setInstall(m, pin+"-other")
		}

		_, err := newRolloutAdvancer(fake).Advance(ctx, f.cluster, m, nil)

		return err
	}

	It("TestConfigRolloutIgnoresTrackedInstallImage: does not refuse on the installer image", func() {
		err := rolloutCase("node-ti-rollout1", "")
		if err != nil {
			Expect(err.Error()).NotTo(ContainSubstring("installer.image"))
		}
	})

	It("TestConfigRolloutKeepsPinnedInstallImageRefusal", func() {
		Expect(rolloutCase("node-ti-rollout2", "registry.invalid/installer:v1.0.0")).To(MatchError(ContainSubstring("installer.image")))
	})

})

// TestChangedPathsCallersDropTrackedInstallImage fails when a caller diffs a rendered configuration against a
// running one without dropping the tracked install image: every such site goes through pendingPaths.
func TestChangedPathsCallersDropTrackedInstallImage(t *testing.T) {
	call := regexp.MustCompile(`\b[cC]hangedPaths\(`)
	allowed := map[string]bool{"diff.go": true, "diff_registry.go": true}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || allowed[f] {
			continue
		}

		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		for i, line := range strings.Split(string(b), "\n") {
			if call.MatchString(line) && !strings.HasPrefix(strings.TrimSpace(line), "//") {
				t.Errorf("%s:%d calls changedPaths directly; use pendingPaths so the tracked install image is dropped", f, i+1)
			}
		}
	}

	cli, err := filepath.Glob("../cli/*.go")
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range cli {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}

		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}

		s := string(b)
		if n, d := strings.Count(s, "controller.ChangedPaths("), strings.Count(s, "controller.DropTrackedInstallImage("); n != d {
			t.Errorf("%s has %d controller.ChangedPaths calls and %d DropTrackedInstallImage calls", f, n, d)
		}
	}
}
