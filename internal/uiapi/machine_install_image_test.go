package uiapi

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"
	authv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	ichorv1alpha1 "github.com/maeshinshin/ichor/api/v1alpha1"
	pb "github.com/maeshinshin/ichor/gen/go/ichor/v1alpha1"
)

const evilInstaller = "evil.example/installer:v1.14.1"

// A custom install image on approve or set-install is refused before any write unless the caller holds the
// node-root verb (ADR 0176); the cluster's own installer is not asked.
func TestCustomInstallImageNeedsTheNodeRootVerb(t *testing.T) {
	for _, tc := range []struct {
		name, image string
		allowed     bool
		wantDenied  bool
	}{
		{"custom, no right", evilInstaller, false, true},
		{"custom, admin", evilInstaller, true, false},
		{"empty, no right", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &ichorv1alpha1.TalosCluster{Name: "c", Namespace: testNS}
			cluster.Spec.TalosVersion = fixtureTalos
			k8s := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(testMachine(), cluster).Build()

			var asked []authv1.ResourceAttributes

			wrote := false
			c := interceptor.NewClient(reviewing(k8s, tc.allowed, &asked).(client.WithWatch), interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.UpdateOption) error {
					wrote = true

					return c.Update(ctx, o, opts...)
				},
			})
			s := &Server{Client: k8s, Impersonate: func(Identity) (client.Client, error) { return c, nil }}

			_, err := s.ApproveMachine(asUser(context.Background()), connect.NewRequest(&pb.ApproveMachineRequest{
				Machine: objectRef(testNS, "m1"), Role: pb.MachineRole_MACHINE_ROLE_WORKER,
				Install: &pb.MachineInstall{Disk: &pb.MachineDisk{Wwid: "naa.1"}, Image: tc.image},
			}))

			if tc.wantDenied {
				if connect.CodeOf(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "talosconfigpatches/node-root-fields") || wrote {
					t.Fatalf("want a refusal naming the verb and no write, got err=%v wrote=%v", err, wrote)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
