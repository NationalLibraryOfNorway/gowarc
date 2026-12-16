// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"os"

	"golang.org/x/sys/unix"
)

func moveExclusive(from, to string) (bool, error) {
	err := unix.Renameat2(unix.AT_FDCWD, from, unix.AT_FDCWD, to, unix.RENAME_NOREPLACE)
	switch err {
	case nil:
		return true, nil
	case unix.ENOSYS, unix.EINVAL, unix.EOPNOTSUPP:
		// Older kernels and some filesystems lack RENAME_NOREPLACE.
		return linkExclusive(from, to)
	default:
		return false, &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
}
