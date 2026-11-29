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

package uiapi

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	"github.com/maeshinshin/ichor/internal/credentials"
)

// lockServer is a Server whose fake controller answers a credential request only once answer is closed.
func lockServer(t *testing.T) (s *Server, creates *atomic.Int32, answer chan struct{}) {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := ichorv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	creates, answer = new(atomic.Int32), make(chan struct{})
	c := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			creates.Add(1)

			return c.Create(ctx, obj, opts...)
		},
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if err := c.Get(ctx, key, obj, opts...); err != nil {
				return err
			}

			if r, ok := obj.(*ichorv1alpha1.TalosCredentialRequest); ok {
				select {
				case <-answer:
					r.Status.Phase = ichorv1alpha1.CredentialPhaseIssued
					r.Status.Public = &ichorv1alpha1.TalosCredentialPublic{ClusterID: "id"}
				default:
				}
			}

			return nil
		},
	}).Build()

	return &Server{Client: c}, creates, answer
}

func lockCluster(name string) *ichorv1alpha1.TalosCluster {
	return &ichorv1alpha1.TalosCluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name}}
}

func TestSurveyCredentialCacheLockIgnoresCallerDeadline(t *testing.T) {
	s, _, _ := lockServer(t)

	go func() { _, _ = s.nodeReader(context.Background(), lockCluster("a")) }()

	time.Sleep(200 * time.Millisecond) // let A take its place

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := s.publicFacts(ctx, lockCluster("b"))

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want a deadline error, got %v", err)
	}

	if d := time.Since(start); d > time.Second {
		t.Fatalf("returned after %s, want within about 1s", d)
	}
}

func TestCredentialRequestsForOneKeyAreCollapsed(t *testing.T) {
	s, creates, answer := lockServer(t)
	errs := make(chan error, 2)

	for range 2 {
		go func() { _, err := s.publicFacts(context.Background(), lockCluster("a")); errs <- err }()
	}

	time.Sleep(300 * time.Millisecond)
	close(answer)

	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}

	if n := creates.Load(); n != 1 {
		t.Fatalf("%d requests created, want 1", n)
	}
}

func TestCancelledWaiterLeavesOthersAnswered(t *testing.T) {
	s, _, answer := lockServer(t)
	done := make(chan error, 1)

	go func() { _, err := s.publicFacts(context.Background(), lockCluster("a")); done <- err }()

	time.Sleep(200 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)

	go func() { _, err := s.publicFacts(ctx, lockCluster("a")); res <- err }()

	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-res:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want canceled, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the cancelled waiter did not return at once")
	}

	close(answer)

	if err := <-done; err != nil {
		t.Fatalf("the other waiter: %v", err)
	}
}

func TestCachedReaderIdentityNeedsNoRequest(t *testing.T) {
	s, creates, _ := lockServer(t)
	id := &TalosIdentity{NotAfter: time.Now().Add(credentials.DialLifetime)}
	s.creds.readers = map[types.NamespacedName]*TalosIdentity{{Namespace: "ns", Name: "a"}: id}

	got, err := s.nodeReader(context.Background(), lockCluster("a"))
	if err != nil || got != id {
		t.Fatalf("got %v, %v; want the cached identity", got, err)
	}

	if n := creates.Load(); n != 0 {
		t.Fatalf("%d requests created, want 0", n)
	}
}
