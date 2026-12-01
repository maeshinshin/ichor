---
sidebar_order: 21
---

# Testing

![make setup-test-e2e-kubevirt boots one Talos control plane VM and exports its talosconfig and inner kubeconfig; the -ha target boots three and exports the HA ones.](../../images/arch-testing.light.drawio.svg)

*What the KubeVirt setup targets boot and export.*

e2e runs against Talos nodes that the KubeVirt harness (`test/harness/kubevirt`) boots as VMs on a host cluster, from the first phase on. It takes the cluster from `KUBECONFIG` and `ICHOR_E2E_KUBE_CONTEXT`; the host needs KubeVirt, CDI and the namespace in `ICHOR_E2E_NAMESPACE`. No CI workflow runs it.

- **`make setup-test-e2e-kubevirt`** boots one control plane, configures and bootstraps it, and exports `ICHOR_E2E_TALOS_NODES`, `ICHOR_E2E_INNER_KUBECONFIG` and `ICHOR_E2E_TALOSCONFIG`. `make cleanup-test-e2e-kubevirt` removes it.
- **`make setup-test-e2e-kubevirt-ha`** boots three control planes for the cases that need real etcd membership and a kubelet drain, and exports `ICHOR_E2E_HA_TALOSCONFIG` and `ICHOR_E2E_HA_KUBECONFIG`. Clean up with `make cleanup-test-e2e-kubevirt-ha`.
- **Discovery** needs a node that is up but unconfigured; the harness waits for maintenance mode before it applies a configuration.
- **Scenarios** follow the features: bootstrap and join; patches with and without reboot; drift; removal and replacement; topology changes, including the even-count rejection; Cilium bootstrap, adoption and values edits; prune protection; storage preparation and evacuation; all three upgrade kinds with rollback; backup, restore and full-loss recovery; certificate rotation.
- **Each scenario** runs through both the CLI and the backend API.
- **Chaos cases** kill the controller or reboot a node mid-rollout and check that status-driven resumption works.
- **Sets.** The short e2e set (`make test-e2e`) is the only one wired to make. The hardware cases in `test/e2e/foreign/` run one at a time by hand, as that package's doc comment describes.
- **Repository gates** run with `make test`, among them `TestNoTrackedExecutables` (no tracked executable files), `legacycheck` (the word "legacy" for the `v1alpha1` document) and `diagramlabels`.
