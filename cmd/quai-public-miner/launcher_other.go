// SPDX-License-Identifier: GPL-3.0-only
//go:build !linux

package main

import "errors"

func dispatchLauncher(args []string) (bool, error) {
	if len(args) > 0 {
		switch args[0] {
		case "start", "stop", "status", "logs", "dashboard":
			return true, errors.New("managed operation is currently supported on Linux only")
		}
	}
	return false, nil
}

func awaitManagedStart() error { return nil }
