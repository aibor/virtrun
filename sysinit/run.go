// SPDX-FileCopyrightText: 2024 Tobias Böhm <code@aibor.de>
//
// SPDX-License-Identifier: GPL-3.0-or-later

package sysinit

import (
	"fmt"
	"io"
	"log"
	"os"
)

// Func is a function run by [Run].
type Func func(*State) error

// Run is the entry point for an actual init system.
//
// It runs the given functions and ensures proper shutdown of the system. It
// never returns. It must be run as PID 1, otherwise it panics immediately.
//
// For proper communication with the virtrun host component /dev, /sys and /proc
// are mounted.
//
// The given [Func]s are run in the order given. They must not terminate the
// program (e.g. by [os.Exit]). Panics are recovered from and reported as
// errors. The first error stops all remaining functions, including the
// automatic cleanup and the exit code communication.
//
// After all functions ran successfully, cleanup functions registered via
// [State.Cleanup] run in reverse order. Finally, if an exit code was set via
// [State.SetExitCode], it is communicated to virtrun via a
// "VIRTRUN_EXIT_CODE: N" line written to stderr.
//
// A typical example would be:
//
//	Run(
//		[WithMountPoints]([SystemMountPoints]()),
//		[WithSymlinks]([DevSymlinks]()),
//		[WithInterfaceUp]("lo"),
//		[WithModules]("/lib/modules/*"),
//		[WithEnv]([EnvVars]{"PATH": "/data"}),
//		func(state *State) error {
//			// Optional additional custom setup functions.
//			return nil
//		},
//		func(state *State) error {
//			// Your actual main code. Communicate its exit code via
//			// [State.SetExitCode].
//			return nil
//		},
//	)
//
// Pay attention to the proper order: symlinks should be created after the
// dependent mounts.
func Run(funcs ...Func) {
	if !IsPidOne() {
		panic(ErrNotPidOne)
	}

	allFns := make([]Func, 0, 1+len(funcs))
	allFns = append(allFns, WithMountPoints(essentialMountPoints()))
	allFns = append(allFns, funcs...)

	run(os.Stderr, logError, allFns)

	err := Poweroff()
	if err != nil {
		logError(fmt.Errorf("poweroff: %w", err))
	}
}

func run(out io.Writer, errHandler func(error), funcs []Func) {
	state := new(State)

	funcs = append(funcs, cleanupFunc(errHandler), exitCodeFunc(out))

	err := runFuncs(state, funcs)
	if err != nil {
		errHandler(err)
	}
}

func runFuncs(state *State, funcs []Func) (err error) {
	defer func() {
		rec := recover()
		if rec == nil {
			return
		}

		if recoveredErr, ok := rec.(error); ok {
			err = fmt.Errorf("%w: %w", ErrPanic, recoveredErr)
		} else {
			err = fmt.Errorf("%w: %v", ErrPanic, rec)
		}
	}()

	for _, fn := range funcs {
		err := fn(state)
		if err != nil {
			return err
		}
	}

	return nil
}

func logError(err error) {
	if err != nil {
		log.Print("ERROR ", err.Error())
	}
}
