package reqlog_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

// The sensitive values of the tests below: none of them may show up in a
// record, whatever attribute it would sit in.
const (
	testToken = "13213sfsad34wrgt4reft34ewrg43r"
	testPin   = "11112222"
)

func assertMasked(t *testing.T, out string) {
	t.Helper()

	for _, secret := range []string{testToken, testPin} {
		if strings.Contains(out, secret) {
			t.Errorf("%s is not masked in %s", secret, out)
		}
	}
}

func TestLogResponseMasksURLInError(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelInfo)

	fullURL := testAPIURL + "?test=hello&access_token=" + testToken + "&pin=" + testPin

	// what http.Client returns: the request URL is part of the error text
	clientErr := &url.Error{Op: "Get", URL: fullURL, Err: errors.New("dial tcp: connection refused")}

	for _, err := range []error{clientErr, fmt.Errorf("test api: %w", clientErr)} {
		buf.Reset()

		reqLog := testLogger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
		reqLog.LogResponse(0, nil, err)

		out := buf.String()
		assertMasked(t, out)

		for _, want := range []string{
			`"level":"ERROR"`,
			`access_token=13213s*****`,
			`pin=11*****`,
			`test=hello`,                   // untouched
			`dial tcp: connection refused`, // the rest of the text stays
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s not found in %s", want, out)
			}
		}
	}
}

func TestLogRequestMasksURLQuery(t *testing.T) {
	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelDebug)

	// the query is passed inside the URL instead of params
	fullURL := testAPIURL + "?test=hello&access_token=" + testToken

	reqLog := testLogger.LogRequest(ctx, http.MethodGet, fullURL, nil)
	reqLog.LogResponse(http.StatusBadGateway, []byte(`{}`), errors.New("upstream failed"))

	out := buf.String()
	assertMasked(t, out)

	// both the request record and the record of the erroneous response
	want := `"url":"` + testAPIURL + `?test=hello&access_token=13213s*****"`
	if n := strings.Count(out, want); n != 2 {
		t.Errorf("%s found %d times instead of 2 in %s", want, n, out)
	}
}

func TestLogResponseBrokenBodyIsMasked(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			"html",
			`<html><body>invalid access_token=` + testToken + `</body></html>`,
			`"broken_response":"<html><body>invalid access_token=13213s*****</body></html>"`,
		},
		{
			"xml",
			`<response><access_token>` + testToken + `</access_token></response>`,
			`<access_token>13213s*****</access_token>`,
		},
		{
			"json cut short",
			`{"status":"error","access_token":"` + testToken + `"`,
			`\"access_token\":\"13213s*****\"`,
		},
		{
			"form",
			`access_token=` + testToken + `&status=error`,
			`"broken_response":"access_token=13213s*****&status=error"`,
		},
		{
			"request parameter echoed back", // pin is a request parameter, not a response path
			`invalid pin=` + testPin,
			`"broken_response":"invalid pin=11*****"`,
		},
	}

	// access_token is both a request parameter and a response field: it is
	// still masked once ("13213s*****", not the mask of the mask)
	logger := reqlog.NewOutgoingRequestLogger("Test API", []string{"pin", "access_token"}, []string{"//access_token"})

	for _, tt := range tests {
		var buf bytes.Buffer
		ctx := testCtx(&buf, slog.LevelInfo)

		reqLog := logger.LogRequest(ctx, http.MethodPost, testAPIURL, nil)
		reqLog.LogResponse(http.StatusBadGateway, []byte(tt.body), errors.New("upstream failed"))

		out := buf.String()
		assertMasked(t, out)

		for _, want := range []string{tt.want, fmt.Sprintf(`"broken_response_bytes":%d`, len(tt.body))} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: %s not found in %s", tt.name, want, out)
			}
		}
	}
}

func TestLogResponseBrokenBodyLimit(t *testing.T) {
	body := []byte("<html>" + strings.Repeat("я", 5000) + "</html>") // 2-byte runes

	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelInfo)

	logged := func(logger reqlog.OutgoingRequestLogger) string {
		buf.Reset()

		reqLog := logger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
		reqLog.LogResponse(http.StatusBadGateway, body, errors.New("upstream failed"))

		return buf.String()
	}

	size := fmt.Sprintf(`"broken_response_bytes":%d`, len(body))

	// the default limit; the cut does not split a rune
	out := logged(testLogger)
	wantText := `"broken_response":"<html>` + strings.Repeat("я", (reqlog.DefaultBrokenBodyLimit-len("<html>"))/2) + `"`

	for _, want := range []string{wantText, size} {
		if !strings.Contains(out, want) {
			t.Errorf("default limit: %.80s... not found in %.200s...", want, out)
		}
	}

	// a limit of its own
	short := testLogger
	short.SetBrokenBodyLimit(len("<html>") + 4)

	if out := logged(short); !strings.Contains(out, `"broken_response":"<html>яя"`) || !strings.Contains(out, size) {
		t.Errorf("own limit: unexpected record %.200s...", out)
	}

	// the size only
	none := testLogger
	none.SetBrokenBodyLimit(0)

	if out := logged(none); strings.Contains(out, `"broken_response":`) || !strings.Contains(out, size) {
		t.Errorf("zero limit: unexpected record %.200s...", out)
	}
}

func TestLogResponseBrokenBodyFailsClosed(t *testing.T) {
	// the path does not name a field a text could be searched for
	logger := reqlog.NewOutgoingRequestLogger("Test API", []string{"pin"}, []string{"/data/*"})

	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelInfo)

	body := `<data><token>` + testToken + `</token></data>`

	reqLog := logger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
	reqLog.LogResponse(http.StatusBadGateway, []byte(body), errors.New("upstream failed"))

	out := buf.String()
	assertMasked(t, out)

	if strings.Contains(out, `"broken_response":`) {
		t.Errorf("the body is logged: %s", out)
	}

	if want := fmt.Sprintf(`"broken_response_bytes":%d`, len(body)); !strings.Contains(out, want) {
		t.Errorf("%s not found in %s", want, out)
	}
}

func TestLogResponseEmptyBody(t *testing.T) {
	for _, body := range [][]byte{nil, {}, []byte(" \r\n")} {
		var buf bytes.Buffer
		ctx := testCtx(&buf, slog.LevelInfo)

		reqLog := testLogger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
		reqLog.LogResponse(0, body, errors.New("upstream failed"))

		out := buf.String()
		if !strings.Contains(out, `"error":"upstream failed"`) {
			t.Errorf("the record is not written: %s", out)
		}

		for _, unwanted := range []string{`"response"`, `"broken_response`} {
			if strings.Contains(out, unwanted) {
				t.Errorf("body %q: %s found in %s", body, unwanted, out)
			}
		}
	}
}

func TestMaskingDisabled(t *testing.T) {
	// empty non-nil slices disable the masking; the limit still applies
	logger := reqlog.NewOutgoingRequestLogger("Test API", []string{}, []string{})

	var buf bytes.Buffer
	ctx := testCtx(&buf, slog.LevelInfo)

	reqLog := logger.LogRequest(ctx, http.MethodGet, testAPIURL, nil)
	reqLog.LogResponse(http.StatusBadGateway, []byte(`access_token=`+testToken), errors.New("upstream failed"))

	if want := `"broken_response":"access_token=` + testToken + `"`; !strings.Contains(buf.String(), want) {
		t.Errorf("%s not found in %s", want, buf.String())
	}
}
