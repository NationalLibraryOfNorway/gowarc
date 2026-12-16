//go:build !windows && !linux

// Copyright 2026 National Library of Norway.
// SPDX-License-Identifier: Apache-2.0

package gowarc

func moveExclusive(from, to string) (bool, error) {
	return linkExclusive(from, to)
}
