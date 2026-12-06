// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
)

func TestProcessStatusRetainsCapabilityEvidenceWithoutUnrelatedFields(t *testing.T) {
	// This native-policy example retains CHOWN but excludes the three prohibited
	// capabilities. A nonzero set must not be reported as blanket dropping.
	before := parseProcessStatus("Name:\tSECRET_NAME\nCapInh:\t0\nCapPrm:\t1\nCapEff:\t1\nCapBnd:\t1\nCapAmb:\t0\nNoNewPrivs:\t0\nSeccomp:\t2\n")
	for _, key := range []string{"capprm", "capeff", "capbnd"} {
		set := before[key].(map[string]any)
		flags := set["selected_flags"].(map[string]bool)
		if set["hex"] != "0000000000000001" || set["any_set"] != true || !flags["chown"] || flags["sys_admin"] || flags["sys_ptrace"] || flags["net_admin"] {
			t.Fatalf("incorrect capability evidence for %s: %+v", key, set)
		}
	}
	if before["NoNewPrivs"] != uint64(0) || before["Seccomp"] != uint64(2) {
		t.Fatalf("pre-guard values changed: %+v", before)
	}
	after := parseProcessStatus("CapEff:\t281000\nNoNewPrivs:\t1\n")
	for _, name := range []string{"sys_admin", "sys_ptrace", "net_admin"} {
		if !after["capeff"].(map[string]any)["selected_flags"].(map[string]bool)[name] {
			t.Fatalf("present capability %s was hidden", name)
		}
	}
	encoded, _ := json.Marshal(before)
	if strings.Contains(string(encoded), "SECRET_NAME") || before["NoNewPrivs"] != uint64(0) {
		t.Fatal("unrelated data retained or previous observation mutated")
	}
	bad := parseProcessStatus("CapEff:\tnot-hex\nCapBnd:\t10000000000000000\nNoNewPrivs:\tinvalid\n")
	if len(bad) != 0 {
		t.Fatalf("malformed fields must remain unknown, not zero: %+v", bad)
	}
}

func TestNetworkFactsReportPresenceWithoutAddresses(t *testing.T) {
	ifaces := []net.Interface{{Index: 1, Name: "SECRET_LOOPBACK", Flags: net.FlagUp | net.FlagLoopback}, {Index: 2, Name: "SECRET_ETH", Flags: net.FlagUp}, {Index: 3}}
	report := describeInterfaces(ifaces, nil, func(iface net.Interface) ([]net.Addr, error) {
		switch iface.Index {
		case 1:
			return []net.Addr{&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}}, nil
		case 2:
			return []net.Addr{&net.IPAddr{IP: net.ParseIP("192.0.2.77")}, &net.IPAddr{IP: net.ParseIP("fe80::9876")}}, nil
		default:
			return nil, errors.New("SECRET_ERROR")
		}
	})
	entries := report["interfaces"].([]map[string]any)
	loop := entries[0]["address_presence"].(map[string]bool)
	eth := entries[1]["address_presence"].(map[string]bool)
	if !loop["ipv4"] || loop["unicast"] || loop["ipv4_unicast"] || entries[0]["loopback"] != true || !eth["ipv4"] || !eth["ipv6"] || !eth["unicast"] || !eth["ipv4_unicast"] || !eth["link_local"] {
		t.Fatalf("wrong network presence: %+v", report)
	}
	if entries[2]["address_status"] != "execution_error" || entries[2]["address_presence"] != nil {
		t.Fatal("failed address query was treated as successful absence")
	}
	encoded, _ := json.Marshal(report)
	for _, forbidden := range []string{"SECRET", "192.0.2.77", "fe80::9876", "127.0.0.1"} {
		if strings.Contains(string(encoded), forbidden) {
			t.Fatalf("network output retained %s", forbidden)
		}
	}
}

func TestIPv4UnicastDoesNotCombineDifferentAddressFamilies(t *testing.T) {
	for _, ipv4 := range []string{"127.0.0.1", "169.254.1.2", "0.0.0.0", "224.0.0.1"} {
		t.Run(ipv4, func(t *testing.T) {
			report := describeInterfaces([]net.Interface{{Index: 2}}, nil, func(net.Interface) ([]net.Addr, error) {
				return []net.Addr{&net.IPAddr{IP: net.ParseIP(ipv4)}, &net.IPAddr{IP: net.ParseIP("2001:db8::1")}}, nil
			})
			presence := report["interfaces"].([]map[string]any)[0]["address_presence"].(map[string]bool)
			if !presence["ipv4"] || !presence["ipv6"] || !presence["unicast"] || presence["ipv4_unicast"] {
				t.Fatal("IPv6 unicast was incorrectly attributed to IPv4")
			}
		})
	}
}

func TestNetworkFactsBoundEachDimensionAndRejectUnknownValues(t *testing.T) {
	ifaces := make([]net.Interface, 17)
	calls := 0
	report := describeInterfaces(ifaces, nil, func(net.Interface) ([]net.Addr, error) {
		calls++
		addresses := make([]net.Addr, 17)
		for i := 0; i < 16; i++ {
			addresses[i] = &net.IPAddr{IP: net.ParseIP("127.0.0.1")}
		}
		addresses[16] = &net.IPAddr{IP: net.ParseIP("192.0.2.77")}
		return addresses, nil
	})
	entries := report["interfaces"].([]map[string]any)
	if calls != 16 || len(entries) != 16 || report["interfaces_truncated"] != true {
		t.Fatal("interface bound not enforced")
	}
	for _, entry := range entries {
		if entry["addresses_truncated"] != true || entry["address_presence"].(map[string]bool)["unicast"] {
			t.Fatal("address bound or explicit truncation missing")
		}
	}
	report = describeInterfaces(ifaces[:1], nil, func(net.Interface) ([]net.Addr, error) { return []net.Addr{(*net.IPAddr)(nil)}, nil })
	if report["interfaces"].([]map[string]any)[0]["unrecognized_address"] != true {
		t.Fatal("unknown address treated as observed absence")
	}
	report = describeInterfaces(nil, errors.New("SECRET"), func(net.Interface) ([]net.Addr, error) { t.Fatal("queried after enumeration failure"); return nil, nil })
	if report["status"] != "execution_error" || report["interfaces"] != nil {
		t.Fatal("failed enumeration treated as an empty successful list")
	}
}
