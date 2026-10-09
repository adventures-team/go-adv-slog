package advslog

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

// colorSamples are the records logged by TestInitTestColorVisual: one per
// level, the custom TRACE included, with a few attribute shapes. Together they
// show every color tint uses — faint time and keys, green INF, yellow WRN,
// red ERR — and the custom levels rendered by name. TestInitTestColorPTY logs
// the same records in a child process running on a pseudo-terminal and
// compares what the terminal receives with what the handler emitted.
var colorSamples = []struct {
	level slog.Level
	msg   string
	args  []any
}{
	{LevelTrace, "entering handler", []any{"handler", "GetUser"}},
	{slog.LevelDebug, "cache miss", []any{"key", "user:42", "took", 1500 * time.Microsecond}},
	{slog.LevelInfo, "request processed", []any{"status", 200, "user", "alice"}},
	{slog.LevelWarn, "slow query", []any{slog.Group("db", "query", "select 1", "rows", 0)}},
	{slog.LevelError, "connection failed", []any{"error", "connection refused", "attempt", 3}},
}

// logColorSamples logs every sample through l, in order.
func logColorSamples(l *slog.Logger) {
	for _, s := range colorSamples {
		l.Log(context.Background(), s.level, s.msg, s.args...)
	}
}

// TestInitTestColorVisual is the eyeball test for InitTest's console output.
// Run it in a terminal:
//
//	go test -v -run TestInitTestColorVisual .
//
// The lines it logs must come out in color unless NO_COLOR is set in the
// environment — which the test deliberately leaves as it is, so that the
// output is exactly what the developer gets from any test calling InitTest.
// It asserts nothing; TestInitTestColorPTY checks the same output byte by
// byte. On Go 1.27.0 and 1.27.1 the escape sequences arrive mangled (see
// TestInitTestColorPTY); Go 1.26, 1.27.2 and later render them correctly.
func TestInitTestColorVisual(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	logColorSamples(InitTest(t))
}
