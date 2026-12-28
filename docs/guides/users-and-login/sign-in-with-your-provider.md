---
sidebar_order: 6
---

# Sign in with your own provider

![The browser asks ichor-ui to sign in with the provider and signs in there. ichor-ui redeems the provider's code for the provider's ID token, finds the linked IchorUser and issues Ichor's own tokens. kubectl sends Ichor's ID token to the kube-apiserver, which trusts only Ichor's issuer.](../../images/users-sign-in-provider.light.drawio.svg)

*The provider says who you are; Ichor still issues the tokens.*

A person signs in to Ichor with an account of any provider that supports OpenID
Connect Discovery and the authorization code flow. Ichor still issues its own
tokens, so roles, kubeconfigs and the kube-apiserver do not change. Passwords
keep working. Users must be [turned on](turn-users-on.md) first.

This is not `spec.authentication.external`. Use `upstream` to sign in to an
`IchorUser` with a provider account. Use `external` when the browser, ichor-ui
and every kube-apiserver can all reach the provider and its own groups should
get the permissions.

## Register a client at the provider

| Setting | Value |
|---|---|
| Flow | authorization code, with PKCE (`S256`) |
| Redirect URI | `<ichor.url>/oidc/upstream/callback`, for example `https://ichor.example.com/oidc/upstream/callback` |
| Scopes | `openid` and `profile` |
| ID token | signed with an asymmetric key, not with the client secret |

## The client secret (optional)

Without a secret the client is public. With one, create the Secret from stdin,
so that it does not land in your shell history:

```sh
read -rs CLIENT_SECRET   # paste the secret, press Enter
printf %s "$CLIENT_SECRET" | kubectl -n ichor-system create secret generic ichor-upstream-oidc \
  --from-file=client-secret=/dev/stdin
unset CLIENT_SECRET
```

Or from a file: `--from-file=client-secret=client-secret.txt`.

The name `ichor-upstream-oidc` and the key `client-secret` are fixed. A change
is picked up within about 10 seconds.

## Configure the TalosCluster

Set `upstream` under `spec.authentication.ichor` of the TalosCluster whose
`url` is ichor-ui's external URL:

```yaml
spec:
  authentication:
    ichor:
      enabled: true
      url: https://ichor.example.com
      upstream:
        name: Example SSO                   # the button reads "Sign in with Example SSO"
        issuerURL: https://idp.example.com  # exactly as the provider's discovery document names it
        clientID: ichor
        # certificateAuthority: |           # PEM, used instead of the system roots
```

```sh
kubectl -n ichor-system edit taloscluster my-cluster
```

It needs `update` on `talosclusters/authentication`, which `admin` holds. It
restarts nothing: the field is not part of the machine configuration.

## Link a user

An `IchorUser` signs in with the account whose `sub` it is linked to. Names and
e-mail addresses are never compared, and no user is created automatically.

1. The person chooses "Sign in with NAME" once. The refusal page shows their
   name and `sub`.
2. An administrator links it:

```sh
ichor edit user alice --upstream-subject SUB --issuer https://ichor.example.com
ichor describe user alice --issuer https://ichor.example.com
```

`--upstream-subject ""` removes the link. You can also set it in the object:

```yaml
apiVersion: ichor.maesh.dev/v1alpha1
kind: IchorUser
metadata:
  name: alice
  namespace: ichor-system
spec:
  roles: [viewer]
  upstream:
    issuerURL: https://idp.example.com   # the same as upstream.issuerURL
    subject: "SUB"
```

- Setting or changing a link needs `update` on `ichorusers/password` besides
  the right to change the user, because a link signs in like a password. `admin`
  holds both.
- One account links to one user. If two users have the same link, neither signs in.
- A user who has only a link needs no password. Apply the object for that:
  `ichor create user` always sets one.

## A provider inside the cluster, or with more hosts

ichor-ui sends requests over https to the host of `issuerURL` and to
`additionalHosts`, and follows no redirect.

| Your provider | Set |
|---|---|
| Is reached at another address than the URL says, for example a Service in the cluster | `address: idp.idp-system.svc.cluster.local:443`. TLS server name and Host header stay those of `issuerURL` |
| Names another host for its token endpoint or keys | `additionalHosts`, up to 4 `host` or `host:port` |

Google, for example, needs two more hosts:

```yaml
upstream:
  name: Google
  issuerURL: https://accounts.google.com
  clientID: 1234567890-abc.apps.googleusercontent.com
  additionalHosts:
    - oauth2.googleapis.com
    - www.googleapis.com
```

The browser still opens the provider's sign-in page at the address the provider
names. With [Cilium policies on](../install-with-helm/network-policies.md), the
controller opens ichor-ui's egress to these hosts. For a Service, name it as
`NAME.NAMESPACE.svc...`; the rule covers every port of that Service.

GitHub's sign-in for people is OAuth without OpenID Connect Discovery, so it
needs a provider in between that offers it.

## What ends a session

| Change | Takes effect |
|---|---|
| Link removed or changed, `upstream` removed, or another `issuerURL` | at the next refresh; an ID token already issued lasts its 5 minutes (default) |
| User disabled, or sessions revoked | as for a password sign-in ([Sign-in and sessions](../../concepts/sign-in-and-sessions.md)) |
| Person disabled only at the provider | not before the session lifetime ends (12 hours by default) |

## Troubleshooting

```sh
kubectl -n ichor-system logs -l control-plane=ui-backend --prefix | grep -i upstream
```

| Page or card says | Log `reason` or error | Check |
|---|---|---|
| No button | `reading the upstream provider`, or nothing | `ichor.enabled`, and `url` equal to ichor-ui's external URL |
| The sign-in service is not available | `provider unavailable` | the provider is reachable; `issuerURL` matches its discovery document; `certificateAuthority` |
| This sign-in link expired | | start again |
| No user is linked to this account. | `no single linked user` | exactly one user has this `sub` and `issuerURL` |
| This user may not sign in. | `user not allowed` | the user is not disabled |
| This sign-in is not valid any more. Start it again. | `no state cookie`, `state mismatch`, `state cookie invalid or expired`, `ticket already used`, `provider changed` | start again in one browser tab, at `ichor.url` |
| The provider refused the sign-in. | `provider answered an error` | `error` and `error_description` in the log |
| The provider's answer could not be used. | `code exchange failed` | client ID, client secret, redirect URI |
| The provider's answer could not be used. | `ID token invalid`, `nonce mismatch`, `azp mismatch`, `no usable sub` | the client's ID token settings |
| The provider's answer could not be used. | `host "..." is not the issuer's host and not in additionalHosts` | add that host to `additionalHosts` |

## Security

- Whoever controls the provider can sign in as every linked user. Linking an
  admin makes the provider as trusted as Ichor's own credentials.
- Whoever may write `spec.authentication` can point `upstream` at another
  provider, become any linked user and receive the client secret. Of the
  built-in roles, only `admin` may.
- Groups of the provider do not become roles. Each person is linked once, by
  hand; the Users page does not edit links.
