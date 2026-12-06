// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"os"
	"strconv"
	"strings"
)

func boundedProcessFile(path string, limit int64) ([]byte, string) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "unavailable"
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, "unavailable"
	}
	if int64(len(data)) > limit {
		return nil, "truncated"
	}
	return data, "ok"
}

// Only known nonsecret fields are returned. Invalid or absent fields remain
// unknown rather than being converted to a claim that privileges are absent.
func parseAgentStatus(data []byte) map[string]any {
	facts := map[string]any{"no_new_privileges": nil}
	caps := map[string]map[string]bool{}
	allowed := map[string]bool{"CapInh:": true, "CapPrm:": true, "CapEff:": true, "CapBnd:": true, "CapAmb:": true}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "NoNewPrivs:" && (fields[1] == "0" || fields[1] == "1") {
			facts["no_new_privileges"] = fields[1] == "1"
		}
		if len(fields) == 5 && fields[0] == "Uid:" {
			if uid, err := strconv.ParseUint(fields[1], 10, 32); err == nil {
				facts["uid"] = uid
			}
		}
		if len(fields) == 2 && allowed[fields[0]] && len(fields[1]) == 16 {
			value, err := strconv.ParseUint(fields[1], 16, 64)
			if err == nil {
				caps[strings.TrimSuffix(fields[0], ":")] = map[string]bool{"net_admin": value&(1<<12) != 0, "sys_ptrace": value&(1<<19) != 0, "sys_admin": value&(1<<21) != 0}
			}
		}
	}
	facts["capabilities"] = caps
	return facts
}

func agentExecutableFacts(path string) (bool, bool) {
	return path == "/spire-agent", strings.Contains(path, "rosetta") || strings.Contains(path, "qemu")
}

func agentCommandContainsExecutable(data []byte) bool {
	for _, arg := range strings.Split(string(data), "\x00") {
		if arg == "/spire-agent" {
			return true
		}
	}
	return false
}

func inspectAgent() map[string]any {
	status, readStatus := boundedProcessFile("/proc/1/status", 65536)
	facts := parseAgentStatus(status)
	facts["status_read"] = readStatus
	exe, err := os.Readlink("/proc/1/exe")
	facts["exe_read"] = "ok"
	if err != nil {
		facts["exe_read"] = "unavailable"
	}
	facts["executable_is_agent"], facts["executable_is_emulator"] = agentExecutableFacts(exe)
	cmdline, commandRead := boundedProcessFile("/proc/1/cmdline", 4096)
	facts["command_read"] = commandRead
	facts["command_contains_agent"] = agentCommandContainsExecutable(cmdline)
	return facts
}
