package advslog

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"

	"github.com/lmittmann/tint"
	"golang.org/x/term"
)

// EnvGoLog names the environment variable specifying the log destination file
// for [Init]. Empty or unset means stderr.
const EnvGoLog = "GO_LOG"

// TestTimeFormat is the time format for terminal output ([Init] on a TTY and
// [InitTest]). It may be changed before the Init* call.
//
// JSON output always uses RFC 3339 with nanoseconds, the [slog.JSONHandler]
// default.
var TestTimeFormat = "15:04:05"

// Option configures [Init] and [InitTest].
type Option func(*options)

type options struct {
	addSource             bool
	ctxRouting            bool
	level                 *slog.Level
	config                Config
	disableLevelInference bool
	levelPrefixes         map[string]slog.Level
	levelPrefixesSet      bool
	stdLogLevel           *slog.Level
}

// applyOptions gathers the options and applies the [Level] change, shared by
// Init and InitTest.
func applyOptions(opts []Option) options {
	var o options
	for _, opt := range opts {
		opt(&o)
	}

	if o.level != nil {
		Level.Set(*o.level)
	}

	return o
}

// WithAddSource makes the handler record the source position of the log call
// (see [slog.HandlerOptions]).
//
// In JSON output the file is reduced to its base name and the function to the
// part after the last slash of its import path, so that lines carry neither
// the build directory nor the module path:
//
//	"source":{"function":"attempt.(*Consumer).Start.func2","file":"consumer.go","line":111}
//
// A record with a [slog.SourceKey] attr of its own keeps that one instead of
// the position of the log call.
func WithAddSource() Option {
	return func(o *options) { o.addSource = true }
}

// WithLevel sets the initial value of [Level].
func WithLevel(l slog.Level) Option {
	return func(o *options) { o.level = &l }
}

// WithConfig enables per-package log levels and the standard-log settings
// driven by OnlineConf through cfg — a *onlineconf.Module or, recommended, a
// *onlineconf.Subtree scoped to the service's logging section (a Module
// subscribes at the root, which OnlineConf notifies on every database
// update).
//
// Configuration layout, relative to cfg:
//
//	/level                            default level (drives [Level]; absent = keep current)
//	/<import-path>/level              override for one package, e.g.
//	                                  /github.com/adventures-team/go-adv-slog/reqlog/level
//	/stdlog/disable_level_inference   OnlineConf bool (empty or "0" is false): turns the
//	                                  level inference off, like [DisableLevelInference]
//	/stdlog/level_prefixes            JSON object {"ERROR:": "error", "[WARN]": "warn", ...}
//	                                  replacing the level prefixes in force
//	/stdlog/default_level             level of standard-log messages without a prefix,
//	                                  like [WithStdLogLevel]
//
// Level values are names accepted by [ParseLevel]. Changes apply on the fly
// via onlineconf-go subscriptions; the OnlineConf child_lists feature must be
// enabled for the module (subscriptions themselves already require it). An
// absent /stdlog key leaves the corresponding option in force; an invalid
// value is reported and keeps the previous one.
//
// A record belongs to the package whose code called the slog API, resolved
// from the record's PC — helpers logging on a caller's behalf own their
// records unless they stamp the caller's PC (as advslog's Fatal, LogPanic and
// Recover do). Handler Enabled reports at floor granularity —
// min(default, lowest override) — because it receives no caller information;
// the per-package decision happens when the record is handled. For expensive
// log arguments prefer [slog.LogValuer] values: records dropped by the
// per-package gate never resolve them.
func WithConfig(cfg Config) Option {
	return func(o *options) { o.config = cfg }
}

// WithContextRouting makes [Init] (and [InitTest]) wrap the handler so that
// records logged through the default logger's context-aware methods
// ([slog.InfoContext], [slog.Logger.Log], ...) are routed to the logger
// stored in the context by [NewContext], when there is one.
//
// This brings contextual logging to code that knows nothing about this
// package: an external library calling slog.InfoContext(ctx, ...) emits its
// record through the request's logger with all of the logger's accumulated
// attributes. In code you control, [Ctx] remains the preferred way to log
// contextually.
//
// Routing intentionally applies only at the root handler:
//
//   - Derived loggers (slog.Default().With(...)) log through their own plain
//     handler and are not routed. Re-routing them would silently drop the
//     attributes accumulated in the derived handler's state.
//   - Only the *Context call forms can be routed: slog.Info(...) carries no
//     context to extract a logger from.
//
// The record is forwarded to the context logger's handler as-is, preserving
// the source attribution, and Enabled consults that handler too, so the
// context logger's level gating applies. Routing is loop-safe: the extracted
// logger is not re-extracted even when its own handler chain contains the
// routing handler (e.g. when the bare default logger is stored in the
// context).
func WithContextRouting() Option {
	return func(o *options) { o.ctxRouting = true }
}

// DisableLevelInference turns the level inference of standard-log messages
// off: every message logged through the standard log package is recorded as
// is, at the level given by [WithStdLogLevel].
//
// With the inference on — the default — a message starting with one of the
// level prefixes ([DefaultLevelPrefixes] unless [WithLevelPrefixes] says
// otherwise), e.g. "ERROR: cannot open /proc/self/io" or "[WARN] retrying",
// is recorded at that level with the prefix and the spaces after it removed.
// Libraries that log through the standard log package have no other way to
// say how serious a line is; without the inference, all of them are INFO.
func DisableLevelInference() Option {
	return func(o *options) { o.disableLevelInference = true }
}

// WithLevelPrefixes replaces the level prefixes the standard-log level
// inference consults ([DefaultLevelPrefixes]) with prefixes. Matching is
// ASCII case-insensitive and the delimiter is part of the prefix: a prefix
// must end in a byte that is not a letter or digit, such as ":" or "]";
// others are skipped with a warning.
//
// To extend the defaults, amend the copy [DefaultLevelPrefixes] returns.
func WithLevelPrefixes(prefixes map[string]slog.Level) Option {
	return func(o *options) {
		o.levelPrefixes = prefixes
		o.levelPrefixesSet = true
	}
}

// WithStdLogLevel sets the level of standard-log messages that start with no
// level prefix (or of all of them under [DisableLevelInference]), INFO by
// default. It replaces [slog.SetLogLoggerLevel], which has no effect once
// Init or InitTest has routed the standard log package into advslog.
func WithStdLogLevel(l slog.Level) Option {
	return func(o *options) { o.stdLogLevel = &l }
}

var (
	initOnce      sync.Once
	defaultLogger *slog.Logger
)

// Init sets up the process-wide default logger and returns it.
//
// Logs go to the file named by the GO_LOG environment variable ([EnvGoLog]),
// stderr by default. If the destination is a terminal, output is colored and
// human-readable (honoring NO_COLOR, see https://no-color.org); otherwise it
// is JSON in the native log/slog format. Either way the level is controlled
// by the dynamic [Level] and the custom levels are rendered by name.
//
// The logger is installed with [slog.SetDefault] and it is what [Ctx] falls
// back to for contexts without a logger. The standard log package is routed
// into it as well: every log.Print* message becomes a record attributed to
// its caller, at the level its prefix says ("ERROR: ...", "[WARN] ...", see
// [DisableLevelInference] and [DefaultLevelPrefixes]) or at the level of
// [WithStdLogLevel] otherwise.
//
// Init runs once: subsequent calls return the logger created by the first
// one.
func Init(opts ...Option) *slog.Logger {
	initOnce.Do(func() {
		f := logFile()
		defaultLogger = setup(f, term.IsTerminal(int(f.Fd())), applyOptions(opts))
	})

	return defaultLogger
}

// TestingOutput is the subset of [testing.TB] needed by [InitTest]: the Output
// method of *testing.T, *testing.B and *testing.F. It is a separate interface
// so that importing advslog does not pull in the testing package.
type TestingOutput interface {
	Output() io.Writer
}

// InitTest sets up the default slog logger for use from tests and returns it:
// colored human-readable output (honoring NO_COLOR) with second-precision
// time ([TestTimeFormat]), written through tb.Output so that it interleaves
// correctly with the test output and is shown only for failing tests (unless
// -v is given).
//
// Every test running code that logs must call InitTest first, whatever
// logging library that code uses, so that no log line reaches stdout or
// stderr directly. This is the position of the Go maintainers, not a matter
// of preference: test output belongs in testing.TB.Log or testing.TB.Output.
// Output written past them is not attributed to its test, is printed for
// passing tests too, and since Go 1.27 is mangled by go test -json, which
// drops or misreads the control characters of its own framing in it (ESC
// among them, so any colored output). A report of that was closed as working
// as intended with exactly this advice: https://go.dev/issue/81592. Code that
// logs through a logger of its own rather than the default one must be given
// the returned logger, e.g. through [NewContext].
//
// Unlike [Init] it is not guarded by a once: call it from any test, even when
// some library has already called Init. It accepts the same options as Init
// and routes the standard log package the same way.
//
// For example:
//
//	func TestHandle(t *testing.T) {
//		logger := advslog.InitTest(t) // colored output through t.Output, shown for failures and with -v
//		logger.Info("fixture ready", "user", "alice")
//
//		// the code under test logs through the context it is given
//		handle(advslog.NewContext(t.Context(), logger.With("request_id", "test-1")))
//	}
func InitTest(tb TestingOutput, opts ...Option) *slog.Logger {
	return setup(tb.Output(), true, applyOptions(opts))
}

// setup builds the handler chain for w, installs it as the default logger
// and routes the standard log package into it, shared by Init and InitTest.
func setup(w io.Writer, isTerminal bool, o options) *slog.Logger {
	h, stdLog := buildHandler(w, isTerminal, o)
	l := slog.New(h)

	slog.SetDefault(l) // also points the log package at slog's own bridge
	installStdLog(h, stdLog)

	return l
}

// buildHandler assembles the handler chain: console or JSON output,
// optionally wrapped for per-package levels and context routing (routing
// outermost). It also returns the standard-log settings for the bridge,
// adjusted at runtime by the configuration when there is one.
func buildHandler(w io.Writer, isTerminal bool, o options) (slog.Handler, *atomic.Pointer[stdLogSettings]) {
	// with config active, levelHandler owns all gating and the sink must not
	// re-filter (an override may be more verbose than the default)
	sinkLevel := slog.Leveler(Level)
	if o.config != nil {
		sinkLevel = levelAll
	}

	var h slog.Handler
	if isTerminal {
		h = consoleHandler(w, o.addSource, sinkLevel)
	} else {
		h = jsonHandler(w, o.addSource, sinkLevel)
	}

	stdLog := new(atomic.Pointer[stdLogSettings])
	stdLog.Store(o.stdLogSettings())

	if o.config != nil {
		state := newLevelState(o.config, stdLog.Load())
		h = levelHandler{next: h, state: state}
		stdLog = &state.stdLog
	}

	if o.ctxRouting {
		h = routingHandler{next: h}
	}

	return h, stdLog
}

func jsonHandler(w io.Writer, addSource bool, level slog.Leveler) slog.Handler {
	opts := &slog.HandlerOptions{
		AddSource:   addSource,
		Level:       level,
		ReplaceAttr: replaceLevelName,
	}

	if !addSource {
		return slog.NewJSONHandler(w, opts)
	}

	opts.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
		return trimSource(groups, replaceLevelName(groups, a))
	}

	return sourceHandler{next: slog.NewJSONHandler(w, opts)}
}

func consoleHandler(w io.Writer, addSource bool, level slog.Leveler) slog.Handler {
	return tint.NewTextHandler(w, &tint.Options{
		AddSource:   addSource,
		Level:       level,
		TimeFormat:  TestTimeFormat,
		NoColor:     noColor(),
		ReplaceAttr: replaceLevelName,
	})
}

// noColor implements https://no-color.org: color is disabled when the
// NO_COLOR environment variable is present with a non-empty value.
func noColor() bool {
	return os.Getenv("NO_COLOR") != ""
}

func logFile() *os.File {
	name := os.Getenv(EnvGoLog)
	if name == "" {
		return os.Stderr
	}

	f, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0644) //nolint:gosec // the log file location comes from the environment by design
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1) //nolint:revive // an unusable log destination is fatal at startup by design
	}

	return f
}
