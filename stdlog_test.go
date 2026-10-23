package advslog

import (
	"bytes"
	"context"
	"io"
	stdlog "log"
	"log/slog"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// captureHandler records every record it receives.
type captureHandler struct{ records []slog.Record }

func (*captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, r slog.Record) error {
	h.records = append(h.records, r)

	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureHandler) WithGroup(string) slog.Handler      { return h }

// saveStdLog restores the standard logger's output, flags and prefix after
// the test: every test here, and Init/InitTest, rewire it.
func saveStdLog(t *testing.T) {
	t.Helper()

	out, flags, prefix := stdlog.Writer(), stdlog.Flags(), stdlog.Prefix()
	t.Cleanup(func() {
		stdlog.SetOutput(out)
		stdlog.SetFlags(flags)
		stdlog.SetPrefix(prefix)
	})
}

// installCapture routes the standard logger into a capturing handler with the
// given settings.
func installCapture(t *testing.T, s *stdLogSettings) *captureHandler {
	t.Helper()
	saveStdLog(t)

	h := &captureHandler{}
	ptr := new(atomic.Pointer[stdLogSettings])
	ptr.Store(s)
	installStdLog(h, ptr)

	return h
}

func settingsWith(opts ...Option) *stdLogSettings {
	return applyOptions(opts).stdLogSettings()
}

// only returns the single record captured, failing the test otherwise.
func only(t *testing.T, h *captureHandler) slog.Record {
	t.Helper()

	if len(h.records) != 1 {
		t.Fatalf("got %d records, expected 1", len(h.records))
	}

	return h.records[0]
}

func TestLevelPrefixesMatch(t *testing.T) {
	table := newLevelPrefixes(defaultLevelPrefixes)

	tests := []struct {
		msg   string
		level slog.Level
		rest  string
		ok    bool
	}{
		{"ERROR: boom", slog.LevelError, "boom", true},
		{"Error: boom", slog.LevelError, "boom", true},
		{"error: boom", slog.LevelError, "boom", true},
		{"[ERROR] boom", slog.LevelError, "boom", true},
		{"[err] boom", slog.LevelError, "boom", true},
		{"ERR: boom", slog.LevelError, "boom", true},
		{"[Warning] slow", slog.LevelWarn, "slow", true},
		{"WARNING:slow", slog.LevelWarn, "slow", true},
		{"[WARN]\t \tslow", slog.LevelWarn, "slow", true},
		{"[WARN]", slog.LevelWarn, "", true},
		{"INFO: up", slog.LevelInfo, "up", true},
		{"DEBUG: x=1", slog.LevelDebug, "x=1", true},
		{"[TRACE] enter", LevelTrace, "enter", true},
		{"FATAL: gone", LevelFatal, "gone", true},
		{"[panic] gone", LevelPanic, "gone", true},
		{"ERROR: a\nb", slog.LevelError, "a\nb", true}, // only the first line is examined
		{"[ERR]: x", slog.LevelError, ": x", true},     // the colon after a bracket stays
		{"ERRORS: 3", 0, "", false},
		{"Error reading file", 0, "", false},
		{"errors.New", 0, "", false},
		{"plain message", 0, "", false},
		{"", 0, "", false},
		{"E", 0, "", false},
	}

	for _, tt := range tests {
		level, rest, ok := table.match(tt.msg)
		if ok != tt.ok || (ok && (level != tt.level || rest != tt.rest)) {
			t.Errorf("match(%q) = %v, %q, %v; expected %v, %q, %v", tt.msg, level, rest, ok, tt.level, tt.rest, tt.ok)
		}
	}
}

func TestLevelPrefixesLongestFirst(t *testing.T) {
	table := newLevelPrefixes(map[string]slog.Level{
		"E:":   slog.LevelInfo,
		"E:E:": slog.LevelError,
	})

	level, rest, ok := table.match("e:e: nested")
	if !ok || level != slog.LevelError || rest != "nested" {
		t.Errorf("match = %v, %q, %v; expected the longer prefix to win", level, rest, ok)
	}

	level, rest, ok = table.match("E: short")
	if !ok || level != slog.LevelInfo || rest != "short" {
		t.Errorf("match = %v, %q, %v; expected the shorter prefix", level, rest, ok)
	}
}

func TestLevelPrefixesValidation(t *testing.T) {
	var warnBuf bytes.Buffer

	prev := slog.Default()
	slog.SetDefault(slog.New(jsonHandler(&warnBuf, false, Level)))

	defer slog.SetDefault(prev)

	table := newLevelPrefixes(map[string]slog.Level{
		"":       slog.LevelError, // empty
		"ERROR":  slog.LevelError, // bare word
		"WARN1":  slog.LevelWarn,  // ends in a digit
		"E!":     slog.LevelError, // fine: any non-alphanumeric delimiter
		"[warn]": slog.LevelWarn,
	})

	if _, _, ok := table.match("ERROR reading"); ok {
		t.Error("a bare-word prefix was accepted")
	}

	if level, rest, ok := table.match("e! boom"); !ok || level != slog.LevelError || rest != "boom" {
		t.Errorf("match(e! boom) = %v, %q, %v", level, rest, ok)
	}

	if level, _, ok := table.match("[WARN] x"); !ok || level != slog.LevelWarn {
		t.Errorf("match([WARN] x) = %v, %v", level, ok)
	}

	if n := strings.Count(warnBuf.String(), "invalid level prefix"); n != 3 {
		t.Errorf("got %d warnings, expected 3: %s", n, warnBuf.String())
	}
}

func TestDefaultLevelPrefixesCopy(t *testing.T) {
	m := DefaultLevelPrefixes()
	m["CUSTOM:"] = slog.LevelError

	if _, ok := defaultLevelPrefixes["CUSTOM:"]; ok {
		t.Error("the returned map aliases the defaults")
	}

	if len(m) != len(defaultLevelPrefixes)+1 {
		t.Errorf("got %d prefixes, expected %d", len(m), len(defaultLevelPrefixes)+1)
	}
}

func TestStdLogBridge(t *testing.T) {
	h := installCapture(t, settingsWith())

	stdlog.Printf("ERROR: boom %d", 42)
	stdlog.Print("plain line")
	stdlog.Println("[warn] retrying")
	stdlog.Print("ERROR: a\nb")

	if len(h.records) != 4 {
		t.Fatalf("got %d records, expected 4", len(h.records))
	}

	want := []struct {
		level slog.Level
		msg   string
	}{
		{slog.LevelError, "boom 42"},
		{slog.LevelInfo, "plain line"},
		{slog.LevelWarn, "retrying"},
		{slog.LevelError, "a\nb"},
	}

	for i, w := range want {
		if r := h.records[i]; r.Level != w.level || r.Message != w.msg {
			t.Errorf("record %d = %v %q, expected %v %q", i, r.Level, r.Message, w.level, w.msg)
		}
	}

	// the records are attributed to the caller of log.Print*
	for i, r := range h.records {
		frame, _ := runtime.CallersFrames([]uintptr{r.PC}).Next()
		if !strings.HasSuffix(frame.Function, ".TestStdLogBridge") {
			t.Errorf("record %d attributed to %q, expected this test", i, frame.Function)
		}
	}
}

func TestStdLogBridgeOwnPrefix(t *testing.T) {
	h := installCapture(t, settingsWith())
	stdlog.SetPrefix("[app] ")

	stdlog.Print("ERROR: boom")
	stdlog.Print("plain")

	if len(h.records) != 2 {
		t.Fatalf("got %d records, expected 2", len(h.records))
	}

	if r := h.records[0]; r.Level != slog.LevelError || r.Message != "[app] boom" {
		t.Errorf("record = %v %q, expected ERROR with the logger's own prefix kept", r.Level, r.Message)
	}

	if r := h.records[1]; r.Level != slog.LevelInfo || r.Message != "[app] plain" {
		t.Errorf("record = %v %q", r.Level, r.Message)
	}
}

func TestStdLogBridgeDisabled(t *testing.T) {
	h := installCapture(t, settingsWith(DisableLevelInference()))

	stdlog.Print("ERROR: boom")

	if r := only(t, h); r.Level != slog.LevelInfo || r.Message != "ERROR: boom" {
		t.Errorf("record = %v %q, expected INFO and the untouched message", r.Level, r.Message)
	}
}

func TestStdLogBridgeOptions(t *testing.T) {
	h := installCapture(t, settingsWith(
		WithStdLogLevel(slog.LevelDebug),
		WithLevelPrefixes(map[string]slog.Level{"E!": slog.LevelError}),
	))

	stdlog.Print("E! boom")
	stdlog.Print("ERROR: not a prefix any more")
	stdlog.Print("plain")

	if len(h.records) != 3 {
		t.Fatalf("got %d records, expected 3", len(h.records))
	}

	if r := h.records[0]; r.Level != slog.LevelError || r.Message != "boom" {
		t.Errorf("record 0 = %v %q", r.Level, r.Message)
	}

	for i := 1; i < 3; i++ {
		if r := h.records[i]; r.Level != slog.LevelDebug {
			t.Errorf("record %d = %v, expected the DEBUG default level", i, r.Level)
		}
	}
}

func TestStdLogBridgeEnabledCheck(t *testing.T) {
	saveStdLog(t)
	saveLevel(t)
	t.Setenv("NO_COLOR", "1")

	prev := slog.Default()
	defer slog.SetDefault(prev)

	// InitTest installs the bridge; the sink filters at Level
	rec := &tbRecorder{}
	InitTest(rec, WithLevel(slog.LevelWarn))

	stdlog.Print("quiet info")
	stdlog.Print("ERROR: loud")

	if len(rec.lines) != 1 || !strings.Contains(rec.lines[0], "ERR loud") {
		t.Errorf("expected exactly the ERR line, got %q", rec.lines)
	}
}

func TestStdLogBridgePerPackageLevel(t *testing.T) {
	saveStdLog(t)
	saveLevel(t)

	// this package is restricted to error while the default stays info
	f := newFakeConfig(map[string]string{
		"/level":                 "info",
		"/" + testPkg + "/level": "error",
	})

	var buf bytes.Buffer

	h, stdLog := buildHandler(&buf, false, options{config: f})
	installStdLog(h, stdLog)

	stdlog.Print("info from this package")
	stdlog.Print("ERROR: from this package")

	if strings.Contains(buf.String(), "info from this package") {
		t.Errorf("the per-package override did not apply to a standard-log record: %s", buf.String())
	}

	if !strings.Contains(buf.String(), `"level":"ERROR","msg":"from this package"`) {
		t.Errorf("error record missing: %s", buf.String())
	}
}

func TestStdLogConfig(t *testing.T) {
	st, f := newTestLevelState(t, map[string]string{"/level": "trace"})

	// capture the warnings of rebuild; slog.SetDefault re-routes the standard
	// logger, so this must precede the bridge installation below
	var warnBuf bytes.Buffer

	prev := slog.Default()
	slog.SetDefault(slog.New(jsonHandler(&warnBuf, false, Level)))

	defer slog.SetDefault(prev)

	h := &captureHandler{}
	saveStdLog(t)
	installStdLog(h, &st.stdLog)

	log := func(msg string) slog.Record {
		t.Helper()

		h.records = nil
		stdlog.Print(msg)

		return only(t, h)
	}

	if r := log("ERROR: defaults"); r.Level != slog.LevelError || r.Message != "defaults" {
		t.Errorf("defaults: %v %q", r.Level, r.Message)
	}

	// the switch
	f.set(stdLogDisableKey, "1")
	st.rebuild()

	if r := log("ERROR: disabled"); r.Level != slog.LevelInfo || r.Message != "ERROR: disabled" {
		t.Errorf("disabled: %v %q", r.Level, r.Message)
	}

	f.set(stdLogDisableKey, "0")
	st.rebuild()

	if r := log("ERROR: enabled again"); r.Level != slog.LevelError {
		t.Errorf("enabled again: %v", r.Level)
	}

	// a replacement table and the default level
	f.set(stdLogPrefixesKey, `{"E!": "error", "W!": "warn"}`)
	f.set(stdLogLevelKey, "debug")
	st.rebuild()

	if r := log("W! replaced"); r.Level != slog.LevelWarn || r.Message != "replaced" {
		t.Errorf("replaced table: %v %q", r.Level, r.Message)
	}

	if r := log("ERROR: gone from the table"); r.Level != slog.LevelDebug {
		t.Errorf("default level: %v, expected DEBUG", r.Level)
	}

	// invalid values keep the previous settings
	f.set(stdLogPrefixesKey, `{"E!": "loud"}`) // a bad level inside is skipped
	f.set(stdLogLevelKey, "verbose")
	st.rebuild()

	if r := log("E! skipped"); r.Level != slog.LevelDebug || r.Message != "E! skipped" {
		t.Errorf("bad level entry: %v %q, expected the entry dropped and DEBUG kept", r.Level, r.Message)
	}

	f.set(stdLogPrefixesKey, `not json`) // the whole value is rejected: previous table
	st.rebuild()

	if r := log("E! previous"); r.Level != slog.LevelDebug || r.Message != "E! previous" {
		t.Errorf("bad JSON: %v %q", r.Level, r.Message)
	}

	for _, want := range []string{"invalid level in config level prefixes", "invalid standard-log default level", "invalid level prefixes in config"} {
		if !strings.Contains(warnBuf.String(), want) {
			t.Errorf("warning %q missing: %s", want, warnBuf.String())
		}
	}

	// deleted keys revert to the options
	delete(f.values, stdLogPrefixesKey)
	delete(f.values, stdLogLevelKey)
	st.rebuild()

	if r := log("ERROR: defaults again"); r.Level != slog.LevelError || r.Message != "defaults again" {
		t.Errorf("after deletion: %v %q", r.Level, r.Message)
	}

	if r := log("plain"); r.Level != slog.LevelInfo {
		t.Errorf("after deletion: %v, expected INFO", r.Level)
	}
}

func TestStdLogConfigCannotEnable(t *testing.T) {
	saveStdLog(t)
	saveLevel(t)

	f := newFakeConfig(map[string]string{stdLogDisableKey: "0"})
	base := settingsWith(DisableLevelInference())
	st := &levelState{cfg: f, stdLogBase: base}
	st.snapshot.Store(emptyLevelSnapshot)
	st.stdLog.Store(base)
	st.rebuild()

	h := &captureHandler{}
	installStdLog(h, &st.stdLog)

	stdlog.Print("ERROR: still off")

	if r := only(t, h); r.Level != slog.LevelInfo {
		t.Errorf("record = %v, expected the option's disable to win over the config", r.Level)
	}
}

func TestInitTestStdLog(t *testing.T) {
	saveStdLog(t)
	saveLevel(t)
	t.Setenv("NO_COLOR", "1")

	prev := slog.Default()
	defer slog.SetDefault(prev)

	rec := &tbRecorder{}
	InitTest(rec)

	stdlog.Print("WARNING: through InitTest")

	if len(rec.lines) != 1 || !strings.Contains(rec.lines[0], "WRN through InitTest") {
		t.Errorf("expected the WRN line, got %q", rec.lines)
	}
}

// noopHandler accepts every record and does nothing, isolating the cost of
// the bridge itself.
type noopHandler struct{}

func (noopHandler) Enabled(context.Context, slog.Level) bool  { return true }
func (noopHandler) Handle(context.Context, slog.Record) error { return nil }
func (noopHandler) WithAttrs([]slog.Attr) slog.Handler        { return noopHandler{} }
func (noopHandler) WithGroup(string) slog.Handler             { return noopHandler{} }

// benchStdLog measures log.Printf through the given bridge: slog's own when
// settings is nil, advslog's otherwise. The arguments are boxed once so that
// both sides pay the same formatting cost.
func benchStdLog(b *testing.B, h slog.Handler, s *stdLogSettings, msg string) {
	b.Helper()

	out, flags := stdlog.Writer(), stdlog.Flags()
	prev := slog.Default()
	b.Cleanup(func() {
		slog.SetDefault(prev)
		stdlog.SetOutput(out)
		stdlog.SetFlags(flags)
	})

	slog.SetDefault(slog.New(h)) // installs the log/slog bridge

	if s != nil {
		ptr := new(atomic.Pointer[stdLogSettings])
		ptr.Store(s)
		installStdLog(h, ptr) // replaces it with advslog's
	}

	args := []any{msg, 42}

	b.ReportAllocs()

	for b.Loop() {
		stdlog.Printf("%s %d", args...)
	}
}

func BenchmarkStdLogBridge(b *testing.B) {
	for _, h := range []struct {
		name    string
		handler slog.Handler
	}{
		{"noop handler", noopHandler{}},
		{"json handler", jsonHandler(io.Discard, false, Level)},
	} {
		b.Run(h.name, func(b *testing.B) {
			b.Run("slog bridge", func(b *testing.B) { benchStdLog(b, h.handler, nil, "plain message") })
			b.Run("unprefixed", func(b *testing.B) { benchStdLog(b, h.handler, settingsWith(), "plain message") })
			b.Run("prefixed", func(b *testing.B) { benchStdLog(b, h.handler, settingsWith(), "ERROR: message") })
			b.Run("disabled", func(b *testing.B) { benchStdLog(b, h.handler, settingsWith(DisableLevelInference()), "ERROR: message") })
		})
	}
}

func BenchmarkRuntimeCallers(b *testing.B) {
	var pcs [1]uintptr

	for b.Loop() {
		runtime.Callers(4, pcs[:])
	}
}

var _ io.Writer = (*stdLogWriter)(nil)
