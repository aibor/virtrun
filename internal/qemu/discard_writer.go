// SPDX-FileCopyrightText: 2026 Tobias Böhm <code@aibor.de>
//
// SPDX-License-Identifier: GPL-3.0-or-later

package qemu

import (
	"io"
)

// discardWriter is an [io.Writer] that never fails. Writes are passed on to
// the wrapped writer until it fails once, e.g. because the consumer of the
// output went away. The failing writer is then replaced by [io.Discard], and
// all writes are reported as fully accepted, even if they are discarded.
//
// If set, onFail is called once with the error that made the wrapped writer
// fail. It can be used to log the event, cancel the run, or take other
// action.
//
// It is not safe for concurrent use.
type discardWriter struct {
	dst io.Writer

	// onFail is called when the wrapped writer fails. May be nil.
	onFail func(error)
}

func (w *discardWriter) Write(data []byte) (int, error) {
	numWritten, err := w.dst.Write(data)
	if err != nil {
		if w.onFail != nil {
			w.onFail(err)
		}

		w.dst = io.Discard

		return len(data), nil
	}

	return numWritten, nil
}
