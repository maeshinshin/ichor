# 0177. Ichor's issuer can hand the sign-in to an external OIDC provider

Status: Accepted · Date: 2026-12-27 · Design section: Trust, ichor-ui, CLI · Builds on: 0058, 0094

Decided: A person can sign in to Ichor with an account of an external OIDC provider and still gets Ichor's own tokens. Ichor's issuer sends the browser to the provider, checks the answer on the server, and continues its normal flow as the `IchorUser` that an administrator linked to that account. The kube-apiserver, the per-user kubeconfig, refresh and roles do not change. `ichor auth` commands and the kubeconfig they write can dial another address than the issuer URL (`--connect-to`).

## Context

`spec.authentication.external` and `ichorUI.oidc.*` (ADR 0058) make the browser, ichor-ui and the kube-apiserver each talk to the provider. That needs a provider that answers cross-origin requests from the browser and is reachable from the host network of every control plane. A provider behind an access proxy is neither: the proxy answers every request without its own session with a redirect. That path also has no refresh, no kubeconfig and needs its own role bindings.

The same proxy in front of ichor-ui stops the CLI. The browser step of `ichor auth login` passes, but the CLI's own discovery, token and refresh requests do not.

## Decision

### 1. Configuration

`spec.authentication.ichor.upstream` on the TalosCluster (optional, one provider):

| Field | Meaning |
|---|---|
| `name` | label of the button, 1 to 63 characters |
| `issuerURL` | the provider's issuer, https; the discovery document must name exactly this issuer |
| `clientID` | the client registered at the provider |
| `address` | optional `host:port` to dial instead of the host of `issuerURL`; the TLS server name and the Host header stay those of the URL |
| `additionalHosts` | optional, up to 4 `host` or `host:port`: other hosts the discovery document names for the token endpoint or the keys. Many providers use one host and need none; Google needs `oauth2.googleapis.com` and `www.googleapis.com` |
| `certificateAuthority` | optional PEM bundle for the provider's certificate, instead of the system roots |

Any provider that follows OpenID Connect Discovery and the authorization code flow works; nothing is specific to one product. ichor-ui sends requests only to the host of `issuerURL` and to `additionalHosts`, over https, and follows no redirect. An endpoint on another host fails the sign-in, and the log names the missing host.

A client secret is optional. When the Secret `ichor-upstream-oidc` in the controller's namespace has a key `client-secret`, ichor-ui sends it, in the way the discovery document's `token_endpoint_auth_methods_supported` allows (the header when both are); without it the client is public. PKCE (S256) is always used. The Secret's name is fixed, so ichor-ui's Role names that one Secret.

Changing the field needs the existing `update` on `talosclusters/authentication`. The field is not rendered into the machine configuration, so it restarts no API server. ichor-ui reads it with the 10 second cache the users have, so it needs no restart either; it uses the TalosCluster whose `ichor.enabled` is true and whose `ichor.url` is its own `--external-url`. The redirect URI to register at the provider is `<ichor.url>/oidc/upstream/callback`.

ichor-ui does not contact the provider at startup. While the provider is down only its button fails; the password sign-in stays.

### 2. The link

`IchorUser.spec.upstream` holds `issuerURL` and `subject` (the provider's `sub`). The sign-in succeeds only for the one user whose link equals both. Name and email are never compared: a person can often change those at the provider.

No linked user, or more than one, refuses the sign-in. The page ichor-ui answers then shows the account's name and `sub`, so the person can give it to an administrator. Nothing is created automatically.

The link is set with `ichor edit user NAME --upstream-subject SUB` (empty removes it; the server copies `issuerURL` from the configuration) or in the object. A link signs in like a password, so the webhook asks for `update` on `ichorusers/password` whenever `spec.upstream` is set or changed, on create too. The right to edit a user's profile is not enough.

### 3. The flow

1. `/oidc/authorize` is unchanged. The SPA asks it for a ticket as it does today; `ichor auth login` ends at `/login?ticket=…`. Both show a button "Sign in with NAME" next to the password form; `/auth/config` carries the name.
2. The button sends `POST /oidc/upstream/start` with the ticket as JSON. ichor-ui checks it, makes a state, a nonce and a PKCE verifier, and stores them with a ticket of 10 minutes in the cookie `__Host-ichor-upstream` (Secure, HttpOnly, SameSite=Lax). It answers with the provider's URL (scope `openid profile`), and the page goes there.
3. The provider answers to `GET /oidc/upstream/callback`. ichor-ui compares `state` with the cookie, which ties the answer to the browser that started, clears the cookie, exchanges the code, and verifies the ID token: signature, issuer, audience, expiry, nonce.
4. It finds the linked user, applies the same `disabled` and `notBefore` rules as a password sign-in, spends the ticket, and redirects with Ichor's own authorization code.

Both endpoints have the rate limit of the others, and requests to the provider time out after 10 seconds. A POST with a JSON body cannot be sent by a link or by another site, so a sign-in needs a click on Ichor's own sign-in page. A link to that page can still carry someone else's ticket: after the click the code goes to the redirect address of that ticket, which is ichor-ui, where the state does not match, or a port of the person's own machine.

The provider's tokens are dropped after step 3. There is no server-side session; ADR 0058's reason to refuse one stands, and the cookie only lives for the round trip.

### 4. Sessions

A refresh token from an upstream sign-in has its own `typ` and carries the link it was made with. Before it is rotated, the user must still have that link and `upstream` must still name that issuer; otherwise the answer is `invalid_grant`. Removing the link or the provider therefore ends the session at the next refresh. When the TalosCluster cannot be read the answer is `server_error`, and the token stays good. A replica of an older release does not know the `typ` and refuses it.

The tokens of such a sign-in are marked. A marked token cannot use the forced password change, which asks for no current password: otherwise the provider could set a password that outlives the link. The must-change flag is about the password, so it does not hold back a session that did not use one. The authorization code of such a sign-in has its own `typ` too.

A user who has only a link has no password. Their entry in `ichor-user-credentials` holds the refresh families and `notBefore` with an empty hash; starting a session creates it, nothing else does. An empty hash never verifies, and costs the same time as a wrong password. Revoking the sessions of such a user works as for any other. `PasswordSet` stays False, and `Ready` is True while `upstream` names the issuer of the link.

### 5. Network

While `upstream` is set the controller keeps an egress rule for ichor-ui in the policy that already holds the one for `--oidc-issuer`. ichor-ui's Role gains `list` on `ichorusers` and `get` on the Secret `ichor-upstream-oidc`. An `address` that names a Service (`NAME.NAMESPACE.svc…`) becomes `toServices`; Cilium applies ports after the Service translation and the controller cannot read Services of other namespaces, so this rule names no port. A Service of the cluster named by `issuerURL` or in `additionalHosts` is treated the same way. Any other host becomes the existing `toFQDNs` or CIDR rule with its port.

### 6. The CLI

Every command that talks to the issuer takes `--connect-to HOST[:PORT]` (env `ICHOR_CONNECT_TO`) and `--tls-server-name`. On the commands that reach ichor-ui through a port-forward `--tls-server-name` already names the certificate of the tunnel and keeps that meaning. The CLI's own requests then go to that address with the issuer's Host header, over https only and past any HTTP proxy. The issuer string, and so the token and its cache entry, stays the same. The browser still opens the issuer URL.

The certificate must be valid for the issuer's host, or for `--tls-server-name`, or, without that flag, for HOST. When it is not checked against the issuer's host, only `--ca-file` is trusted and not the system roots: a public certificate for some other name proves nothing about ichor-ui, and the refresh token goes there. There is no way to skip the check.

`ichor create kubeconfig` sends both values with the request, as it does `--ca-file`, and the server writes them into the exec block. An older server does not know them, so the CLI checks that the answer has them and fails otherwise.

## Consequences

- A person disabled only at the provider keeps an Ichor session until its refresh lifetime ends (12 hours by default). Disabling the IchorUser, or removing the link, ends it at the next refresh.
- An administrator links each person once. Groups of the provider do not become roles.
- Whoever controls the provider can sign in as the linked users, so linking an admin makes the provider as trusted as Ichor's credentials.
- Whoever may write `spec.authentication` can point `upstream` at a provider of their own and so become any linked user, and can receive the client secret. Only `ichor-admin` holds that right.
- A ticket is spent once per replica of ichor-ui, as today; the provider's own code is good once.
- Linking happens in the CLI or the object; the Users page does not edit it.
- `spec.authentication.external` stays as it is, for providers every component can reach.

## Alternatives

- **Mirror the provider's keys to the kube-apiserver and relay its token endpoint.** The groups would work directly, but the UI, the render, the kubeconfig and the CLI each need changes, and a taken-over ichor-ui could then sign in as any person of the provider, in groups bound to any role.
- **Trust identity headers of the access proxy.** Every path to ichor-ui that skips the proxy would have to be closed, or anyone on it can name any user.
- **Create a user on the first sign-in, or match by name or email.** Then a change at the provider decides who is an Ichor administrator.
