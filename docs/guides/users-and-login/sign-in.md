---
sidebar_order: 5
---

# Sign in and get a kubeconfig

![ichor auth login caches tokens; ichor create kubeconfig writes a kubeconfig that runs ichor auth token; ichor create talosconfig issues a short-lived read-only talosconfig.](../../images/users-sign-in-flow.light.drawio.svg)

*One browser login feeds both `kubectl` and a read-only `talosctl`.*

```sh
ichor auth login --issuer https://ichor.example.com --audience ichor-ui
```

The browser opens the login page; the password is typed only there, never into
the CLI (`--no-browser` prints the URL instead).

- The default audience is `ichor-kube`, which `kubectl` needs; `--audience ichor-ui` is what the `ichor user` commands use.
- `ichor auth whoami --issuer https://ichor.example.com` shows who you are and when the cached tokens expire; it prints no token.
- `ichor auth logout` revokes each cached login's refresh token at the issuer, then removes the cache. If the issuer is unreachable it warns and still removes the cache.
- For a private CA, add `--ca-file ca.pem` (or `export ICHOR_CA_FILE=ca.pem`) to every `ichor auth` and `ichor user` command.

> [!WARNING]
> The login cache, `~/.ichor/auth/`, is a credential on your machine. It is stored with restricted permissions.

## A kubeconfig

```sh
ichor create kubeconfig --issuer https://ichor.example.com --out ~/.kube/ichor.yaml
```

- `--out -` prints to stdout; without `--out` the file is named as ichor-ui suggests, in the current directory. It is written with mode 0600, and an existing file is never overwritten.
- With `--ca-file ca.pem`, the kubeconfig carries `--ca-file <absolute path>` in the `ichor auth token` arguments, so `kubectl` trusts the same CA.
- "Download my kubeconfig" in ichor-ui's account menu gives the same file (the `viewer` role is enough). It holds the API server address and the cluster CA, no secret. `kubectl` calls `ichor auth token`, which uses the login cache.
- `--merge` merges it into your own kubeconfig and makes it current, instead of writing a file.
- After a Kubernetes CA rotation a downloaded kubeconfig fails TLS: get a new one.

How long a sign-in lasts, and what ends one early:
[Sign-in and sessions](../../concepts/sign-in-and-sessions.md).

## ichor-ui behind an access proxy

An access proxy in front of the public URL lets the browser through but stops
the CLI's own requests. Point the CLI at ichor-ui's address in your network:

```sh
ichor auth login --issuer https://ichor.example.com \
  --connect-to ichor-lan.example.com:8443 --ca-file ca.pem
ichor create kubeconfig --issuer https://ichor.example.com \
  --connect-to ichor-lan.example.com:8443 --ca-file ca.pem --out ~/.kube/ichor.yaml
```

- The browser still opens the issuer URL. Only the CLI dials `--connect-to HOST[:PORT]` (env `ICHOR_CONNECT_TO`; the default port is the issuer's). It uses no HTTP proxy, and the issuer must be https. Write an IPv6 address in brackets.
- The certificate must be valid for the issuer's host. With `--ca-file`, it may instead be valid for `--tls-server-name`, or for HOST when that flag is not set; it is then checked against `--ca-file` only. The check cannot be skipped.
- Ichor's own serving CA is in the ConfigMap `ichor-ui-ca` ([Expose ichor-ui over https](expose-ichor-ui.md#the-serving-ca)).
- The kubeconfig carries `--connect-to`, `--tls-server-name` and `--ca-file`. "Download my kubeconfig" in the UI carries none of them, so use the CLI here.
- The `ichor get users`, `ichor edit user` and other user commands take the same flags. On commands that reach ichor-ui through a port-forward, `--tls-server-name` names the certificate of the tunnel, as before.

## A read-only talosconfig for `talosctl`

`operator` and `admin` can take a talosconfig with the Talos role `os:reader`:
`talosctl` can read a node (`get members`, `logs`, `dmesg`, `processes`), and
the node refuses `reboot`, `upgrade` and `reset`. It needs no access to the
secrets bundle.

```sh
ichor create talosconfig my-cluster --ttl 4h
TALOSCONFIG=~/.talos/config.ichor-reader talosctl get members
```

> [!WARNING]
> It lives 1 hour by default and 12 at most, and cannot be revoked before it expires. Ask for what you need.

- The key is made on your machine. The UI offers the same under the cluster's "More actions".
- `--merge` merges it into your own talosconfig and makes it current.
- Each request leaves an Event on the TalosCluster naming you: `kubectl get events --field-selector reason=TalosconfigReader`.
- The permission is the verb `download` on `talosclusters/talosconfig-reader`. `viewer` lacks it, because a talosconfig is the node's own API without the UI's filtering and masking. To give it to a group, bind a ClusterRole with that rule.
- Ichor offers no `os:operator` talosconfig: it could reboot and upgrade nodes outside the operations Ichor plans and records. For admin access use `ichor create credentials`.
