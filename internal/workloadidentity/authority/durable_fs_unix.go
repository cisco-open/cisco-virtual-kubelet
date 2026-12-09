// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package authority

import (
	"os"
	"syscall"
)

func privateOwned(info os.FileInfo, mode os.FileMode) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm() == mode &&
		info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == 0 && (!info.Mode().IsRegular() || stat.Nlink == 1)
}
func noFollowFlag() int { return syscall.O_NOFOLLOW }
