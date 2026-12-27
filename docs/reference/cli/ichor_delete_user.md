---
title: "ichor delete user"
description: "Delete a user (the last enabled admin cannot be deleted)"
---

## ichor delete user

Delete a user (the last enabled admin cannot be deleted)

```sh
ichor delete user NAME [flags]
```

### Examples

```sh
  ichor delete user alice
```

### Options

```text
      --ca-file string           PEM file of the CA that signed the issuer's TLS certificate, added to the system roots (env ICHOR_CA_FILE)
      --connect-to string        HOST[:PORT] the CLI dials for its own requests to the issuer, instead of the issuer URL's (the browser still opens the issuer URL); the default port is the issuer's; no HTTP proxy is used (env ICHOR_CONNECT_TO)
  -h, --help                     help for user
      --issuer string            external https URL of ichor-ui, which is Ichor's OIDC issuer (env ICHOR_ISSUER)
      --tls-server-name string   another name the issuer's TLS certificate may carry, checked against --ca-file only; with --connect-to the default is its HOST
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

* [ichor delete](ichor_delete.md)	 - Delete a node, patch, operation or user

