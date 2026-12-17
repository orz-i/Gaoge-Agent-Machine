//go:build !windows

package main

import "io"

func detachOwnConsole(stdout, stderr *io.Writer) {}
