---
title: "ichor move credentials"
description: "Move the saved kubeconfig and talosconfig of a cluster into your own"
---

## ichor move credentials

Move the saved kubeconfig and talosconfig of a cluster into your own

### Synopsis

move credentials merges ~/.ichor/clusters/NAME/kubeconfig and talosconfig (whichever exist) into your own
kubeconfig and talosconfig, makes them current, and then deletes those two saved files. secrets.yaml is never
touched, and no cluster is contacted.

Your own files are --kubeconfig, else what $KUBECONFIG and ~/.kube/config give, and --talosconfig, else
$TALOSCONFIG and ~/.talos/config. Other entries stay, an older certificate of the same identity on the same
cluster is replaced, and a name taken by anything else gets a suffix. The saved files are deleted only after
your own have been written and read back; on any failure both stay, and you can run it again.

```sh
ichor move credentials NAME [flags]
```

### Examples

```sh
  ichor move credentials prod
  ichor move credentials prod --kubeconfig ~/.kube/config
```

### Options

```text
  -h, --help   help for credentials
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

* [ichor move](ichor_move.md)	 - Move saved credentials into your own files

