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
	"encoding/json"
	"reflect"
	"strings"

	"github.com/maeshinshin/ichor/pkg/ichorconfig"
)

// NodeRootFieldsVerb and NodeRootFieldsSubresource are the RBAC right that gates setting or changing a
// node-root field of TalosConfigPatch.spec.config (NodeRootFields): the verb update on
// talosconfigpatches/node-root-fields. Only ichor-admin holds it (ADR 0176, after ADR 0131).
const (
	NodeRootFieldsVerb        = "update"
	NodeRootFieldsSubresource = "node-root-fields"
)

// +kubebuilder:object:generate=false

// NodeRootField is a path in spec.config (JSON names, dot separated) whose value lets its writer run code
// on a node, read or write the node's host paths, or touch the cluster's PKI or its control-plane processes.
type NodeRootField struct {
	Path   string
	Reason string
}

// NodeRootFields is the list of fields only an admin may write. A whole subtree is gated at its root.
// Not gated, on purpose: install.disk, cni.name, sysfs/env/kernel, the other sysctl keys (see NodeRootSysctlKeys),
// logging and discovery (data leaves the node, nothing runs), the rest of network (nameservers is a residual risk, ADR 0176),
// disks, volumes, time, nodeLabels.
var NodeRootFields = []NodeRootField{
	{"machine.staticPods", "a full PodSpec per node: privileged, hostPID, hostPath /"},
	{"machine.containers", "runs a container with its own mounts and security context"},
	{"machine.extensionServices", "configures an installed extension service, with files and environment"},
	{"machine.files", "writes files on the host"},
	{"machine.etcFiles", "writes files under /etc on the host"},
	{"machine.udev", "udev rules can run programs"},
	{"machine.install.image", "chooses the installer image, so the OS that boots"},
	{"machine.install.extraKernelArgs", "kernel command line, e.g. init= or security modules off"},
	{"machine.install.extensions", "system extensions run as root on the node"},
	{"machine.network.extraHostEntries", "pins a name to an address: redirects the host of a plain-HTTP registry mirror"},
	{"machine.registries", "mirrors and registry TLS decide which image every node runs"},
	{"machine.trustedRoots", "adds trusted CA roots to the node"},
	{"machine.acceptedCAs", "a CA accepted for Talos API client certificates: mints os:admin"},
	{"machine.imageVerification", "weakens image signature verification"},
	{"machine.features.rbac", "turns the Talos API access control off"},
	{"machine.features.apidCheckExtKeyUsage", "relaxes the Talos API client certificate check"},
	{"machine.features.kubernetesTalosAPIAccess", "gives pods a Talos API role up to os:admin"},
	{"machine.kubelet.image", "chooses the kubelet image, which runs as root"},
	{"machine.kubelet.extraArgs", "any kubelet flag, e.g. a static pod path or a different authorisation"},
	{"machine.kubelet.extraMounts", "host paths mounted into the kubelet, and so into pods"},
	{"machine.kubelet.credentialProviderConfig", "runs a credential provider binary for image pulls"},
	{"machine.kubelet.config", "kubelet configuration: authentication, authorisation, static pod paths"},
	{"cluster.acceptedCAs", "a CA accepted for Kubernetes API client certificates: mints cluster-admin"},
	{"cluster.etcd", "etcd image, arguments and CA key pair"},
	{"cluster.network.cni.urls", "a CNI manifest URL is applied to the cluster with cluster-admin rights"},
	{"cluster.externalCloudProvider", "manifest URLs are applied to the cluster with cluster-admin rights"},
	{"cluster.inlineManifests", "arbitrary manifests applied to the cluster with cluster-admin rights"},
	{"cluster.extraManifests", "manifest URLs applied to the cluster with cluster-admin rights"},
	{"cluster.coreDNS.image", "an arbitrary image in the cluster DNS pods"},
	{"cluster.apiServer.image", "chooses the kube-apiserver image"},
	{"cluster.apiServer.extraArgs", "any kube-apiserver flag, e.g. --authorization-mode=AlwaysAllow"},
	{"cluster.apiServer.extraVolumes", "host paths mounted into the kube-apiserver"},
	{"cluster.apiServer.env", "environment of the kube-apiserver process"},
	{"cluster.apiServer.admissionControl", "turns admission plugins and Pod Security off"},
	{"cluster.apiServer.auditPolicy", "turns auditing off"},
	{"cluster.apiServer.authorizationConfig", "adds a webhook authorizer that decides who may do what"},
	{"cluster.controllerManager.image", "chooses the kube-controller-manager image"},
	{"cluster.controllerManager.extraArgs", "any kube-controller-manager flag"},
	{"cluster.controllerManager.extraVolumes", "host paths mounted into the kube-controller-manager"},
	{"cluster.controllerManager.env", "environment of the kube-controller-manager process"},
	{"cluster.scheduler.image", "chooses the kube-scheduler image"},
	{"cluster.scheduler.extraArgs", "any kube-scheduler flag"},
	{"cluster.scheduler.extraVolumes", "host paths mounted into the kube-scheduler"},
	{"cluster.scheduler.env", "environment of the kube-scheduler process"},
	{"cluster.scheduler.config", "scheduler configuration: extenders call out to a webhook"},
	{"cluster.proxy.image", "chooses the kube-proxy image, a privileged host-network pod"},
	{"cluster.proxy.extraArgs", "any kube-proxy flag"},
	{"cluster.proxy.config", "kube-proxy configuration"},
}

// NodeRootSysctlKeys are the keys of machine.sysctls that make the kernel run a binary as root: gated one by one, the map
// as a whole is not. A key is matched with its dots and slashes treated alike (net.ipv4.x and net/ipv4/x name one file).
// Sources: Documentation/admin-guide/sysctl/kernel.rst (core_pattern: a leading '|' pipes the dump to a user space
// helper; modprobe: the usermode helper run when the kernel requests a module; hotplug: path of the hotplug policy
// agent) and kernel/reboot.c (poweroff_cmd: the command the kernel runs to power off). fs.rst lists no such key.
var NodeRootSysctlKeys = []NodeRootField{
	{"kernel.core_pattern", "a '|' pipes core dumps to a program run as root"},
	{"kernel.modprobe", "the program the kernel runs as root to load a module"},
	{"kernel.hotplug", "the program the kernel runs as root on a uevent"},
	{"kernel.poweroff_cmd", "the command the kernel runs as root to power off"},
}

func sysctlKey(k string) string {
	return strings.Join(strings.FieldsFunc(k, func(r rune) bool { return r == '.' || r == '/' }), ".")
}

// NodeRootFieldsChanged returns the paths of NodeRootFields that updated sets and old does not hold
// with the same value. old is nil on create. A field that is removed, or left as it was, is not listed.
func NodeRootFieldsChanged(old, updated *ichorconfig.Config) []string {
	oldTree, newTree := configTree(old), configTree(updated)

	var out []string

	for _, f := range NodeRootFields {
		n := configField(newTree, f.Path)
		if n != nil && !reflect.DeepEqual(n, configField(oldTree, f.Path)) {
			out = append(out, f.Path)
		}
	}

	newSys, _ := configField(newTree, "machine.sysctls").(map[string]any)
	oldSys, _ := configField(oldTree, "machine.sysctls").(map[string]any)

	for _, f := range NodeRootSysctlKeys {
		for k, v := range newSys {
			unchanged := false

			for ok, ov := range oldSys {
				unchanged = unchanged || (sysctlKey(ok) == f.Path && ov == v)
			}

			if sysctlKey(k) == f.Path && !unchanged {
				out = append(out, "machine.sysctls["+k+"]")
			}
		}
	}

	return out
}

func configTree(c *ichorconfig.Config) map[string]any {
	var m map[string]any

	if c != nil {
		b, _ := json.Marshal(c) //nolint:errchkjson // plain data types
		_ = json.Unmarshal(b, &m)
	}

	return m
}

// configField returns the value at path, or nil when it is absent or empty.
func configField(tree map[string]any, path string) any {
	var cur any = tree

	for k := range strings.SplitSeq(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}

		cur = m[k]
	}

	switch v := cur.(type) {
	case map[string]any:
		if len(v) == 0 {
			return nil
		}
	case []any:
		if len(v) == 0 {
			return nil
		}
	case string:
		if v == "" {
			return nil
		}
	}

	return cur
}
