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

package cli

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
)

// loadTalosconfigFile loads path, or an empty config when it does not exist or is empty. The parse error
// is not wrapped: the YAML decoder quotes values, which may be keys.
func loadTalosconfigFile(path string) (*clientconfig.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("reading talosconfig %s: %w", path, err)
	}

	cfg := &clientconfig.Config{}

	if len(bytes.TrimSpace(data)) > 0 {
		if cfg, err = clientconfig.FromBytes(data); err != nil {
			return nil, fmt.Errorf("reading talosconfig %s: it is not a valid talosconfig", path)
		}
	}

	if cfg.Contexts == nil {
		cfg.Contexts = map[string]*clientconfig.Context{}
	}

	return cfg, nil
}

// mergeTalosconfig merges incoming into target and returns the name its current context got. See
// planTalosconfig.
func mergeTalosconfig(target string, incoming []byte, name string) (string, error) {
	in, err := clientconfig.FromBytes(incoming)
	if err != nil {
		return "", errors.New("the talosconfig being merged is not valid")
	}

	m, err := planTalosconfig(target, in, name)
	if err != nil {
		return "", err
	}

	return m.context, m.write()
}

// planTalosconfig is planKubeconfig for a talosconfig, where one context is the whole entry: the incoming
// current context is named name and made current. A renewal keeps the target's nodes and other settings.
func planTalosconfig(target string, in *clientconfig.Config, name string) (*userMerge, error) {
	names, err := incomingContexts(in.Contexts, in.Context)
	if err != nil {
		return nil, err
	}

	dst, err := loadTalosconfigFile(target)
	if err != nil {
		return nil, err
	}

	before, err := dst.Bytes()
	if err != nil {
		return nil, fmt.Errorf("encoding %s: %w", target, err)
	}

	orig := maps.Clone(dst.Contexts)
	claimed := map[string]*clientconfig.Context{} // merged context name -> the incoming context

	var current string

	for i, n := range names {
		src := in.Contexts[n]

		want := n
		if name != "" && i == 0 {
			want = name
		}

		got := identicalTalosContext(dst.Contexts, claimed, want, src)
		if got == "" {
			for _, k := range slices.Sorted(maps.Keys(orig)) {
				old := orig[k]
				if old != nil && claimed[k] == nil && old.CA != "" && old.CA == src.CA && renews(decodeCrt(src.Crt), decodeCrt(old.Crt)) {
					renewed := *old
					renewed.Endpoints, renewed.Crt, renewed.Key = src.Endpoints, src.Crt, src.Key

					if len(src.Nodes) > 0 {
						renewed.Nodes = src.Nodes
					}

					got, dst.Contexts[k] = k, &renewed

					break
				}
			}
		}

		if got == "" {
			got = want
			for j := 1; dst.Contexts[got] != nil; j++ {
				got = fmt.Sprintf("%s-%d", want, j)
			}

			dst.Contexts[got] = src
		}

		claimed[got] = src

		if i == 0 {
			current = got
		}
	}

	dst.Context = current

	out, err := dst.Bytes()
	if err != nil {
		return nil, fmt.Errorf("encoding the merged talosconfig: %w", err)
	}

	if bytes.Equal(out, before) {
		out = nil
	}

	verify := func() error {
		got, err := loadTalosconfigFile(target)
		if err != nil {
			return err
		}

		for k, src := range claimed {
			c := got.Contexts[k]
			if c == nil || c.CA != src.CA || c.Crt != src.Crt || c.Key != src.Key || !reflect.DeepEqual(c.Auth, src.Auth) {
				return fmt.Errorf("%s does not hold context %s after the merge", target, k)
			}
		}

		return nil
	}

	return &userMerge{path: target, data: out, context: current, verify: verify}, nil
}

// identicalTalosContext is the context, preferring want, that already holds src. Nodes the user set on it
// do not make it different.
func identicalTalosContext(
	contexts, claimed map[string]*clientconfig.Context, want string, src *clientconfig.Context,
) string {
	for _, name := range append([]string{want}, slices.Sorted(maps.Keys(contexts))...) {
		c := contexts[name]
		if c == nil || claimed[name] != nil {
			continue
		}

		cp := *src
		if len(cp.Nodes) == 0 {
			cp.Nodes = c.Nodes
		}

		if reflect.DeepEqual(cp, *c) {
			return name
		}
	}

	return ""
}

func decodeCrt(crt string) []byte {
	data, err := base64.StdEncoding.DecodeString(crt)
	if err != nil {
		return nil
	}

	return data
}
