package leveltest

import (
	stdlog "log"
	"log/slog"
	"path/filepath"
	"testing"

	advslog "github.com/adventures-team/go-adv-slog"
	onlineconf "github.com/onlineconf/onlineconf-go/v2"
)

// The standard-log settings next to the levels: a replacement prefix table
// (a JSON object, which yaml2cdb writes as a 'j'-typed value when given as a
// string) and a DEBUG default for unprefixed lines, which the INFO level
// then drops.
const stdlogYAMLv1 = `
"": ["log"]
log:
  "": ["level", "stdlog"]
  level: info
  stdlog:
    "": ["default_level", "level_prefixes"]
    default_level: debug
    level_prefixes: '{"E!": "error", "W!": "warn"}'
`

// v2: the inference is switched off and the other keys are gone.
const stdlogYAMLv2 = `
"": ["log"]
log:
  "": ["level", "stdlog"]
  level: info
  stdlog:
    "": ["disable_level_inference"]
    disable_level_inference: "1"
`

func TestStdLogLiveUpdate(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	saveGlobals(t)

	out, flags := stdlog.Writer(), stdlog.Flags()
	t.Cleanup(func() {
		stdlog.SetOutput(out)
		stdlog.SetFlags(flags)
	})

	dir := moduleDir(t)
	module := filepath.Join(dir, "leveltest-stdlog.cdb")
	deploy(t, buildCDB(t, dir, "v1", stdlogYAMLv1), module)

	mod, err := onlineconf.OpenModule(module)
	if err != nil {
		t.Fatal(err)
	}

	rec := &recorder{}
	advslog.InitTest(rec, advslog.WithConfig(mod.Subtree("/log")))

	if advslog.Level.Level() != slog.LevelInfo {
		t.Fatalf("Level = %v, expected INFO from /log/level", advslog.Level.Level())
	}

	stdlog.Print("E! custom error v1")
	stdlog.Print("W! custom warn v1")
	stdlog.Print("ERROR: not in the table v1")
	stdlog.Print("plain v1")

	if !rec.contains("ERR custom error v1") || !rec.contains("WRN custom warn v1") {
		t.Errorf("records of the configured prefixes missing: %q", rec.lines)
	}

	// the default table is replaced, not extended, and unprefixed lines sit
	// at the configured DEBUG default, below the INFO level
	if rec.contains("not in the table v1") || rec.contains("plain v1") {
		t.Errorf("lines at the DEBUG default not dropped: %q", rec.lines)
	}

	// deploy v2: inference off, default level back to INFO
	deploy(t, buildCDB(t, dir, "v2", stdlogYAMLv2), module)
	waitFor(t, "the v2 standard-log settings", func() bool {
		stdlog.Print("probe v2")

		return rec.contains("INF probe v2")
	})

	stdlog.Print("E! kept as is v2")

	if !rec.contains("INF E! kept as is v2") {
		t.Errorf("expected the line at INFO with its prefix kept: %q", rec.lines)
	}
}
