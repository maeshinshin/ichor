package uiapi

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/internal/oidcissuer"
	"github.com/maeshinshin/ichor/pkg/ichorauth"
)

// UpstreamReader reads, with the ServiceAccount, the upstream provider of the TalosCluster whose
// ichor.url is ichor-ui's own external URL, and the users linked to it (oidcissuer.UpstreamSource).
type UpstreamReader struct {
	Reader                 client.Reader
	Namespace, ExternalURL string
	// Now is time.Now unless a test sets it.
	Now func() time.Time

	mu  sync.Mutex
	cfg *oidcissuer.UpstreamConfig
	at  time.Time
}

var _ oidcissuer.UpstreamSource = (*UpstreamReader)(nil)

// Upstream implements oidcissuer.UpstreamSource. An answer, "not configured" included, is reused for at
// most UserCacheTTL; a failed read is not. The result is shared: callers must not modify it.
func (r *UpstreamReader) Upstream(ctx context.Context) (*oidcissuer.UpstreamConfig, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}

	r.mu.Lock()
	cfg, at := r.cfg, r.at
	r.mu.Unlock()

	if !at.IsZero() && now().Sub(at) < UserCacheTTL {
		return cfg, nil
	}

	cfg, err := r.read(ctx)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	r.cfg, r.at = cfg, now()
	r.mu.Unlock()

	return cfg, nil
}

func (r *UpstreamReader) read(ctx context.Context) (*oidcissuer.UpstreamConfig, error) {
	var clusters ichorv1alpha1.TalosClusterList
	if err := r.Reader.List(ctx, &clusters, client.InNamespace(r.Namespace)); err != nil {
		return nil, err
	}

	for _, c := range clusters.Items {
		a := c.Spec.Authentication
		if a == nil || a.Ichor == nil || !a.Ichor.Enabled || a.Ichor.Upstream == nil ||
			strings.TrimSuffix(a.Ichor.URL, "/") != strings.TrimSuffix(r.ExternalURL, "/") {
			continue
		}

		u := a.Ichor.Upstream

		var sec corev1.Secret

		err := r.Reader.Get(ctx, types.NamespacedName{Namespace: r.Namespace, Name: ichorauth.UpstreamSecretName}, &sec)
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, err
		}

		return &oidcissuer.UpstreamConfig{
			Name: u.Name, IssuerURL: u.IssuerURL, ClientID: u.ClientID,
			// A Secret made from a file often ends with a newline, which is no part of the secret.
			ClientSecret: strings.TrimRight(string(sec.Data[ichorauth.UpstreamSecretKey]), "\r\n"),
			Address:      u.Address, CertificateAuthority: u.CertificateAuthority,
			AdditionalHosts: slices.Clone(u.AdditionalHosts),
		}, nil
	}

	return nil, nil
}

// LinkedUser implements oidcissuer.UpstreamSource. It lists afresh, so a link removed a moment ago no
// longer signs in, and refuses a link two users have.
func (r *UpstreamReader) LinkedUser(ctx context.Context, l oidcissuer.UpstreamLink) (string, error) {
	var users ichorv1alpha1.IchorUserList
	if err := r.Reader.List(ctx, &users, client.InNamespace(r.Namespace)); err != nil {
		return "", errors.New("listing the users failed")
	}

	var found []string

	for _, u := range users.Items {
		if up := u.Spec.Upstream; up != nil && up.IssuerURL == l.Issuer && up.Subject == l.Subject {
			found = append(found, u.Name)
		}
	}

	if len(found) != 1 {
		return "", oidcissuer.ErrUserNotFound
	}

	return found[0], nil
}
