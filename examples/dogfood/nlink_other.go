// SPDX-License-Identifier: Apache-2.0

//go:build !unix

package main

import "os"

// linkCount cannot be read here, so an existing report file is refused.
func linkCount(os.FileInfo) uint64 { return 0 }
