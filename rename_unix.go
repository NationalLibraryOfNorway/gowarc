//go:build !windows

// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

import (
	"errors"
	"os"
	"path/filepath"
)

// Link creates the final name atomically without replacing an existing file.
func linkExclusive(from, to string) (bool, error) {
	if err := os.Link(from, to); err != nil {
		return false, err
	}
	return true, os.Remove(from)
}

// publish reports whether the final name is visible even if cleanup or sync fails.
func publish(from, to string) (bool, error) {
	published, moveErr := moveExclusive(from, to)
	if !published {
		return false, moveErr
	}
	dir, err := os.Open(filepath.Dir(to))
	if err != nil {
		return true, errors.Join(moveErr, err)
	}
	return true, errors.Join(moveErr, dir.Sync(), dir.Close())
}
