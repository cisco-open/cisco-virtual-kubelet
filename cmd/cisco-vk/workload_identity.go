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
	"fmt"
	"os"
	"strconv"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	"github.com/spf13/cobra"
)

const workloadIdentityFlag = "enable-workload-identity"
const envWorkloadIdentity = "CISCO_VK_ENABLE_WORKLOAD_IDENTITY"

func addWorkloadIdentityFlag(cmd *cobra.Command) {
	cmd.Flags().Bool(workloadIdentityFlag, false,
		"reserved SPIFFE workload identity gate; enabling is unavailable in this release")
}

// Validate before constructing clients or starting workers. Reserving the gate
// must not make an unfinished enrollment path appear enabled. Explicit false
// overrides the environment, consistently with other command configuration.
func validateWorkloadIdentityGate(cmd *cobra.Command) error {
	var enabled bool
	if cmd != nil && cmd.Flags().Changed(workloadIdentityFlag) {
		var err error
		enabled, err = cmd.Flags().GetBool(workloadIdentityFlag)
		if err != nil {
			return err
		}
	} else if raw, present := os.LookupEnv(envWorkloadIdentity); present {
		var err error
		enabled, err = strconv.ParseBool(raw)
		if err != nil {
			return fmt.Errorf("%s must be a boolean", envWorkloadIdentity)
		}
	}
	return (workloadidentity.Config{Enabled: enabled}).Validate()
}
