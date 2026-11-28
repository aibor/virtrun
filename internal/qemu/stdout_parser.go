// SPDX-FileCopyrightText: 2025 Tobias Böhm <code@aibor.de>
//
// SPDX-License-Identifier: GPL-3.0-or-later

package qemu

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
)

var (
	panicRE = regexp.MustCompile(`^\[[0-9. ]+\] Kernel panic - not syncing: `)
	oomRE   = regexp.MustCompile(`^\[[0-9. ]+\] Out of memory: `)
)

// ExitCodeParser parses the given string and returns the exit code found in the
// input or an error if the input does not contain the expected string or
// parsing fails otherwise.
type ExitCodeParser func(line []byte) (int, bool)

// stdoutParser provides a parser that parses stdout from the guest.
//
// It detects kernel panics, OOM messages, and most importantly the exit code
// communicated by the guest via stdout. The processor stops when the src is
// closed. After use, the result can be retrieved by calling [Parser.Err]. It
// returns a [CommandError] with the Guest flag set if either an error is
// detected or the guest communicated a non-zero exit code.
type stdoutParser struct {
	ExitCodeParser

	Verbose bool

	exitCodeFound bool
	exitCode      int
	err           error
}

// Copy reads from the given reader which is expected to be output from a
// guest's standard output, parses it, and passes it on to dst. A failing dst
// aborts the copy. Callers that must tolerate consumers going away can wrap
// dst in a [discardWriter].
//
// Once done [stdoutParser.Result] can be called to retrieve the result.
func (p *stdoutParser) Copy(dst io.Writer, src io.Reader) (int64, error) {
	var written int64

	scanner := bufio.NewScanner(src)

	for scanner.Scan() {
		data := scanner.Bytes()
		if !p.parseLine(data) {
			continue
		}

		data = append(data, '\n')

		n, err := dst.Write(data)

		written += int64(n)

		if err != nil {
			return written, fmt.Errorf("print: %w", err)
		}
	}

	if p.err == nil && !p.exitCodeFound {
		p.err = ErrGuestNoExitCodeFound
	}

	err := scanner.Err()
	if err != nil {
		return written, fmt.Errorf("scan: %w", err)
	}

	return written, nil
}

// Result returns the exitcode and any error found in the guest's output.
//
// It is only valid to call after [stdoutParser.Copy] ran and terminated
// successfully.
func (p *stdoutParser) Result() (int, error) {
	return p.exitCode, p.err
}

// parseLine interprets the given line and returns true if it should be written.
func (p *stdoutParser) parseLine(line []byte) bool {
	// Parse the output. Keep going after a match has been found, so
	// the following lines are printed as well and enhance the context
	// information in case of kernel error messages.
	switch {
	case oomRE.Match(line):
		p.err = ErrGuestOom
		return true
	case panicRE.Match(line):
		p.err = ErrGuestPanic
		return true
	case !p.exitCodeFound:
		p.exitCode, p.exitCodeFound = p.ExitCodeParser(line)
		if p.exitCode != 0 {
			p.err = ErrGuestNonZeroExitCode
		}
	}

	// Skip line printing once the guest exit code has been found unless the
	// verbose flag is set.
	return !p.exitCodeFound || p.Verbose
}
