// SPDX-FileCopyrightText: 2026 Tobias Böhm <code@aibor.de>
//
// SPDX-License-Identifier: GPL-3.0-or-later

package qemu

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// errWrite is returned by failAfterWriter for all writes but the first one.
var errWrite = errors.New("write error")

// failAfterWriter succeeds on the first write and fails on all following
// ones.
type failAfterWriter struct {
	writes int
}

func (w *failAfterWriter) Write(data []byte) (int, error) {
	w.writes++

	if w.writes > 1 {
		return 0, errWrite
	}

	return len(data), nil
}

func TestDiscardWriter(t *testing.T) {
	var (
		fails  int
		failed error
	)

	dst := &failAfterWriter{}

	writer := &discardWriter{
		dst: dst,
		onFail: func(err error) {
			fails++
			failed = err
		},
	}

	// All writes report success, even after the wrapped writer failed
	// once and their data is discarded.
	for _, data := range []string{"first", "second", "third"} {
		n, err := writer.Write([]byte(data))
		require.NoError(t, err)
		assert.Equal(t, len(data), n)
	}

	assert.Equal(t, 2, dst.writes, "underlying writes")
	assert.Equal(t, 1, fails, "onFail calls")
	require.ErrorIs(t, failed, errWrite, "onFail error")

	// A nil onFail must not cause a panic.
	writer = &discardWriter{dst: &failAfterWriter{}}

	n, err := writer.Write([]byte("first"))
	require.NoError(t, err)
	assert.Equal(t, 5, n)
}
