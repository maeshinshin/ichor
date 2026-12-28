# 0178. The credential files Ichor writes can be merged and moved into the user's own

Status: Accepted · Date: 2026-12-28 · Design section: Bootstrap (`ichor init`) · Builds on: 0134 · Touches: 0094, 0127

Decided: `ichor init` saves an `os:admin` talosconfig next to the kubeconfig in `~/.ichor/clusters/<name>/`; `ichor create credentials`, `create talosconfig` and `create kubeconfig` take `--merge`; and `ichor move credentials NAME` merges the two saved files into the user's own kubeconfig and talosconfig and then deletes them. A merge replaces one thing only: an older certificate of the same identity on the same cluster.

## Context

The files had to be handled by hand. init saved only a kubeconfig, only init could merge it (ADR 0134), and nothing merged a talosconfig.

## Decision

1. **init's talosconfig.** Context `<name>`, endpoint the first node, `os:admin`, mode 0600, written in the step that saves the kubeconfig.
2. **`--merge`.** Opt-in on the three `create` commands: the result is merged into the user's file instead of being written separately, and made current. It excludes the output flags and `--acknowledge`. The kubeconfig target is ADR 0134's; the talosconfig target is `--talosconfig`, else `$TALOSCONFIG`, else `~/.talos/config`.
3. **Names.** init, move and `create credentials` use cluster `<name>`, user and context `admin@<name>` (talosconfig context `<name>`). `create kubeconfig` keeps the names in the file ichor-ui sends.
4. **Entries.** Nothing unrelated changes. An entry the target already holds is not written again. A name taken by other content gets the first free suffix (`-1`, `-2`).
5. **Renewal.** An entry of the same cluster (same CA, and for a kubeconfig the same server) with the same client-certificate subject whose certificate expires earlier than the new one is replaced in place; the target keeps its names, namespace, nodes and cluster settings. A certificate expiring later or at the same time is never replaced. Without this, `create talosconfig --merge` would add a context every hour.
6. **Move.** Every context of the saved files is merged, since other tools may have added some. Both sources and both targets are read before the first write. It refuses when a target is one of the saved files (also through a symlink), which is the case after `export KUBECONFIG=~/.ichor/clusters/<name>/kubeconfig`, and when a saved kubeconfig holds a cluster or user that no context uses. The sources are deleted only after the targets were written and read back; on any failure both stay, and a second run finishes. `secrets.yaml` is never touched, and no cluster is needed.

## Trade-off

The saved talosconfig is a second plaintext administrator credential on disk, valid for a year, next to a kubeconfig that already is one. It is kept for the reason ADR 0127 decision 6 gives for the kubeconfig: `talosctl` reads it directly. The bundle beside it can mint either at any time, so it adds no authority the folder did not hold, only one that needs no passphrase. Once users are on, keep the folder offline, or move the files where you keep such keys.

## Alternatives rejected

- Merge by default: surprising writes to a shared file (ADR 0134).
- Always add under a new name: one entry per renewal.
- Replace any entry of the same name: loses another cluster's key.
- Move without reading back: a failed or partial write could lose the only copy.

## Risks

A concurrent `kubectl` or `talosctl` write between the read and the rename can be lost, as in ADR 0134. A CA rotation changes the CA, so the first merge after it adds a suffixed entry beside the old one; delete the old one by hand. Fields of a talosconfig that this build does not know are not preserved when it is rewritten.
