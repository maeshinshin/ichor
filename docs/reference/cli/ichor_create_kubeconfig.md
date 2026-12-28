---
title: "ichor create kubeconfig"
description: "Download your own kubeconfig (it holds no secret: it runs `ichor auth token`)"
---

## ichor create kubeconfig

Download your own kubeconfig (it holds no secret: it runs `ichor auth token`)

### Synopsis

Asks ichor-ui for a kubeconfig for the signed-in user and writes it (mode 0600).
The file has the API server address, the cluster CA certificate and an exec
block that runs `ichor auth token`; there is nothing secret in it. With --ca-file the
exec block carries the same --ca-file so kubectl trusts the issuer's private CA,
and with --connect-to and --tls-server-name it carries those too.

With --merge it is merged into your own kubeconfig instead, under the names in the file, and made current:
other entries stay, and a name taken by anything else gets a suffix.

```sh
ichor create kubeconfig [flags]
```

### Examples

```sh
  ichor create kubeconfig --issuer https://ichor.example.com
  ichor create kubeconfig --issuer https://ichor.example.com --out - | kubectl --kubeconfig /dev/stdin get nodes
  ichor create kubeconfig --issuer https://ichor.example.com --merge
```

### Options

```text
      --audience ichor auth login   token audience: ichor-kube (the kube-apiserver, default; ichor auth login once lets kubectl run without a terminal) or ichor-ui (ichor-ui itself) (default "ichor-kube")
      --ca-file string              PEM file of the CA that signed the issuer's TLS certificate, added to the system roots (env ICHOR_CA_FILE)
      --client-id string            OIDC client id (default "ichor-cli")
      --connect-to string           HOST[:PORT] the CLI dials for its own requests to the issuer, instead of the issuer URL's (the browser still opens the issuer URL); the default port is the issuer's; no HTTP proxy is used (env ICHOR_CONNECT_TO)
  -h, --help                        help for kubeconfig
      --issuer string               Ichor OIDC issuer URL, the external https URL of ichor-ui (required; env ICHOR_ISSUER)
      --merge                       merge into your own kubeconfig and make it current, instead of writing a separate file
      --out string                  file to write ("-" for stdout); default: the file name ichor-ui suggests, in the current directory
      --tls-server-name string      another name the issuer's TLS certificate may carry, checked against --ca-file only; with --connect-to the default is its HOST
```

### Options inherited from parent commands

```text
      --bundle-passphrase-file string   file holding the passphrase of the local secrets bundle; any readable path, e.g. /dev/fd/3; otherwise $ICHOR_BUNDLE_PASSPHRASE, then a prompt on a terminal. Never a value on the command line
      --kubeconfig string               path to the kubeconfig for the cluster's Kubernetes API; defaults to $KUBECONFIG, then ~/.kube/config
  -o, --output string                   output format: "yaml" or "json" for scripts; by default a command prints for people (commands without a human view print YAML)
      --talosconfig string              path to the talosconfig used to reach each node's Talos API; defaults to $TALOSCONFIG, then ~/.talos/config
      --yes                             skip interactive confirmation before a dangerous operation
```

### SEE ALSO

* [ichor create](ichor_create.md)	 - Create a user or an etcd backup, or write credentials for talosctl and kubectl

