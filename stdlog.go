package advslog

import (
	"context"
	"log"
	"log/slog"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// OnlineConf keys of the standard-log settings, relative to the [WithConfig]
// subtree. The last one is not named "level" on purpose: the per-package walk
// would read "/stdlog/level" as an override for a package called stdlog.
const (
	stdLogDisableKey  = "/stdlog/disable_level_inference"
	stdLogPrefixesKey = "/stdlog/level_prefixes"
	stdLogLevelKey    = "/stdlog/default_level"
)

// defaultStdLogLevel is the level of standard-log messages without a level
// prefix, the same INFO the log/slog bridge uses.
const defaultStdLogLevel = slog.LevelInfo

var defaultLevelPrefixes = map[string]slog.Level{
	"[TRACE]":   LevelTrace,
	"TRACE:":    LevelTrace,
	"[DEBUG]":   slog.LevelDebug,
	"DEBUG:":    slog.LevelDebug,
	"[INFO]":    slog.LevelInfo,
	"INFO:":     slog.LevelInfo,
	"[WARN]":    slog.LevelWarn,
	"WARN:":     slog.LevelWarn,
	"[WARNING]": slog.LevelWarn,
	"WARNING:":  slog.LevelWarn,
	"[ERROR]":   slog.LevelError,
	"ERROR:":    slog.LevelError,
	"[ERR]":     slog.LevelError,
	"ERR:":      slog.LevelError,
	"[FATAL]":   LevelFatal,
	"FATAL:":    LevelFatal,
	"[PANIC]":   LevelPanic,
	"PANIC:":    LevelPanic,
}

// DefaultLevelPrefixes returns the level prefixes [Init] and [InitTest]
// infer standard-log levels from unless [WithLevelPrefixes] says otherwise:
//
//	[TRACE]  TRACE:                        LevelTrace
//	[DEBUG]  DEBUG:                        slog.LevelDebug
//	[INFO]   INFO:                         slog.LevelInfo
//	[WARN]   WARN:   [WARNING]  WARNING:   slog.LevelWarn
//	[ERROR]  ERROR:  [ERR]      ERR:       slog.LevelError
//	[FATAL]  FATAL:                        LevelFatal
//	[PANIC]  PANIC:                        LevelPanic
//
// Matching is ASCII case-insensitive, so "Error:" and "error:" are covered
// as well, and the delimiter is part of the prefix: "ERROR:" does not match
// "ERRORS: 3".
//
// Every call returns a fresh copy: programs may modify it freely, typically
// to add prefixes of their own before passing it to [WithLevelPrefixes]. The
// defaults themselves cannot be changed.
func DefaultLevelPrefixes() map[string]slog.Level {
	out := make(map[string]slog.Level, len(defaultLevelPrefixes))
	for p, l := range defaultLevelPrefixes {
		out[p] = l
	}

	return out
}

// stdLogSettings is the immutable configuration of the standard-log bridge,
// swapped atomically when it changes (see [levelState.rebuildStdLog]).
type stdLogSettings struct {
	disabled     bool
	prefixes     *levelPrefixes
	defaultLevel slog.Level
}

// stdLogSettings builds the bridge configuration from the options: the base
// that OnlineConf, when configured, adjusts at runtime.
func (o options) stdLogSettings() *stdLogSettings {
	prefixes := defaultLevelPrefixes
	if o.levelPrefixesSet {
		prefixes = o.levelPrefixes
	}

	level := defaultStdLogLevel
	if o.stdLogLevel != nil {
		level = *o.stdLogLevel
	}

	return &stdLogSettings{
		disabled:     o.disableLevelInference,
		prefixes:     newLevelPrefixes(prefixes),
		defaultLevel: level,
	}
}

// infer returns the level and the message of a standard-log line: the level
// of the prefix the message starts with, the prefix and the spaces after it
// removed, or the default level and the message as is. The standard logger's
// own prefix (log.SetPrefix) is skipped for matching and kept in the message.
func (s *stdLogSettings) infer(msg string) (slog.Level, string) {
	if s.disabled {
		return s.defaultLevel, msg
	}

	own := log.Prefix()
	if !strings.HasPrefix(msg, own) {
		own = ""
	}

	if level, rest, ok := s.prefixes.match(msg[len(own):]); ok {
		return level, own + rest
	}

	return s.defaultLevel, msg
}

// prefixEntry is one level prefix of the table.
type prefixEntry struct {
	prefix string
	level  slog.Level
}

// levelPrefixes is the table [stdLogSettings.infer] consults: the entries
// bucketed by the lower-cased first byte of the prefix, each bucket longest
// first so that an entry may be a proper prefix of another. Most messages
// start with a byte owning no bucket and are classified by one index.
type levelPrefixes struct {
	buckets [256][]prefixEntry
}

// newLevelPrefixes compiles the table. An invalid prefix — empty, or ending
// in a letter or digit, which would match the start of a longer word — is
// skipped with a warning; the rest of the table stays usable.
func newLevelPrefixes(prefixes map[string]slog.Level) *levelPrefixes {
	t := &levelPrefixes{}

	for prefix, level := range prefixes {
		if !validLevelPrefix(prefix) {
			slog.Warn("advslog: invalid level prefix, it must end in a delimiter such as ':' or ']'", "prefix", prefix)

			continue
		}

		first := lowerASCII(prefix[0])
		t.buckets[first] = append(t.buckets[first], prefixEntry{prefix: prefix, level: level})
	}

	for _, bucket := range t.buckets {
		sort.Slice(bucket, func(i, j int) bool {
			if len(bucket[i].prefix) != len(bucket[j].prefix) {
				return len(bucket[i].prefix) > len(bucket[j].prefix)
			}

			return bucket[i].prefix < bucket[j].prefix
		})
	}

	return t
}

// validLevelPrefix reports whether prefix is non-empty and ends in a byte that
// is neither a letter nor a digit.
func validLevelPrefix(prefix string) bool {
	if prefix == "" {
		return false
	}

	last := prefix[len(prefix)-1]
	letter := 'a' <= last && last <= 'z' || 'A' <= last && last <= 'Z'
	digit := '0' <= last && last <= '9'

	return !letter && !digit
}

// match looks the start of msg up in the table and returns the level and the
// message without the prefix and the spaces and tabs following it.
func (t *levelPrefixes) match(msg string) (slog.Level, string, bool) {
	if msg == "" {
		return 0, "", false
	}

	for _, e := range t.buckets[lowerASCII(msg[0])] {
		if len(msg) >= len(e.prefix) && equalFoldASCII(msg[:len(e.prefix)], e.prefix) {
			return e.level, strings.TrimLeft(msg[len(e.prefix):], " \t"), true
		}
	}

	return 0, "", false
}

func lowerASCII(b byte) byte {
	if 'A' <= b && b <= 'Z' {
		return b + 'a' - 'A'
	}

	return b
}

// equalFoldASCII reports whether a and b, of equal length, are the same bytes
// up to ASCII case.
func equalFoldASCII(a, b string) bool {
	for i := range len(a) {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}

	return true
}

// stdLogWriter is the output of the standard log package after [Init] or
// [InitTest]: the bridge from log.Print* to the advslog handler, replacing
// the one [slog.SetDefault] installs, with level inference and the caller's
// PC on every record.
type stdLogWriter struct {
	h        slog.Handler
	settings *atomic.Pointer[stdLogSettings]
}

// installStdLog routes the standard log package into h. slog.SetDefault has
// already cleared the flags, so a Write carries exactly one message.
func installStdLog(h slog.Handler, settings *atomic.Pointer[stdLogSettings]) {
	log.SetOutput(&stdLogWriter{h: h, settings: settings})
	log.SetFlags(0)
}

// Write turns one standard-log line into a record. The standard logger
// serializes its writes, so no locking is needed here.
func (w *stdLogWriter) Write(p []byte) (int, error) {
	level, msg := w.settings.Load().infer(strings.TrimSuffix(string(p), "\n"))

	ctx := context.Background()
	if !w.h.Enabled(ctx, level) {
		return len(p), nil
	}

	// the caller of the log.Print* function: skip runtime.Callers, Write,
	// (*log.Logger).output and the log.Print* function itself, the layout
	// slog's own bridge relies on
	var pcs [1]uintptr

	runtime.Callers(4, pcs[:])

	return len(p), w.h.Handle(ctx, slog.NewRecord(time.Now(), level, msg, pcs[0]))
}

// rebuildStdLog re-reads the standard-log keys into a new settings value:
// the base from the options, adjusted by every key present. An invalid value
// keeps what the previous settings had for it.
func (s *levelState) rebuildStdLog() {
	prev := s.stdLog.Load()
	next := &stdLogSettings{
		disabled:     s.stdLogBase.disabled,
		prefixes:     s.stdLogBase.prefixes,
		defaultLevel: s.stdLogBase.defaultLevel,
	}

	// the program's choice cannot be overridden from OnlineConf
	if str, ok := s.cfg.GetStringIfExists(stdLogDisableKey); ok && onlineConfBool(str) {
		next.disabled = true
	}

	var prefixes map[string]string

	switch found, err := s.cfg.GetStruct(stdLogPrefixesKey, &prefixes); {
	case err != nil:
		slog.Warn("advslog: invalid level prefixes in config, keeping the previous table", Err(err))

		next.prefixes = prev.prefixes
	case found:
		next.prefixes = newLevelPrefixes(parseLevelPrefixes(prefixes))
	}

	if str, ok := s.cfg.GetStringIfExists(stdLogLevelKey); ok {
		if level, err := ParseLevel(str); err == nil {
			next.defaultLevel = level
		} else {
			slog.Warn("advslog: invalid standard-log default level in config", "value", str, Err(err))

			next.defaultLevel = prev.defaultLevel
		}
	}

	s.stdLog.Store(next)
}

// parseLevelPrefixes converts the configured prefix → level-name object,
// skipping entries whose level does not parse (with a warning).
func parseLevelPrefixes(prefixes map[string]string) map[string]slog.Level {
	out := make(map[string]slog.Level, len(prefixes))

	for prefix, name := range prefixes {
		level, err := ParseLevel(name)
		if err != nil {
			slog.Warn("advslog: invalid level in config level prefixes", "prefix", prefix, "value", name, Err(err))

			continue
		}

		out[prefix] = level
	}

	return out
}

// onlineConfBool applies the OnlineConf boolean convention: an empty value or
// "0" is false, anything else is true.
func onlineConfBool(s string) bool {
	return s != "" && s != "0"
}
