package advslog

import (
	"context"
	"log/slog"
	"strings"
)

// sourceHandler lets a record carry its own source: when the caller has given
// a [slog.SourceKey] attr, the position of the log call is left out instead of
// being written as a second "source" key.
type sourceHandler struct {
	next slog.Handler
}

func (h sourceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h sourceHandler) Handle(ctx context.Context, r slog.Record) error {
	if !hasSourceAttr(r) {
		return h.next.Handle(ctx, r)
	}

	// without a PC there is no position to write
	own := r
	own.PC = 0

	return h.next.Handle(ctx, own)
}

func (h sourceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return sourceHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup degrades to the wrapped handler: the attrs of further records go
// into the group, where a "source" does not clash with the top-level one.
func (h sourceHandler) WithGroup(name string) slog.Handler { return h.next.WithGroup(name) }

func hasSourceAttr(r slog.Record) bool {
	found := false

	r.Attrs(func(a slog.Attr) bool {
		found = a.Key == slog.SourceKey

		return !found
	})

	return found
}

// trimSource is a HandlerOptions.ReplaceAttr function reducing the source to
// what identifies the position at a glance, without the build directory and
// the import path:
//
//	/workdir/internal/broker/attempt/consumer.go -> consumer.go
//	example.com/svc/internal/broker/attempt.(*Consumer).Start -> attempt.(*Consumer).Start
func trimSource(groups []string, a slog.Attr) slog.Attr {
	if len(groups) != 0 || a.Key != slog.SourceKey {
		return a
	}

	if src, ok := a.Value.Any().(*slog.Source); ok && src != nil {
		// a copy: the source may belong to the caller
		a.Value = slog.AnyValue(&slog.Source{
			Function: afterLastSlash(src.Function),
			File:     afterLastSlash(src.File),
			Line:     src.Line,
		})
	}

	return a
}

func afterLastSlash(s string) string {
	return s[strings.LastIndexByte(s, '/')+1:]
}
