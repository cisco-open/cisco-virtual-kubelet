// Copyright 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func runtimeFacts() map[string]any {
	facts := map[string]any{"uid": os.Getuid(), "effective_uid": os.Geteuid(), "gid": os.Getgid(), "effective_gid": os.Getegid()}
	status, err := readBounded("/proc/self/status", 64*1024)
	facts["proc_status"] = category(err)
	if err == nil {
		for _, line := range strings.Split(string(status), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			switch fields[0] {
			case "CapEff:", "CapPrm:", "CapBnd:":
				value, err := strconv.ParseUint(fields[1], 16, 64)
				if err != nil {
					continue
				}
				flags := map[string]bool{}
				for bit, name := range map[uint]string{0: "chown", 1: "dac_override", 2: "dac_read_search", 6: "setgid", 7: "setuid", 8: "setpcap", 12: "net_admin", 13: "net_raw", 18: "sys_chroot", 19: "sys_ptrace", 21: "sys_admin", 27: "mknod", 31: "setfcap", 39: "bpf"} {
					flags[name] = value&(uint64(1)<<bit) != 0
				}
				facts[strings.ToLower(strings.TrimSuffix(fields[0], ":"))] = map[string]any{"any_set": value != 0, "selected_flags": flags}
			case "NoNewPrivs:", "Seccomp:":
				value, err := strconv.ParseUint(fields[1], 10, 8)
				if err == nil {
					facts[strings.TrimSuffix(fields[0], ":")] = value
				}
			}
		}
	}
	namespaces := map[string]any{}
	for _, name := range []string{"pid", "mnt", "user", "cgroup", "net", "ipc", "uts"} {
		link, err := os.Readlink("/proc/self/ns/" + name)
		entry := map[string]any{"status": category(err)}
		if err == nil {
			match := regexp.MustCompile(`^[a-z]+:\[([0-9]+)\]$`).FindStringSubmatch(link)
			if len(match) == 2 {
				entry["inode"] = match[1]
			} else {
				entry["status"] = "unrecognized"
			}
		}
		namespaces[name] = entry
	}
	facts["namespaces"] = namespaces
	cgroup, err := readBounded("/proc/self/cgroup", 64*1024)
	groupFacts := map[string]any{"status": category(err)}
	if err == nil {
		var entries []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(cgroup)), "\n") {
			fields := strings.SplitN(line, ":", 3)
			if len(fields) != 3 {
				continue
			}
			entries = append(entries, map[string]any{"unified_v2": fields[0] == "0" && fields[1] == "", "path_sha256": hash(fields[2]), "docker_path_hint": strings.Contains(fields[2], "docker"), "path_is_root": fields[2] == "/"})
		}
		groupFacts["entries"] = entries
		if len(entries) == 0 {
			groupFacts["status"] = "unrecognized"
		}
	}
	facts["cgroups"] = groupFacts
	return facts
}

func mountFacts(path string) map[string]any {
	data, err := readBounded("/proc/self/mountinfo", 1024*1024)
	if err != nil {
		return map[string]any{"status": category(err)}
	}
	return parseMountFacts(string(data), path)
}

func parseMountFacts(data, path string) map[string]any {
	result := map[string]any{"status": "unrecognized"}
	bestLength := -1
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		separator := -1
		for i := 6; i < len(fields); i++ {
			if fields[i] == "-" {
				separator = i
				break
			}
		}
		if separator < 0 || separator+3 >= len(fields) {
			continue
		}
		point := unescape.Replace(fields[4])
		if !filepath.IsAbs(point) || (point != "/" && path != point && !strings.HasPrefix(path, point+"/")) || len(point) <= bestLength {
			continue
		}
		mountID, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			continue
		}
		bestLength = len(point)
		flags := map[string]bool{}
		for _, candidate := range []string{"ro", "rw", "nosuid", "nodev", "noexec", "relatime"} {
			flags[candidate] = false
			for _, actual := range strings.Split(fields[5], ",") {
				if candidate == actual {
					flags[candidate] = true
				}
			}
		}
		kind := fields[separator+1]
		switch kind {
		case "ext4", "ext3", "ext2", "xfs", "tmpfs", "overlay", "btrfs", "proc", "sysfs", "cgroup", "cgroup2", "squashfs":
		default:
			kind = "other"
		}
		shared, slave := false, false
		for _, optional := range fields[6:separator] {
			shared = shared || strings.HasPrefix(optional, "shared:")
			slave = slave || strings.HasPrefix(optional, "master:")
		}
		result = map[string]any{"status": "observed", "mount_id": mountID, "filesystem": kind, "mount_flags": flags,
			"mountpoint_sha256": hash(point), "separate_from_root_mount": point != "/", "shared_propagation": shared, "slave_propagation": slave,
			"note": "Container mount metadata does not establish a host backing path or cross-container isolation"}
	}
	return result
}
