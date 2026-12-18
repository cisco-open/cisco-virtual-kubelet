// Copyright © 2026 Cisco Systems Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"context"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	config "github.com/cisco/virtual-kubelet-cisco/api/config/v1alpha1"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/iosxe/configdriver/intent"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/iosxe/configdriver/validation"
	"github.com/cisco/virtual-kubelet-cisco/internal/drivers/iosxe/configdriver/writers"
)

// Test the actual fenced manifest. An inline source can pass CRD admission
// even when an indentation error makes the requested family a no-op.
func TestFamilyManifests(t *testing.T) {
	examples, err := readExamples()
	if err != nil {
		t.Fatal(err)
	}
	dev, ok := writers.ExemplarDeviceVersionForReleaseTag("1718")
	if !ok {
		t.Fatal("missing IOS XE 17.18 fixture version")
	}
	for name, ex := range examples {
		t.Run(name, func(t *testing.T) {
			_, body, ok := strings.Cut(ex.section(name, "cvk"), "```yaml\n")
			body, _, end := strings.Cut(body, "\n```")
			if !ok || !end {
				t.Fatal("missing YAML block")
			}
			var cr config.IOSXEConfig
			if err := yaml.UnmarshalStrict([]byte(body), &cr); err != nil {
				t.Fatal(err)
			}
			if cr.Kind != "IOSXEConfig" || cr.APIVersion != "config.cisco.vk/v1alpha1" ||
				len(cr.Spec.ManagedFamilies) != 1 || cr.Spec.ManagedFamilies[0] != name {
				t.Fatal("wrong resource or family")
			}
			d, err := intent.LoadSource(context.Background(), nil, cr.Namespace, cr.Spec.DeviceRef.Name, cr.Spec.Source)
			if err != nil {
				t.Fatal(err)
			}
			w := writers.GetForRelease(name, dev)
			if w == nil || len(d) != 1 || d[name] == nil {
				t.Fatal("missing writer or intent")
			}
			ops, err := w.Diff(d[name], nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(ops) == 0 {
				t.Fatal("example produced no configuration")
			}
			v := validation.NewStructuralValidator()
			ctx := validation.Context{Family: name, DeviceVersion: dev, ReleaseTag: "1718", AllowedPaths: w.YANGPaths()}
			for _, op := range ops {
				if err := v.ValidateOperation(ctx, op); err != nil {
					t.Error(err)
				}
			}
		})
	}
}
