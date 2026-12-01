package v1alpha1

import (
	"reflect"
	"strings"
	"testing"

	"github.com/maeshinshin/ichor/pkg/ichorconfig"
)

// A renamed or removed field would leave a gate that guards nothing.
func TestNodeRootFieldsExistInTheConfigTypes(t *testing.T) {
	for _, f := range NodeRootFields {
		typ := reflect.TypeFor[ichorconfig.Config]()

		for k := range strings.SplitSeq(f.Path, ".") {
			for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Map {
				typ = typ.Elem()
			}

			var next reflect.Type

			for i := 0; typ.Kind() == reflect.Struct && i < typ.NumField(); i++ {
				if strings.Split(typ.Field(i).Tag.Get("json"), ",")[0] == k {
					next = typ.Field(i).Type
				}
			}

			if next == nil {
				t.Fatalf("%s: no field %q in the generated Config types", f.Path, k)
			}

			typ = next
		}

		if f.Reason == "" {
			t.Errorf("%s has no reason", f.Path)
		}
	}
}

func TestNodeRootFieldsChanged(t *testing.T) {
	pods := &ichorconfig.Config{Machine: &ichorconfig.Machine{StaticPods: map[string]*ichorconfig.MachineStaticPodsEntry{"root": {}}}}
	sysctl := &ichorconfig.Config{Machine: &ichorconfig.Machine{Sysctls: map[string]string{"a": "1"}}}

	if got := NodeRootFieldsChanged(nil, pods); len(got) != 1 || got[0] != "machine.staticPods" {
		t.Errorf("create with a static pod: %v", got)
	}

	if got := NodeRootFieldsChanged(pods, pods); len(got) != 0 {
		t.Errorf("unchanged static pod: %v", got)
	}

	if got := NodeRootFieldsChanged(pods, sysctl); len(got) != 0 {
		t.Errorf("removed static pod: %v", got)
	}

	if got := NodeRootFieldsChanged(nil, sysctl); len(got) != 0 {
		t.Errorf("sysctls: %v", got)
	}
}

func TestNodeRootSysctlKeys(t *testing.T) {
	sys := func(kv ...string) *ichorconfig.Config {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}

		return &ichorconfig.Config{Machine: &ichorconfig.Machine{Sysctls: m}}
	}

	for _, k := range []string{"kernel.core_pattern", "kernel/modprobe", "kernel.hotplug", "kernel.poweroff_cmd"} {
		if got := NodeRootFieldsChanged(nil, sys(k, "|/x")); len(got) != 1 {
			t.Errorf("%s: %v", k, got)
		}
	}

	if got := NodeRootFieldsChanged(nil, sys("net.ipv4.ip_forward", "1")); len(got) != 0 {
		t.Errorf("ip_forward: %v", got)
	}

	if got := NodeRootFieldsChanged(sys("kernel.core_pattern", "a"), sys("kernel.core_pattern", "a", "net.core.somaxconn", "2")); len(got) != 0 {
		t.Errorf("unchanged key: %v", got)
	}

	if got := NodeRootFieldsChanged(sys("kernel.core_pattern", "a"), sys("kernel.core_pattern", "b")); len(got) != 1 {
		t.Errorf("changed key: %v", got)
	}
}
