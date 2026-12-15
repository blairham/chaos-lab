// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command chaos-lab runs chaos and integration scenarios against environments
// that other tools stand up.
package main

import (
	"os"

	"github.com/blairham/chaos-lab/command"
)

func main() { os.Exit(command.Run(os.Args[1:])) }
