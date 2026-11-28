// SPDX-FileCopyrightText: 2024 Tobias Böhm <code@aibor.de>
//
// SPDX-License-Identifier: GPL-3.0-or-later

package qemu

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/goleak"
)

// ArgumentValueAssertionFunc returns an [assert.ComparisonAssertionFunc] that
// can be used to assert the value of the Argument with the given name.
func ArgumentValueAssertionFunc(
	name string,
	assertion assert.ComparisonAssertionFunc,
) assert.ComparisonAssertionFunc {
	return func(tt assert.TestingT, s, contains any, msgAndArgs ...any) bool {
		args, ok := s.([]Argument)
		if !ok {
			tt.Errorf("argument should be []Argument")
			return false
		}

		for _, arg := range args {
			if name != arg.name {
				continue
			}

			return assertion(tt, arg.value, contains, msgAndArgs...)
		}

		tt.Errorf("Argument %s not found", name)

		return false
	}
}

func TestNewCommand(t *testing.T) {
	exitCodeScan := func(_ []byte) (int, bool) { return 0, true }

	tests := []struct {
		name      string
		spec      CommandSpec
		expected  *Command
		assertErr require.ErrorAssertionFunc
	}{
		{
			name: "invalid",
			assertErr: func(t require.TestingT, err error, _ ...any) {
				require.ErrorIs(t, err, &ArgumentError{})
			},
		},
		{
			name: "with consoles",
			spec: CommandSpec{
				Executable:         "test",
				TransportType:      TransportTypeISA,
				AdditionalConsoles: []string{"one"},
				NoKVM:              true,
				Verbose:            true,
			},
			expected: &Command{
				name: "test",
				args: []string{
					"-kernel",
					"-initrd",
					"-device", "virtio-serial-pci,max_ports=3",
					"-serial", "stdio",
					"-chardev", "file,id=stdout,path=/proc/self/fd/3",
					"-serial", "chardev:stdout",
					"-chardev", "file,id=con1,path=one",
					"-serial", "chardev:con1",
					"-display", "none",
					"-monitor", "none",
					"-no-reboot",
					"-nodefaults",
					"-no-user-config",
					"-append",
					"console=ttyS0",
					"panic=-1",
					"mitigations=off",
					"initcall_blacklist=ahci_pci_driver_init",
					"debug",
				},
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScan,
					Verbose:        true,
				},
			},
			assertErr: require.NoError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual, err := NewCommand(tt.spec, exitCodeScan)
			tt.assertErr(t, err)

			if tt.expected != nil {
				assert.Equal(t, tt.expected.String(), actual.String())

				// Hack: Compare string representations because functions can
				// not compared. The string representation has the address of
				// the function which is sufficient for our test case.
				assert.Equal(t, fmt.Sprintf("%v", tt.expected.stdoutParser),
					fmt.Sprintf("%v", actual.stdoutParser))
			}
		})
	}
}

func TestCommand_Run(t *testing.T) {
	tests := []struct {
		name           string
		cmd            Command
		expectedStdout []string
		expectedStderr []string
		assertErr      require.ErrorAssertionFunc
	}{
		{
			name: "just success",
			cmd: Command{
				name: "echo",
				args: []string{exitCode(0)},
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScanner,
				},
			},
			assertErr: require.NoError,
		},
		{
			name: "success with stderr",
			cmd: Command{
				name: "echo",
				args: []string{"some\n" + exitCode(0)},
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScanner,
				},
			},
			expectedStderr: []string{"some\n"},
			assertErr:      require.NoError,
		},
		{
			name: "success with stdout and stderr",
			cmd: Command{
				name: "sh",
				args: []string{
					"-c",
					"echo foo >&3;" +
						"echo fail >&2;" +
						"echo some;" +
						"echo " + exitCode(0),
				},
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScanner,
				},
			},
			expectedStdout: []string{"foo\n"},
			expectedStderr: []string{"some\n", "fail\n"},
			assertErr:      require.NoError,
		},
		{
			name: "large output",
			cmd: Command{
				name: "sh",
				args: []string{
					"-c",
					fmt.Sprintf(
						"seq 1 %d | awk '{print \"line \" $1}' >&3; echo %s",
						100000, exitCode(0),
					),
				},
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScanner,
				},
			},
			expectedStdout: func() []string {
				expected := make([]string, 100000)
				for idx := range expected {
					expected[idx] = fmt.Sprintf("line %d\n", idx+1)
				}

				return expected
			}(),
			assertErr: require.NoError,
		},
		{
			name: "missing exit code",
			cmd: Command{
				name: "sh",
				args: []string{"-c", "echo foo >&3; echo exit"},
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScanner,
				},
			},
			expectedStdout: []string{"foo\n"},
			expectedStderr: []string{"exit\n"},
			assertErr: func(t require.TestingT, err error, args ...any) {
				require.ErrorIs(t, err, ErrGuestNoExitCodeFound, args...)
			},
		},
		{
			name: "fail with consoles",
			cmd: Command{
				name: "sh",
				args: []string{
					"-c",
					"echo foo >&3; echo " + exitCode(42),
				},
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScanner,
				},
			},
			expectedStdout: []string{"foo\n"},
			assertErr: func(t require.TestingT, err error, args ...any) {
				var cmdErr *CommandError
				require.ErrorAs(t, err, &cmdErr, args...)
				assert.Equal(t, 42, cmdErr.ExitCode, args...)
				assert.Equal(t, ErrGuestNonZeroExitCode, cmdErr.Err, args...)
			},
		},
		{
			name: "start error",
			cmd: Command{
				name: "nonexistingprogramthatdoesnotexistanywhere",
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScanner,
				},
			},
			assertErr: func(t require.TestingT, err error, args ...any) {
				require.NotErrorIs(t, err, &CommandError{}, args...)
				require.Error(t, err, args...)
			},
		},
		{
			name: "cmd error",
			cmd: Command{
				name: "sh",
				args: []string{"-c", "exit 3"},
				stdoutParser: stdoutParser{
					ExitCodeParser: exitCodeScanner,
				},
			},
			assertErr: func(t require.TestingT, err error, args ...any) {
				var cmdErr *CommandError
				require.ErrorAs(t, err, &cmdErr, args...)
				assert.Equal(t, 3, cmdErr.ExitCode, args...)
				assert.Error(t, cmdErr.Err)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer goleak.VerifyNone(t)

			stdoutFile, err := os.CreateTemp(t.TempDir(), "stdout")
			require.NoError(t, err)
			t.Cleanup(func() { _ = stdoutFile.Close() })

			stderrFile, err := os.CreateTemp(t.TempDir(), "stderr")
			require.NoError(t, err)
			t.Cleanup(func() { _ = stderrFile.Close() })

			err = tt.cmd.Run(t.Context(), nil, stdoutFile, stderrFile)
			tt.assertErr(t, err)

			assertLines(t, stdoutFile, tt.expectedStdout, "stdout")
			assertLines(t, stderrFile, tt.expectedStderr, "stderr")
		})
	}
}

func TestCommand_RunStdoutConsumerGone(t *testing.T) {
	defer goleak.VerifyNone(t)

	readFile, writeFile, err := os.Pipe()
	require.NoError(t, err)

	// The consumer is gone before the command even starts.
	require.NoError(t, readFile.Close())
	t.Cleanup(func() { _ = writeFile.Close() })

	stderrFile, err := os.CreateTemp(t.TempDir(), "stderr")
	require.NoError(t, err)
	t.Cleanup(func() { _ = stderrFile.Close() })

	cmd := Command{
		name: "sh",
		args: []string{
			"-c",
			"echo foo >&3; sleep 1; echo " + exitCode(0),
		},
		stdoutParser: stdoutParser{
			ExitCodeParser: exitCodeScanner,
		},
	}

	err = cmd.Run(t.Context(), nil, writeFile, stderrFile)
	require.NoError(t, err)
}

// TestCommand_RunStdoutBreakableSuccess verifies that a stdout connection
// that does not break does not affect a successful command run.
func TestCommand_RunStdoutBreakableSuccess(t *testing.T) {
	defer goleak.VerifyNone(t)

	readFile, writeFile, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = readFile.Close()
		_ = writeFile.Close()
	})

	stderrFile, err := os.CreateTemp(t.TempDir(), "stderr")
	require.NoError(t, err)
	t.Cleanup(func() { _ = stderrFile.Close() })

	cmd := Command{
		name: "sh",
		args: []string{
			"-c",
			"echo foo >&3; echo " + exitCode(0),
		},
		stdoutParser: stdoutParser{
			ExitCodeParser: exitCodeScanner,
		},
	}

	err = cmd.Run(t.Context(), nil, writeFile, stderrFile)
	require.NoError(t, err)
}

func TestCommand_RunStdoutForwardComplete(t *testing.T) {
	defer goleak.VerifyNone(t)

	const size = 1 << 20

	readFile, writeFile, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = readFile.Close()
		_ = writeFile.Close()
	})

	var buf bytes.Buffer

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)

		_, _ = io.Copy(&buf, readFile)
	}()

	stderrFile, err := os.CreateTemp(t.TempDir(), "stderr")
	require.NoError(t, err)
	t.Cleanup(func() { _ = stderrFile.Close() })

	cmd := Command{
		name: "sh",
		args: []string{
			"-c",
			fmt.Sprintf("head -c %d /dev/zero >&3; echo %s", size, exitCode(0)),
		},
		stdoutParser: stdoutParser{
			ExitCodeParser: exitCodeScanner,
		},
	}

	err = cmd.Run(t.Context(), nil, writeFile, stderrFile)
	require.NoError(t, err)

	// Callers may close the consumer right after Run returned.
	require.NoError(t, writeFile.Close())

	<-readDone

	// Compare lengths and content separately to keep failure messages
	// renderable for large outputs.
	assert.Equal(t, size, buf.Len(), "forwarded output size")
	assert.True(t, bytes.Equal(buf.Bytes(), make([]byte, size)),
		"forwarded output content")
}

func assertLines(t *testing.T, file *os.File, expected []string, args ...any) {
	t.Helper()

	_, err := file.Seek(0, 0)
	require.NoError(t, err, args...)

	output, err := io.ReadAll(file)
	require.NoError(t, err, args...)

	stdoutLines := slices.Collect(strings.Lines(string(output)))
	if assert.Len(t, stdoutLines, len(expected), args...) {
		assert.ElementsMatch(t, expected, stdoutLines, args...)
	}
}
