package advslog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"

	"golang.org/x/sys/unix"
)

// TestInitTestColorPTY checks the bytes a developer's terminal receives from
// TestInitTestColorVisual. It re-executes this test binary the way `go test
// -v` in a console does — a pseudo-terminal as its standard streams and
// controlling terminal, NO_COLOR absent from the environment — and compares
// the log lines read from the terminal with the handler's own rendering of
// the same records: every escape sequence must arrive well-formed and nothing
// may be added or dropped.
//
// Go 1.27.0 and 1.27.1 fail this test (go.dev/issue/81577): their testing
// package doubles every ESC in -test.v output (escapeMarkers in testing.go,
// the framing that go.dev/issue/62728 designed for -test.v=test2json, applied
// in plain -v mode too), so the terminal receives "\x1b\x1b[92mINF" where the
// handler wrote "\x1b[92mINF". Go 1.26, 1.27.2 and later pass.
func TestInitTestColorPTY(t *testing.T) {
	// the reference: the same records through the same handler in this
	// process, with color on (an empty NO_COLOR counts as unset)
	t.Setenv("NO_COLOR", "")

	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	old := Level.Level()
	Level.Set(LevelTrace)
	t.Cleanup(func() { Level.Set(old) })

	rec := &tbRecorder{}
	logColorSamples(InitTest(rec))

	if len(rec.lines) != len(colorSamples) {
		t.Fatalf("reference rendering: got %d lines for %d samples", len(rec.lines), len(colorSamples))
	}

	out := runOnPTY(t, "^TestInitTestColorVisual$")
	if !strings.Contains(out, "--- PASS: TestInitTestColorVisual") {
		t.Fatalf("the child test did not pass:\n%s", out)
	}

	// the log lines are the only ones with escape sequences; cut off the
	// indentation the testing framework puts in front of them
	var got []string

	for _, line := range strings.Split(out, "\n") {
		if i := strings.IndexByte(line, '\x1b'); i >= 0 {
			got = append(got, line[i:])
		}
	}

	if len(got) != len(rec.lines) {
		t.Fatalf("got %d colored lines, expected %d:\n%s", len(got), len(rec.lines), out)
	}

	for i, line := range got {
		if !checkEscapes(t, line) {
			continue
		}

		if normalizeTime(line) != normalizeTime(rec.lines[i]) {
			t.Errorf("line %d differs from the handler output\n got: %q\nwant: %q", i, line, rec.lines[i])
		}
	}
}

// runOnPTY re-executes this test binary with -test.v for the tests matching
// pattern, as `go test -v` in a console runs it: a pseudo-terminal is its
// standard input, output and error as well as its controlling terminal,
// NO_COLOR is not in its environment and TERM is pinned. It returns
// everything the terminal received, with the line discipline's \r\n turned
// back into \n.
func runOnPTY(t *testing.T, pattern string) string {
	t.Helper()

	ptm, pts := openPTY(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run="+pattern, "-test.v")
	cmd.Env = consoleEnv()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = pts, pts, pts
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}

	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the child test: %v", err)
	}

	// drain the terminal while the child runs: a full pty buffer would block it
	type result struct {
		data []byte
		err  error
	}

	done := make(chan result, 1)

	go func() {
		data, err := io.ReadAll(ptm)
		if errors.Is(err, syscall.EIO) { // Linux for "every pts handle is closed"
			err = nil
		}

		done <- result{data, err}
	}()

	waitErr := cmd.Wait()
	_ = pts.Close() // the child's handles died with it; ours was the last one

	res := <-done
	out := strings.ReplaceAll(string(res.data), "\r\n", "\n")

	if res.err != nil {
		t.Fatalf("reading the terminal: %v\n%s", res.err, out)
	}

	if waitErr != nil {
		t.Fatalf("child test: %v\n%s", waitErr, out)
	}

	return out
}

// openPTY opens a pseudo-terminal pair: ptm is the terminal emulator's end,
// pts the end handed to the child. The test is skipped where the kernel
// offers no pseudo-terminals (restricted sandboxes).
func openPTY(t *testing.T) (ptm, pts *os.File) {
	t.Helper()

	// O_NONBLOCK puts ptm under the runtime poller, so that Close interrupts
	// a pending Read instead of leaking the reader goroutine
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Skipf("no pseudo-terminal available: %v", err)
	}

	ptm = os.NewFile(uintptr(fd), "/dev/ptmx")
	t.Cleanup(func() { _ = ptm.Close() })

	// unlockpt(3) and ptsname(3)
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlocking the pseudo-terminal: %v", err)
	}

	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("getting the pseudo-terminal number: %v", err)
	}

	pts, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("opening the pseudo-terminal: %v", err)
	}

	t.Cleanup(func() { _ = pts.Close() })

	return ptm, pts
}

// consoleEnv is the environment of the simulated console session: this
// process's environment without NO_COLOR (an empty value would already count
// as unset, but the point is the variable's absence) and with TERM pinned to
// a common terminal, so that the result does not depend on the caller's
// (TERM=dumb under some IDEs).
func consoleEnv() []string {
	environ := os.Environ()
	env := make([]string, 0, len(environ)+1)

	for _, kv := range environ {
		if name, _, _ := strings.Cut(kv, "="); name != "NO_COLOR" && name != "TERM" {
			env = append(env, kv)
		}
	}

	return append(env, "TERM=xterm-256color")
}

// sgr matches one well-formed color escape sequence: ESC [ parameters m.
var sgr = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// clock matches the time as TestTimeFormat renders it.
var clock = regexp.MustCompile(`\d\d:\d\d:\d\d`)

// checkEscapes reports whether every control character in line belongs to a
// well-formed escape sequence. A stray ESC — left over from a doubled or
// truncated sequence — is what a mangled sequence looks like to a terminal.
func checkEscapes(t *testing.T, line string) bool {
	t.Helper()

	plain := sgr.ReplaceAllString(line, "")

	i := strings.IndexFunc(plain, unicode.IsControl)
	if i >= 0 {
		t.Errorf("control character %q outside escape sequences in %q", plain[i], line)
	}

	return i < 0
}

// normalizeTime replaces the timestamp, the only part of a line that differs
// between two renderings of the same record.
func normalizeTime(line string) string {
	return clock.ReplaceAllString(line, "hh:mm:ss")
}
