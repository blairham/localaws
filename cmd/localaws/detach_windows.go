// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package main

import "os/exec"

func detachProcess(*exec.Cmd) {}
