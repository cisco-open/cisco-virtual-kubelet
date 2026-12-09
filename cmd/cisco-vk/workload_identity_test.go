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
	"errors"
	"os"
	"testing"

	"github.com/cisco/virtual-kubelet-cisco/internal/workloadidentity"
	"github.com/spf13/cobra"
)

func TestWorkloadIdentityGate(t *testing.T) {
	for _, tc := range []struct {
		name, env, flag string
		wantErr         bool
		unavailable     bool
	}{
		{name: "default disabled"},
		{name: "empty environment", env: "EMPTY", wantErr: true},
		{name: "explicit environment false", env: "false"},
		{name: "environment true", env: "true", wantErr: true, unavailable: true},
		{name: "malformed environment", env: "not-a-bool", wantErr: true},
		{name: "explicit flag true", flag: "true", wantErr: true, unavailable: true},
		{name: "explicit flag false", env: "true", flag: "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(envWorkloadIdentity, tc.env)
			if tc.env == "" {
				if err := os.Unsetenv(envWorkloadIdentity); err != nil {
					t.Fatal(err)
				}
			}
			if tc.env == "EMPTY" {
				t.Setenv(envWorkloadIdentity, "")
			}
			cmd := &cobra.Command{}
			addWorkloadIdentityFlag(cmd)
			if tc.flag != "" {
				if err := cmd.Flags().Set(workloadIdentityFlag, tc.flag); err != nil {
					t.Fatal(err)
				}
			}
			err := validateWorkloadIdentityGate(cmd)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v, wantErr=%v", err, tc.wantErr)
			}
			if tc.unavailable && !errors.Is(err, workloadidentity.ErrUnavailable) {
				t.Fatalf("want unavailable, got %v", err)
			}
		})
	}
}

func TestWorkloadIdentityEnablementFailsBeforeStartup(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(*cobra.Command, []string) error
	}{
		{"worker", runVirtualKubelet}, {"manager", runManager}, {"controller worker", runControllerWorker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(envWorkloadIdentity, "true")
			cmd := &cobra.Command{}
			addWorkloadIdentityFlag(cmd)
			if err := tc.start(cmd, nil); !errors.Is(err, workloadidentity.ErrUnavailable) {
				t.Fatalf("startup did not fail at identity gate: %v", err)
			}
		})
	}
}
