// SPDX-FileCopyrightText: 2025 Tobias Böhm <code@aibor.de>
//
// SPDX-License-Identifier: GPL-3.0-or-later

// Package main provides the main virtrun entry point.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/aibor/virtrun/internal/cmd"
)

func run() int {
	ctx, cancel := signal.NotifyContext(
		context.Background(),
		syscall.SIGABRT,
		syscall.SIGINT,
		syscall.SIGTERM,
		syscall.SIGQUIT,
		syscall.SIGHUP,
	)
	defer cancel()

	// Broken stdout or stderr must not terminate the process, e.g. when
	// piping the output into 'head'. The qemu command handles a broken
	// connection by discarding remaining output. Ignoring SIGPIPE makes
	// the affected writes return an EPIPE error instead of raising the
	// fatal signal. Note that ignored signals are inherited by child
	// processes, so QEMU runs with SIGPIPE ignored, too.
	signal.Ignore(syscall.SIGPIPE)

	return cmd.Run(ctx, os.Args, cmd.IO{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
}

func main() {
	os.Exit(run())
}
