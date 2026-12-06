// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build lab

package transport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// This opt-in feasibility probe only inventories the device. It cannot install,
// execute, restart or reconfigure applications. Credentials arrive on stdin;
// only allowlisted facts are persisted, never complete CLI responses/run options.
func TestLabSPIFFEFeasibilityInventory(t *testing.T) {
	if os.Getenv("CVK_RUN_SPIFFE_FEASIBILITY_LAB") != "1" {
		t.Fatal("explicit feasibility opt-in and connection JSON on stdin are required")
	}
	var input struct{ Address, Username, Password, KnownHostsFile, OutputFile string }
	decoder := json.NewDecoder(io.LimitReader(os.Stdin, 64*1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || input.Address == "" || input.Username == "" || input.Password == "" || input.KnownHostsFile == "" || input.OutputFile == "" {
		t.Fatal("invalid or incomplete connection configuration")
	}
	verify, err := knownhosts.New(input.KnownHostsFile)
	if err != nil {
		t.Fatal("cannot load pre-existing SSH trust")
	}
	fingerprint := ""
	cfg := sshCLIConfig{Address: input.Address, Username: input.Username, Password: input.Password, Timeout: 20 * time.Second,
		HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			if err := verify(hostname, remote, key); err != nil {
				return err
			}
			fingerprint = ssh.FingerprintSHA256(key)
			return nil
		},
	}
	commands := []string{"show version", "show inventory", "show iox", "show app-hosting infra", "show app-hosting resource", "show app-hosting list"}
	results, err := runShowCommandsViaSSH(cfg, commands)
	if err != nil {
		t.Fatal("verified SSH inventory failed; no device output retained")
	}
	report := map[string]any{"observed_at_utc": time.Now().UTC().Format(time.RFC3339), "scope": "read-only IOS XE CLI inventory; no workload attestation or credential isolation test", "ssh_host_key": fingerprint}
	facts := map[string]any{}
	var apps []string
	appPattern := regexp.MustCompile(`^([A-Za-z0-9_.-]{1,128})\s+(RUNNING|STOPPED|DEPLOYED|ACTIVATED|INSTALLING|ERROR|FAILED)\s*$`)
	for _, result := range results {
		if result.Err != "" {
			facts[result.Command] = map[string]any{"status": "unavailable_or_rejected"}
			continue
		}
		selected := []string{}
		patterns := map[string]string{
			"show version":              `^Cisco IOS XE Software, Version [A-Za-z0-9(). _-]+$`,
			"show inventory":            `PID:\s*([A-Za-z0-9_-]+)\s*,\s*VID:`,
			"show iox":                  `^(?:IOx service|Dockerd|Libvirtd|Dockerd|CAF|HA|App Manager|IOx Infrastructure)(?:[A-Za-z0-9 ()/._-]*):\s*(?:Running|Not Running|Stopped|Enabled|Disabled)[A-Za-z0-9 ()/._-]*$`,
			"show app-hosting infra":    `^(?:IOx|CAF|HA|App Manager|Libvirtd|Dockerd|Docker|Linux|App signature)[A-Za-z0-9 ()./_:-]*$`,
			"show app-hosting resource": `^(?:CPU|VCPU|Memory|Storage space|Disk|Total|Available|Count)[A-Za-z0-9 ()/.:_-]*$`,
		}
		if pattern := patterns[result.Command]; pattern != "" {
			re := regexp.MustCompile(pattern)
			for _, line := range strings.Split(result.Output, "\n") {
				line = strings.TrimSpace(line)
				if match := re.FindStringSubmatch(line); len(match) > 0 {
					if result.Command == "show inventory" {
						selected = append(selected, "PID: "+match[1])
					} else {
						selected = append(selected, match[0])
					}
				}
			}
			facts[result.Command] = map[string]any{"status": "completed", "selected_facts": selected}
		}
		if result.Command == "show app-hosting list" {
			states := map[string]int{}
			header := regexp.MustCompile(`(?i)App\s+id\s+State`).MatchString(result.Output)
			unknown := 0
			row := regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}\s+[A-Z_]{2,32}$`)
			for _, line := range strings.Split(result.Output, "\n") {
				if m := appPattern.FindStringSubmatch(strings.TrimSpace(line)); len(m) == 3 {
					apps = append(apps, m[1])
					states[m[2]]++
				} else if row.MatchString(strings.TrimSpace(line)) {
					unknown++
				}
			}
			status := "completed"
			if !header || unknown > 0 {
				status = "unrecognized_or_partial_inventory"
			}
			facts[result.Command] = map[string]any{"status": status, "parsed_application_count": len(apps), "states": states, "header_recognized": header, "unknown_state_rows": unknown}
		}
	}
	var details []map[string]any
	if len(apps) > 16 {
		t.Fatal("inventory exceeds bounded detail probe")
	}
	for _, app := range apps {
		result, err := runShowCommandsViaSSH(cfg, []string{"show app-hosting detail appid " + app})
		if err != nil || len(result) != 1 || result[0].Err != "" {
			details = append(details, map[string]any{"status": "unavailable"})
			continue
		}
		body := result[0].Output
		digest := sha256.Sum256([]byte(app))
		detail := map[string]any{"app_reference_sha256_prefix": hex.EncodeToString(digest[:])[:12], "status": "completed",
			"reported_shared_host_data_path": strings.Contains(body, "iox_host_data_share"),
			"reported_docker_socket_path":    strings.Contains(body, "docker.sock"),
			"reported_privileged_option":     strings.Contains(body, "--privileged"),
			"reported_host_pid_option":       strings.Contains(body, "--pid=host") || strings.Contains(body, "--pid host"),
			"note":                           "Text hints only: neither presence nor absence proves effective mounts, privileges or isolation"}
		re := regexp.MustCompile(`(?m)^\s*(?:App state|Application Type|Type|CPU|Memory|Docker version|IOx version)\s*:\s*([A-Za-z0-9 .()/_-]{1,128})\s*$`)
		var selected []string
		for _, line := range re.FindAllString(body, -1) {
			selected = append(selected, strings.TrimSpace(line))
		}
		detail["selected_facts"] = selected
		details = append(details, detail)
	}
	report["commands"], report["applications"] = facts, details
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil || os.WriteFile(input.OutputFile, append(encoded, '\n'), 0o600) != nil {
		t.Fatal("cannot write sanitized inventory")
	}
	t.Log("verified SSH inventory complete; only selected facts retained; device configuration and applications unchanged")
}
