// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"reflect"
	"testing"
)

func TestArgumentFreeAliasesHaveFixedOperations(t *testing.T) {
	for _, test := range []struct{ input, want []string }{
		{[]string{"/svid-fetch"}, []string{"/svid-fetch", "fetch", "--socket", "/data/agent.sock"}},
		{[]string{"/agent-status"}, []string{"/agent-status", "agent-status"}},
		{[]string{"/probe"}, []string{"/probe"}},
		{[]string{"/probe", "fetch", "--socket", "/workload/agent.sock"}, []string{"/probe", "fetch", "--socket", "/workload/agent.sock"}},
		{[]string{"/svid-fetch", "unexpected"}, []string{"/svid-fetch", "unexpected"}},
	} {
		if got := commandArguments(test.input); !reflect.DeepEqual(got, test.want) {
			t.Fatalf("got %q want %q", got, test.want)
		}
	}
}

func TestSocketRequiresExactAbsolutePath(t *testing.T) {
	for _, path := range []string{"", "/", "agent.sock", "/data/../agent.sock", "/data/agent.sock\n"} {
		if validSocket(path) {
			t.Fatalf("accepted invalid socket path %q", path)
		}
	}
	for _, path := range []string{"/data/agent.sock", "/workload/agent.sock"} {
		if !validSocket(path) {
			t.Fatalf("rejected explicit socket path %q", path)
		}
	}
}
