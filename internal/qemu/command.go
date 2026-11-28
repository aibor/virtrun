// SPDX-FileCopyrightText: 2025 Tobias Böhm <code@aibor.de>
//
// SPDX-License-Identifier: GPL-3.0-or-later

package qemu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/aibor/virtrun/internal/transport"
)

// Console 0 is stderr. Console 1 is stdout.
const reservedPipes = 2

// pumpGraceTime is the timeout that is allowed for slow output consumers to
// consume all output.
const pumpGraceTime = 5 * time.Second

// AdditionalConsolePath returns guest's path to the additional console with the
// given index.
func AdditionalConsolePath(idx int) string {
	return transport.PipePath(idx + reservedPipes)
}

// Command is single-use QEMU command.
type Command struct {
	name         string
	args         []string
	stdoutParser stdoutParser
}

// NewCommand builds the final [Command] with the given [CommandSpec].
func NewCommand(spec CommandSpec, exitParser ExitCodeParser) (*Command, error) {
	// Do some simple input validation to catch most obvious issues.
	err := spec.Validate()
	if err != nil {
		return nil, err
	}

	cmdArgs, err := BuildArgumentStrings(spec.arguments())
	if err != nil {
		return nil, err
	}

	cmd := &Command{
		name: spec.Executable,
		args: cmdArgs,
		stdoutParser: stdoutParser{
			ExitCodeParser: exitParser,
			Verbose:        spec.Verbose,
		},
	}

	return cmd, nil
}

// String prints the human readable string representation of the command.
func (c *Command) String() string {
	elems := append([]string{c.name}, c.args...)
	return strings.Join(elems, " ")
}

// Run the [Command] with the given [context.Context].
//
// Output processors are set up and the command is executed. Returns without
// error only if the guest system correctly communicated exit code 0. In any
// other case, an error is returned. If the QEMU command itself failed, a
// [CommandError] with the guest flag unset is returned. If the guest returned
// an error or failed, a [CommandError] with the guest flag set is returned.
//
// If stdout is a pipe or a socket, the guest's output is pumped through an
// internal pipe. If the consumer closes the connection early, the remaining
// output is discarded in order to avoid stalling guests. If output is
// consumed too slowly, the tail may be truncated: QEMU drops output that it
// has not forwarded once the guest system shuts down. The guest's real
// exit code is still returned.
//
// The output of the guest's error console, which is passed on to the
// stderr argument, is treated the same way.
//
// The caller is responsible for ensuring SIGPIPE is handled for real stdout and
// stderr and they return EPIPE if closed.
func (c *Command) Run( //nolint:cyclop,funlen
	ctx context.Context,
	stdin *os.File,
	stdout *os.File,
	stderr *os.File,
) error {
	//nolint:gosec // Input defined by NewCommand exclusively.
	cmd := exec.CommandContext(ctx, c.name, c.args...)

	// The default cancel function set by [exec.CommandContext] sends SIGKILL
	// to the process. This makes it impossible for QEMU to shutdown gracefully
	// which messes up terminal stdio and leaves the terminal in a broken state.
	cmd.Cancel = func() error {
		return cmd.Process.Signal(os.Interrupt)
	}

	var (
		guestStdout = stdout
		pumpSource  *os.File
		pumpDone    = make(chan struct{})
	)

	// The guest is supposed to use the first virtrun pipe as stdout for its
	// payload. Sockets need special handling as they can not be reopened via
	// procfs. Also, pipes and sockets may stop consuming stdout early and
	// cause QEMU to stall. Thus, ensure output from guest is drained to
	// prevent stalls.
	stat, err := stdout.Stat()
	if err != nil {
		return err //nolint:wrapcheck
	}

	if stat.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0 {
		pumpSource, guestStdout, err = os.Pipe()
		if err != nil {
			return fmt.Errorf("create stdout pipe: %w", err)
		}

		defer pumpSource.Close()
		defer guestStdout.Close()
	}

	cmd.ExtraFiles = append(cmd.ExtraFiles, guestStdout)

	cmd.Stdin = stdin
	cmd.Stderr = stderr

	// Limit the time the command waits until cleaning up after process
	// termination.
	cmd.WaitDelay = time.Second

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("stdout pipe: %w", err)
	}

	err = cmd.Start()
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}

	if pumpSource != nil {
		// Drop the parent's write end. Otherwise, the pump would not get
		// an EOF once QEMU is gone.
		_ = guestStdout.Close()

		stdoutSink := &discardWriter{
			dst:    stdout,
			onFail: logConsumerGone("stdout"),
		}

		go func() {
			defer close(pumpDone)

			_, _ = io.Copy(stdoutSink, pumpSource)
		}()
	}

	// The guest is supposed to only write errors and host communication like
	// the exit code into the default console. Thus, write the command's stdout
	// into stderr. Ensure output is drained to prevent stalls.
	stderrSink := &discardWriter{
		dst:    stderr,
		onFail: logConsumerGone("stderr"),
	}

	// The copy error is handled only after the command was waited for. This
	// way, the child process is always collected, and both failures can be
	// evaluated in context of each other.
	_, stdoutCopyErr := c.stdoutParser.Copy(stderrSink, stdoutPipe)

	// Unblock QEMU writing to its stdout in case the parser stopped reading
	// early.
	_ = stdoutPipe.Close()

	cmdErr := cmd.Wait()

	// The pump is done once QEMU is gone: its source gets an EOF, and its
	// writes never fail, since the sink discards on consumer failure. If
	// the context is canceled, do not wait for it: it may be stuck
	// writing to a consumer that stopped reading. Also, do not wait for
	// pump indefinitely.
	if pumpSource != nil {
		select {
		case <-pumpDone:
		case <-time.After(pumpGraceTime):
		case <-ctx.Done():
		}
	}

	// A stdout copy error is an unexpected failure. It takes precedence over
	// the guest outcome and any QEMU error.
	if stdoutCopyErr != nil {
		return stdoutCopyErr
	}

	// The guest communicates its exit code last. If it did, its outcome is
	// known and takes precedence over errors from waiting for the command.
	guestExitCode, err := c.stdoutParser.Result()
	if c.stdoutParser.exitCodeFound || cmdErr == nil {
		if err != nil {
			return &CommandError{
				Err:      err,
				Guest:    true,
				ExitCode: guestExitCode,
			}
		}

		return nil
	}

	if exitErr, ok := errors.AsType[*exec.ExitError](cmdErr); ok {
		return &CommandError{
			Err:      cmdErr,
			ExitCode: exitErr.ExitCode(),
		}
	}

	return fmt.Errorf("command: %w", cmdErr)
}

// logConsumerGone returns a [discardWriter] onFail callback that logs the
// failure of the named consumer.
func logConsumerGone(name string) func(error) {
	return func(err error) {
		slog.Warn(name+" consumer gone, discarding remaining output",
			slog.Any("error", err))
	}
}
