package advslog

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

// logWithSource passes a JSON logger recording source positions to log and
// returns the line it wrote.
func logWithSource(t *testing.T, log func(l *slog.Logger)) string {
	t.Helper()

	var buf bytes.Buffer
	log(slog.New(jsonHandler(&buf, true, Level)))

	return buf.String()
}

// loggedSource returns the top-level source of a JSON log line.
func loggedSource(t *testing.T, line string) slog.Source {
	t.Helper()

	var rec struct {
		Source slog.Source `json:"source"`
	}
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("%v in %s", err, line)
	}

	return rec.Source
}

func TestSourceFileIsBaseName(t *testing.T) {
	out := logWithSource(t, func(l *slog.Logger) { l.Info("msg") })

	if got := loggedSource(t, out).File; got != "source_test.go" {
		t.Errorf("got file %q, expected source_test.go", got)
	}
}

func TestSourceFunctionHasNoImportPath(t *testing.T) {
	out := logWithSource(t, func(l *slog.Logger) { l.Info("msg") })

	const want = "go-adv-slog.TestSourceFunctionHasNoImportPath.func1"
	if got := loggedSource(t, out).Function; got != want {
		t.Errorf("got function %q, expected %q", got, want)
	}
}

// The position of the log call must give way to a source given by the caller
// instead of producing a second "source" key.
func TestSourceGivenByCaller(t *testing.T) {
	given := slog.Any(slog.SourceKey, &slog.Source{Function: "pkg.Origin", File: "origin.go", Line: 7})

	for name, log := range map[string]func(l *slog.Logger){
		"root logger":    func(l *slog.Logger) { l.Info("msg", given) },
		"derived logger": func(l *slog.Logger) { l.With("k", "v").Info("msg", given) },
	} {
		t.Run(name, func(t *testing.T) {
			out := logWithSource(t, log)

			if n := strings.Count(out, `"source":`); n != 1 {
				t.Fatalf("got %d source keys, expected 1: %s", n, out)
			}
			if got := loggedSource(t, out); got.File != "origin.go" {
				t.Errorf("got source %+v, expected the given one", got)
			}
		})
	}
}

// Inside a group a "source" attr is a field of that group: it does not clash
// with the position of the log call, which stays at the top level.
func TestSourceAttrInGroup(t *testing.T) {
	out := logWithSource(t, func(l *slog.Logger) {
		l.WithGroup("payment").Info("msg", "source", "card")
	})

	if got := loggedSource(t, out).File; got != "source_test.go" {
		t.Errorf("got file %q, expected source_test.go: %s", got, out)
	}
}
