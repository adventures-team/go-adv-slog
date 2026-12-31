package reqlog_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	advslog "github.com/adventures-team/go-adv-slog"
	"github.com/adventures-team/go-adv-slog/reqlog"
)

const testAPIURL = "https://example.com/api/v1/test/none"

var testLogger = reqlog.NewOutgoingRequestLogger("Test API", []string{"pin", "access_token"}, nil)

func testCtx(buf *bytes.Buffer, level slog.Level) context.Context {
	logger := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: level}))

	return advslog.NewContext(context.Background(), logger)
}

func TestOutgoingRequestLogger(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelDebug)

	params := make(url.Values)
	params.Set("test", "hello world")
	params.Set("pin", "1111")

	reqLog := testLogger.LogRequest(ctx, http.MethodPost, testAPIURL, params)
	if reqLog == nil {
		t.Fatal("LogRequest returned nil with debug logging enabled")
	}

	out := buf.String()
	for _, want := range []string{
		`"msg":"Test API Request"`,
		`"method":"POST"`,
		`"url":"` + testAPIURL + `"`,
		`"pin":["*****"]`,        // masked
		`"test":["hello world"]`, // untouched
	} {
		if !strings.Contains(out, want) {
			t.Errorf("request: %s not found in %s", want, out)
		}
	}

	buf.Reset()
	reqLog.LogResponse(http.StatusOK, []byte(`{"status":"ok", "access_token":"13213sfsad34wrgt4reft34ewrg43r"}`), nil)

	out = buf.String()
	for _, want := range []string{
		`"msg":"Test API Response"`,
		`"level":"DEBUG"`,
		`"status":200`,
		`"duration":`,
		`"response":{"status":"ok","access_token":"13213s*****"}`, // raw JSON embedding, token masked (sjson drops the space when rewriting)
	} {
		if !strings.Contains(out, want) {
			t.Errorf("response: %s not found in %s", want, out)
		}
	}
}

func TestLogResponseError(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelDebug)

	params := make(url.Values)
	params.Set("pin", "1111")

	reqLog := testLogger.LogRequest(ctx, http.MethodGet, testAPIURL, params)
	buf.Reset()

	reqLog.LogResponse(http.StatusBadGateway, []byte(`{"status":"error"}`), errors.New("upstream failed"))

	out := buf.String()
	for _, want := range []string{
		`"level":"ERROR"`,
		`"error":"upstream failed"`,
		`"status":502`,
		// the record of an erroneous response repeats the request
		`"method":"GET"`,
		`"url":"` + testAPIURL + `"`,
		`"pin":["*****"]`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%s not found in %s", want, out)
		}
	}
}

func TestLogResponseSuccessOmitsRequest(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelDebug)

	reqLog := testLogger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
	buf.Reset()

	reqLog.LogResponse(http.StatusOK, []byte(`{}`), nil)

	// the request has its own record, a successful response does not repeat it
	out := buf.String()
	for _, unwanted := range []string{`"method"`, `"url"`, `"params"`} {
		if strings.Contains(out, unwanted) {
			t.Errorf("%s found in %s", unwanted, out)
		}
	}
}

func TestLogResponseBrokenJSON(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelDebug)

	reqLog := testLogger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
	buf.Reset()

	reqLog.LogResponse(http.StatusOK, []byte(`<html>not json</html>`), nil)

	if !strings.Contains(buf.String(), `"broken_response":"<html>not json</html>"`) {
		t.Errorf("broken_response not found in %s", buf.String())
	}
}

func TestLogRequestDebugDisabled(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelInfo) // debug disabled

	reqLog := testLogger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
	if reqLog == nil {
		t.Fatal("LogRequest returned nil with error logging enabled")
	}

	if buf.Len() != 0 {
		t.Errorf("LogRequest logged with debug disabled: %s", buf.String())
	}

	// a successful response is a debug record as well
	reqLog.LogResponse(http.StatusOK, []byte(`{}`), nil)

	if buf.Len() != 0 {
		t.Errorf("LogResponse logged a successful response with debug disabled: %s", buf.String())
	}
}

func TestLogResponseErrorDebugDisabled(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelInfo) // debug disabled

	params := make(url.Values)
	params.Set("test", "hello world")
	params.Set("pin", "1111")

	reqLog := testLogger.LogRequest(ctx, http.MethodPost, testAPIURL, params)
	reqLog.LogResponse(
		http.StatusBadGateway,
		[]byte(`{"status":"error", "access_token":"13213sfsad34wrgt4reft34ewrg43r"}`),
		errors.New("upstream failed"),
	)

	// the request itself was not logged, so the only record has to tell
	// which request failed
	out := buf.String()
	if n := strings.Count(out, "\n"); n != 1 {
		t.Fatalf("want 1 record, got %d: %s", n, out)
	}

	for _, want := range []string{
		`"level":"ERROR"`,
		`"msg":"Test API Response"`,
		`"error":"upstream failed"`,
		`"method":"POST"`,
		`"url":"` + testAPIURL + `"`,
		`"pin":["*****"]`,        // masked
		`"test":["hello world"]`, // untouched
		`"status":502`,
		`"duration":`,
		`"response":{"status":"error","access_token":"13213s*****"}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("%s not found in %s", want, out)
		}
	}
}

// gatedHandler mimics the per-package level gate of advslog.WithConfig:
// Enabled answers for the lowest level any package logs at, and the records
// below the level in force are dropped in Handle.
type gatedHandler struct {
	slog.Handler

	level slog.Level
}

func (gatedHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h gatedHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level < h.level {
		return nil
	}

	return h.Handler.Handle(ctx, r)
}

func TestLogResponseErrorRequestDropped(t *testing.T) {
	var buf bytes.Buffer

	// debug looks enabled to LogRequest, yet the handler drops its record
	logger := slog.New(gatedHandler{
		Handler: slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}),
		level:   slog.LevelInfo,
	})
	ctx := advslog.NewContext(context.Background(), logger)

	reqLog := testLogger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
	if buf.Len() != 0 {
		t.Fatalf("the request record was not dropped: %s", buf.String())
	}

	reqLog.LogResponse(http.StatusBadGateway, []byte(`{}`), errors.New("upstream failed"))

	out := buf.String()
	for _, want := range []string{`"level":"ERROR"`, `"method":"GET"`, `"url":"` + testAPIURL + `"`} {
		if !strings.Contains(out, want) {
			t.Errorf("%s not found in %s", want, out)
		}
	}
}

func TestLogRequestErrorDisabled(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelError+1) // not even errors are logged

	reqLog := testLogger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
	if reqLog != nil {
		t.Error("LogRequest did not return nil with error logging disabled")
	}

	// nil receiver must be a no-op
	reqLog.LogResponse(http.StatusBadGateway, []byte(`{}`), errors.New("upstream failed"))

	if buf.Len() != 0 {
		t.Errorf("logged with error logging disabled: %s", buf.String())
	}
}
