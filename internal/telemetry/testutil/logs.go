// Package testutil helps tests check what is logged.
package testutil

import (
	"bytes"
	"log/slog"
	"testing"
)

// CaptureLogs returns what is logged from here to the end of the test.
func CaptureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}
