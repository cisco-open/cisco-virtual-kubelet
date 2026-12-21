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
	_ "embed"
	"fmt"
	"strings"

	"sigs.k8s.io/yaml"
)

//go:embed examples.yaml
var exampleSource []byte

type familyExample struct {
	Goal   string `json:"goal"`
	Intent string `json:"intent"`
}

func readExamples() (map[string]familyExample, error) {
	var examples map[string]familyExample
	if err := yaml.UnmarshalStrict(exampleSource, &examples); err != nil {
		return nil, fmt.Errorf("decode family examples: %w", err)
	}
	return examples, nil
}

func (e familyExample) manifest(family string) string {
	body := strings.ReplaceAll(strings.TrimSpace(e.Intent), "\n", "\n        ")
	return fmt.Sprintf(`apiVersion: config.cisco.vk/v1alpha1
kind: IOSXEConfig
metadata:
  name: lab-%s
  namespace: default
spec:
  deviceRef:
    name: cat9000-1
  managedFamilies:
    - %s
  driftPolicy: report
  writeStartup: false
  source:
    inline:
      %s:
        %s`, strings.ReplaceAll(family, "_", "-"), family, family, body)
}

func (e familyExample) section(name, dialect string) string {
	file := strings.ReplaceAll(name, "_", "-") + ".yaml"
	guide := ""
	if dialect == "cvk" {
		guide = " See the [walkthrough](../../examples/ios-xe.md) for prerequisites, deployment and recovery."
	}
	return fmt.Sprintf("## Example manifest\n\n%s\n\n"+
		"Save this as `%s`. Replace `cat9000-1` with a CiscoDevice in the same namespace.\n"+
		"Use an isolated lab and check platform support and existing configuration first.\n\n"+
		"```yaml\n%s\n```\n\n"+
		"Validate against the installed CRD without creating the object.\n\n"+
		"```bash\nkubectl apply --dry-run=server -f %s\n```\n\n"+
		"The API server checks the resource structure. The inline configuration also needs driver validation. "+
		"A live apply can change running configuration even with `driftPolicy: report` and `writeStartup: false`.%s",
		e.Goal, file, e.manifest(name), file, guide)
}
