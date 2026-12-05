# 0176. Writing node-root fields of a TalosConfigPatch needs an admin-only verb

Status: Accepted, amended · Date: 2026-12-01 · Design section: Trust, Webhooks, Machine configuration · Builds on: 0094, 0131

Decided: A user with only the built-in `ichor-operator` role could create or edit a `TalosConfigPatch` and so write any field of `spec.config`, among them `machine.staticPods.<name>.pod.spec` (a full PodSpec: privileged, `hostPID`, `hostNetwork`, a hostPath of `/`), `cluster.inlineManifests` (arbitrary manifests applied with cluster-admin rights) and `cluster.apiServer.extraArgs`. The controller renders a patch onto every node it selects, so that is root on the nodes, the Talos and Kubernetes PKI, and the Secrets in `ichor-system` (a self-managed `ichor init` cluster hosts it): operator was admin-equivalent. This ADR makes writing those fields a right of its own, the verb `update` on `talosconfigpatches/node-root-fields`, held by `ichor-admin` only and checked by the override admission webhook as the requesting user, so the UI, the CLI and `kubectl` obey it alike. An operator keeps every other patch field.

## Context

ADR 0131 closed the same hole for `spec.cni.cilium.values`: a layer whose content is code cannot be judged, so the right to write it is an administrative one, asked with a SubjectAccessReview on a subresource. The patch layer is wider than the values, and the typed `spec.config` (no raw YAML, `CLAUDE.md`) makes the fields enumerable, so this ADR gates the fields that matter instead of the whole kind: patching hostnames, sysctls, networks, volumes and the like stays an operator's routine work.

## Decision

### 1. The fields

A field is node-root if setting it lets the writer run code, read or write host paths, or touch the cluster's PKI or control-plane processes, on a node. The list is `ichorv1alpha1.NodeRootFields` (`api/v1alpha1/talosconfigpatch_node_root.go`); a whole subtree is gated at its root, and a unit test walks the generated `pkg/ichorconfig` types so a rename cannot leave the gate guarding nothing.

| Path in `spec.config` | Why |
|---|---|
| `machine.staticPods` | a full PodSpec per node: privileged, hostPID, hostPath / |
| `machine.containers` | runs a container with its own mounts and security context |
| `machine.extensionServices` | configures an installed extension service, with files and environment |
| `machine.files` | writes files on the host |
| `machine.etcFiles` | writes files under /etc on the host |
| `machine.udev` | udev rules can run programs |
| `machine.install.image` | chooses the installer image, so the OS that boots |
| `machine.install.extraKernelArgs` | kernel command line, e.g. init= or security modules off |
| `machine.install.extensions` | system extensions run as root on the node |
| `machine.network.extraHostEntries` | pins a name to an address: redirects the host of a plain-HTTP registry mirror |
| `machine.registries` | mirrors and registry TLS decide which image every node runs |
| `machine.trustedRoots` | adds trusted CA roots to the node |
| `machine.acceptedCAs` | a CA accepted for Talos API client certificates: mints os:admin |
| `machine.imageVerification` | weakens image signature verification |
| `machine.features.rbac` | turns the Talos API access control off |
| `machine.features.apidCheckExtKeyUsage` | relaxes the Talos API client certificate check |
| `machine.features.kubernetesTalosAPIAccess` | gives pods a Talos API role up to os:admin |
| `machine.kubelet.image` | chooses the kubelet image, which runs as root |
| `machine.kubelet.extraArgs` | any kubelet flag, e.g. a static pod path or a different authorisation |
| `machine.kubelet.extraMounts` | host paths mounted into the kubelet, and so into pods |
| `machine.kubelet.credentialProviderConfig` | runs a credential provider binary for image pulls |
| `machine.kubelet.config` | kubelet configuration: authentication, authorisation, static pod paths |
| `cluster.acceptedCAs` | a CA accepted for Kubernetes API client certificates: mints cluster-admin |
| `cluster.etcd` | etcd image, arguments and CA key pair |
| `cluster.network.cni.urls` | a CNI manifest URL is applied to the cluster with cluster-admin rights |
| `cluster.externalCloudProvider` | manifest URLs are applied to the cluster with cluster-admin rights |
| `cluster.inlineManifests` | arbitrary manifests applied to the cluster with cluster-admin rights |
| `cluster.extraManifests` | manifest URLs applied to the cluster with cluster-admin rights |
| `cluster.coreDNS.image` | an arbitrary image in the cluster DNS pods |
| `cluster.apiServer.image` | chooses the kube-apiserver image |
| `cluster.apiServer.extraArgs` | any kube-apiserver flag, e.g. --authorization-mode=AlwaysAllow |
| `cluster.apiServer.extraVolumes` | host paths mounted into the kube-apiserver |
| `cluster.apiServer.env` | environment of the kube-apiserver process |
| `cluster.apiServer.admissionControl` | turns admission plugins and Pod Security off |
| `cluster.apiServer.auditPolicy` | turns auditing off |
| `cluster.apiServer.authorizationConfig` | adds a webhook authorizer that decides who may do what |
| `cluster.controllerManager.image` | chooses the kube-controller-manager image |
| `cluster.controllerManager.extraArgs` | any kube-controller-manager flag |
| `cluster.controllerManager.extraVolumes` | host paths mounted into the kube-controller-manager |
| `cluster.controllerManager.env` | environment of the kube-controller-manager process |
| `cluster.scheduler.image` | chooses the kube-scheduler image |
| `cluster.scheduler.extraArgs` | any kube-scheduler flag |
| `cluster.scheduler.extraVolumes` | host paths mounted into the kube-scheduler |
| `cluster.scheduler.env` | environment of the kube-scheduler process |
| `cluster.scheduler.config` | scheduler configuration: extenders call out to a webhook |
| `cluster.proxy.image` | chooses the kube-proxy image, a privileged host-network pod |
| `cluster.proxy.extraArgs` | any kube-proxy flag |
| `cluster.proxy.config` | kube-proxy configuration |

Not gated, on purpose:

- `machine.install.disk`, `diskSelector`, `wipe`, `bootloader`: they choose where, not what runs.
- `machine.sysfs`, `env`, `kernel`, and every `machine.sysctls` key except the four listed in the 2026-12-01 amendment below.
- `machine.logging`, `cluster.discovery`: data leaves the node, nothing runs.
- `machine.network`, `disks`, `volumes`, `time`, `nodeLabels`, `seccompProfiles`, `certSANs`: ordinary node settings.
- `cluster.network.cni.name`, `cluster.proxy.disabled|mode`, `cluster.controllerManager.enabled`, `cluster.coreDNS.enabled`: switches Ichor's own CNI and kube-proxy rules already govern.
- `machine.registries` is gated even though only mirrors are common: a mirror endpoint decides which image every node pulls, which is code on the node, and the registry TLS block can switch verification off.

### 2. The check

`OverrideHandler.handlePatch` (`internal/webhook/v1alpha1/override_webhook.go`, webhook `vnoderoot`, create and update on `talosconfigpatches`) refuses a write when a gated path is set to a value the stored patch does not hold, unless the requester holds the verb on the patch (SubjectAccessReview for `req.UserInfo`). On create, any gated path that is set counts. A write that leaves the gated paths as stored, removes them, or deletes the patch asks nothing, so an operator can edit and delete a patch an admin wrote. A stored patch still in the deprecated `spec.documents` is compared through the same conversion the migration uses, so migrating it asks nothing. The finalizer rule of the override webhook for patches is unchanged. The controller and the namespace and garbage collectors stay exempt; the controller never creates patches.

### 3. Who holds it

`ichor-admin` only: `config/rbac/ichor_admin_role.yaml` and `dist/chart/templates/rbac/ichor-user-roles.yaml` (`dist/chart/user_roles_test.go` compares them and checks that viewer and operator lack it). `ichor init`, `ichor adopt` and the patches they write run as the admin who started them; the installer's migration of `spec.documents` writes what is already stored. To delegate the right, bind a ClusterRole with the verb.

### 4. UI and CLI

The refusal comes from the webhook as a Forbidden error that names the paths and the verb; the UI patch editor shows it in its save error and the CLI prints it. Neither needed a change.

## Alternatives rejected

- **Gate the whole `talosconfigpatches` kind to admin.** Routine node settings would need an admin for no gain.
- **An allow-list of operator-writable fields.** Every new Talos field would be unwritable until someone adds it, and a miss would be an outage rather than an exposure; the gated list is guarded by the type-walk test instead.
- **A deny list in the TalosConfigPatch validator.** It cannot see who the requester is.

## Consequences

- An operator can no longer write static pods, inline manifests, extra manifests, control-plane arguments and the other fields above, by any route. A custom role that edits patches and used them needs the new verb too.
- A patch an admin wrote stays editable and deletable by an operator in every other field.

## Risks

- A field Talos adds later that runs code is not in the list until someone adds it; the table is the one place to extend.
- The sysctl exception above is a judgment, not a proof.

## Amendment 2026-12-01: retargeting, relabelling, helper sysctls

Three gaps in the gate above, closed with the same verb.

### Retargeting

`handlePatch` compared only `spec.config`, but `clusterRef`, `layer`, `target` and `priority` are mutable and an operator may update the patch. An update that changes any of them now needs the verb when the stored patch already holds a gated field (`NodeRootFieldsChanged(nil, stored)` is non-empty); the refusal names the verb and says the patch carries node-root fields. A patch with no gated field is retargeted freely.

### Relabelling

`render.selectorMatches` (`pkg/render/render.go`) matches a `labelSelector` against `TalosMachine.spec.nodeLabels` only, not against `metadata.labels`, and the TalosMachine webhook did not judge `nodeLabels`, while `ichor-operator` holds `update` on `talosmachines`. So an operator could bring a machine under an admin's selector-layer patch. `TalosMachineCustomValidator.checkRelabel` now requires the verb (a SubjectAccessReview on `talosconfigpatches/node-root-fields`) when an update to `spec.nodeLabels` makes the machine newly match a selector-layer patch of its cluster's namespace that holds gated fields, and names the patch. Role-layer and machine-layer patches are not reachable by a label.

### Helper sysctls and host entries

- `machine.sysctls` stays ungated as a map, but these keys are gated one by one (`NodeRootSysctlKeys`; a dot and a slash in a key name one file): `kernel.core_pattern` (a leading `|` pipes dumps to a program), `kernel.modprobe`, `kernel.hotplug` (all three in `Documentation/admin-guide/sysctl/kernel.rst`) and `kernel.poweroff_cmd` (`kernel/reboot.c`). Talos `SysctlConfig.Validate` only rejects an empty key, and the config overrides defaults, so these reach the kernel. `fs.rst` lists no key that names a helper.
- `machine.network.extraHostEntries` is gated: it can redirect the host of a plain-HTTP registry mirror, which is why registries are gated.

Residual risk: `machine.network.nameservers` is not gated; a patch can point the node at a resolver it controls, which affects a plain-HTTP registry only (a TLS registry is not affected).

## Amendment 2026-12-01: TalosCluster registries

`TalosCluster.spec.registries` renders the same mirrors onto every node (`pkg/render/registry.go`), and `ichor-operator` holds `update` on `talosclusters`. Only an entry with an `authSecretRef` was judged (`clusterSecretRefChanges`, `talosclusters/secret-references`), so an operator could add an anonymous mirror, or repoint one, and so choose every node's images. `TalosClusterRegistry` has no TLS field, so there is no `insecureSkipVerify` to set; an `http://` endpoint is the equivalent and is covered the same way.

Adding or changing an entry now needs `update` on `talosclusters/registries` (`RegistriesVerb`, `RegistriesSubresource`), held by `ichor-admin` only and asked for by `handleCluster`, on create too. An entry that is not held unchanged by the stored cluster counts as changed; removing an entry, or leaving them all as they were, needs nothing. The controller is exempt as for the other gates, and the impersonated ServiceAccounts never alter registries. `ichor adopt` writes the mirrors it finds on the nodes into a new TalosCluster, so it checks the verb up front (`checkRegistriesRight`) and writes nothing without it; `ichor init` runs as cluster-admin.


## Amendment 2026-12-02: TalosCluster image source

`spec.imageFactoryURL` and `spec.schematic.id` choose the installer image of every node (`ClusterInstallerImage`: `host/name/schematic:version`), and a schematic carries extensions and kernel arguments. `ichor-operator` holds `update` on `talosclusters` and a `talos` TalosOperation needs no start verb, so an operator could point the factory at their own host, start a Talos upgrade, and have every node boot an OS from it: the same reach as `machine.install.image`, `extensions` and `extraKernelArgs` in a patch.

Setting or changing either field to a value other than the default now needs `update` on `talosclusters/image-source` (`ImageSourceVerb`, `ImageSourceSubresource`), held by `ichor-admin` only and asked for by `handleCluster`, on create too. Unsetting a field, or setting it to the stock factory or the stock schematic, needs nothing. The controller is exempt as for the other gates, and so is `ichor-storage-extensions` (ADR 0173), whose one write the TalosCluster webhook already limits to `spec.schematic.id` from unset or stock. `ichor-auto-patch` writes the two version fields only. Neither `ichor init` nor `ichor adopt` writes either field, so they need no up-front check.

## Amendment 2026-12-02: a machine's install image

`TalosMachine.spec.install.image` is the per-machine form of `machine.install.image`, and `ichor-operator` holds `update` and `approve` on `talosmachines`. An operator could name `evil.example/installer:v1.14.0` on a pending machine and approve it, or on a machine that is wiped and re-provisions, and the node then installed that OS with the cluster's configuration (`pkg/render/networkinstall.go`).

Setting or changing `spec.install.image` to a value other than the cluster's default installer now needs `update` on `talosconfigpatches/node-root-fields`. The default is `secureboot.ClusterInstallerImage(cluster, secureBoot)` for the machine's cluster, read by `TalosMachineCustomValidator.checkInstallImage`; both the stock and the SecureBoot variant count, since each is the cluster's own installer. An empty image, the default and an unchanged image need no verb. A cluster that cannot be read refuses; a missing cluster has no default, so any image needs the verb. The controller is exempt as for the other gates. The refusal names the field and the verb.

`ichor approve node --install-image` and `ichor set install-disk --install-image` reach the same check in ichor-ui's API, which asks the caller's rights first and writes nothing without them; the UI shows the refusal in the approve dialog's error alert.

## Amendment 2026-12-02: documents that cannot be converted

A stored `spec.documents` patch whose documents Ichor cannot convert to `spec.config` renders as stored, so it counts as holding node-root fields: retargeting it, or relabelling a machine into it, needs the verb. An administrator must retarget it or migrate it by hand.

## Amendment 2026-12-06: default-shaped images need no verb

The check of the 2026-12-02 amendment above now asks `secureboot.TracksCluster` instead of comparing with the two `ClusterInstallerImage` strings: an image in the cluster's Image Factory host and installer path (stock or SecureBoot) with the cluster's schematic or the stock one, at any version tag, needs no verb, since it follows the cluster (ADR 0076). Another host, another schematic or a digest still needs `update` on `talosconfigpatches/node-root-fields`. The webhook, ichor-ui's API (`withInstallerImage`) and `ichor adopt` (`checkInstallImageRight`) share the helper.
