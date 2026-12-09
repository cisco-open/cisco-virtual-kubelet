// Copyright © 2026 Cisco Systems Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package authority

import "os"

// Only Unix ownership and local filesystem locking are qualified in this slice.
func privateOwned(os.FileInfo, os.FileMode) bool { return false }
func noFollowFlag() int                          { return 0 }
