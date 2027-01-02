// Package reqlog logs outgoing requests to external APIs — with duration,
// status and masking of sensitive data — through the logger stored in the
// context (see [advslog.Ctx]).
//
// Requests and successful responses are debug records. An erroneous response
// is an error record: it is written with debug logging disabled as well and
// repeats the request it answers, so the failure can be traced without the
// debug records around it.
//
// # Masking
//
// The values of the sensitive parameters are masked wherever they can show
// up: in the request parameters, in the URL when it is passed together with
// its query, and in the text of the error — http.Client puts the request URL
// into its errors. A JSON response is masked by the configured paths.
//
// A response body that is not JSON cannot be addressed by paths. It is masked
// as text, by the names of the sensitive parameters and of the fields the
// paths end with (see [logmask.RegexpMasker]), and cut to a limit, see
// [OutgoingRequestLogger.SetBrokenBodyLimit]. Text masking is a best effort:
// when the paths do not name the fields to look for, the body is not logged
// at all, only its size.
//
// It is a separate package so that its JSON-masking dependencies (via
// logmask) stay out of programs that do not log outgoing requests.
package reqlog

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"time"
	"unicode/utf8"

	advslog "github.com/adventures-team/go-adv-slog"
	"github.com/adventures-team/go-adv-slog/logmask"
)

// OutgoingRequestLogger logs requests to an external API. The struct holds
// only the settings, not a logger, so it can be stored globally; the logger
// is taken from the context passed to [OutgoingRequestLogger.LogRequest].
type OutgoingRequestLogger struct {
	APIName string // external API name, written with every request/response record
	masking
}

// DefaultBrokenBodyLimit is how many bytes of a response body that is not
// JSON are logged unless [OutgoingRequestLogger.SetBrokenBodyLimit] says
// otherwise.
const DefaultBrokenBodyLimit = 2048

// masking is what an [OutgoingRequest] takes over from its logger.
type masking struct {
	paramMasker logmask.ValuesMasker
	respMasker  logmask.XPathMasker
	// textMasker masks the sensitive parameters in the URL and in the error
	// text; bodyMasker masks a body that is not JSON, and is usable only when
	// the response paths name the fields to look for.
	textMasker      logmask.RegexpMasker
	bodyMasker      logmask.RegexpMasker
	bodyMaskable    bool
	brokenBodyLimit int
}

// OutgoingRequest logs the response matching a request passed to
// [OutgoingRequestLogger.LogRequest]. Do not retain it after
// [OutgoingRequest.LogResponse].
type OutgoingRequest struct {
	ctx     context.Context //nolint:containedctx // request-scoped short-lived object, like a span
	logger  *slog.Logger
	started time.Time
	apiName string
	method  string
	url     string
	params  url.Values
	masking
}

// NewOutgoingRequestLogger creates the settings object for logging requests
// to an external API.
//   - apiName is written with every request/response log record
//   - sensitiveParams lists the request parameters to mask with
//     [logmask.MaskString]
//   - sensitiveResponsePaths lists the paths (XPath syntax, see
//     [logmask.XPathMasker]) to mask in responses; nil means "use
//     sensitiveParams"
//
// Pass empty non-nil slices to disable masking.
func NewOutgoingRequestLogger(apiName string, sensitiveParams, sensitiveResponsePaths []string) OutgoingRequestLogger {
	if sensitiveResponsePaths == nil {
		sensitiveResponsePaths = sensitiveParams
	}

	respMasker := logmask.NewXPathMasker(sensitiveResponsePaths)

	// remote systems often echo the request parameters back, so a body that
	// is not JSON is searched for them as well
	responseFields, bodyMaskable := respMasker.FieldNames()

	return OutgoingRequestLogger{
		APIName: apiName,
		masking: masking{
			paramMasker:     logmask.NewValuesMasker(sensitiveParams),
			respMasker:      respMasker,
			textMasker:      logmask.NewRegexpMasker(sensitiveParams),
			bodyMasker:      logmask.NewRegexpMasker(slices.Concat(sensitiveParams, responseFields)),
			bodyMaskable:    bodyMaskable,
			brokenBodyLimit: DefaultBrokenBodyLimit,
		},
	}
}

// SetNeedTrimSpace sets the NeedTrimSpace flag of the response masker:
// additional whitespace removal from the JSON (for servers responding with
// pretty-printed JSON). Off by default, as the operation is not fast.
func (orl *OutgoingRequestLogger) SetNeedTrimSpace(val bool) {
	orl.respMasker.NeedTrimSpace = val
}

// SetBrokenBodyLimit sets how many bytes of a response body that is not JSON
// are logged, after masking, under "broken_response"
// ([DefaultBrokenBodyLimit] by default). With a limit of zero or less such a
// body is not logged; its size is logged in any case.
func (orl *OutgoingRequestLogger) SetBrokenBodyLimit(limit int) {
	orl.brokenBodyLimit = limit
}

// LogRequest logs a request to requestURL with the given params at
// [slog.LevelDebug] through the logger from ctx. Parameters listed in
// sensitiveParams are masked, also in the query of requestURL if it has one.
//
// The returned object logs the corresponding API response. With debug logging
// disabled the request is not logged, but the object is still returned: an
// erroneous response is logged at [slog.LevelError] together with the request
// (see [OutgoingRequest.LogResponse]). The params are kept for that record, so
// do not modify them before LogResponse.
//
// LogRequest returns nil only when error logging is disabled too; a nil
// *OutgoingRequest is safe to use.
//
// TODO support parameters in JSON format
func (orl OutgoingRequestLogger) LogRequest(ctx context.Context, httpMethod, requestURL string, params url.Values) *OutgoingRequest {
	logger := advslog.Ctx(ctx)

	debug := logger.Enabled(ctx, slog.LevelDebug)
	if !debug && !logger.Enabled(ctx, slog.LevelError) {
		return nil
	}

	or := &OutgoingRequest{
		ctx:     ctx,
		logger:  logger,
		started: time.Now(),
		apiName: orl.APIName,
		method:  httpMethod,
		url:     requestURL,
		params:  params,
		masking: orl.masking,
	}

	if debug {
		logger.LogAttrs(ctx, slog.LevelDebug, orl.APIName+" Request", or.requestAttrs()...)
	}

	return or
}

// requestAttrs returns the attrs describing the request, with the sensitive
// parameters masked.
func (or *OutgoingRequest) requestAttrs() []slog.Attr {
	return []slog.Attr{
		slog.String("method", or.method),
		slog.String("url", or.textMasker.MaskText(or.url)),
		slog.Any("params", or.paramMasker.MaskValues(or.params)),
	}
}

// LogResponse logs the external API response together with the request
// duration: at [slog.LevelDebug], or at [slog.LevelError] when err is not nil.
//
// The record of an erroneous response repeats the request — method, URL and
// masked params. It is written even if the request itself was not logged
// (debug logging disabled, or a per-package level dropping debug records, see
// [advslog.WithConfig]), and has to tell which request failed on its own. The
// sensitive parameters are masked in the text of err as well: the error is
// logged as its text, so a custom log representation of err is not used.
//
// The body is expected to be JSON: it is masked and embedded verbatim as the
// "response" attr. A body that fails to parse is masked as text, cut to the
// limit and logged as a string under "broken_response", with its full size
// under "broken_response_bytes"; see the package documentation for when only
// the size is logged. An empty body is not logged.
func (or *OutgoingRequest) LogResponse(statusCode int, body []byte, err error) {
	if or == nil {
		return
	}

	level := slog.LevelDebug
	if err != nil {
		level = slog.LevelError
	}

	if !or.logger.Enabled(or.ctx, level) {
		return
	}

	attrs := make([]slog.Attr, 0, 8)

	if err != nil {
		attrs = append(attrs, advslog.Err(maskedError(or.textMasker.MaskText(err.Error()))))
		attrs = append(attrs, or.requestAttrs()...)
	}

	if statusCode != 0 {
		attrs = append(attrs, slog.Int("status", statusCode))
	}

	attrs = append(attrs, slog.Duration("duration", time.Since(or.started)))

	attrs = append(attrs, or.bodyAttrs(body)...)

	or.logger.LogAttrs(or.ctx, level, or.apiName+" Response", attrs...)
}

// maskedError is the text of an error with the sensitive values masked. It
// does not wrap the error it was made from: a handler must not reach the
// original text through it.
type maskedError string

func (e maskedError) Error() string { return string(e) }

// bodyAttrs returns the attrs describing the response body.
func (or *OutgoingRequest) bodyAttrs(body []byte) []slog.Attr {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}

	if masked, err := or.respMasker.MaskJSON(body); err == nil {
		return []slog.Attr{slog.Any("response", json.RawMessage(masked))}
	}

	size := slog.Int("broken_response_bytes", len(body))

	if or.brokenBodyLimit <= 0 || !or.bodyMaskable {
		return []slog.Attr{size}
	}

	// cut first: the masking then has a bounded text to go through, and a
	// value cut in the middle is still masked
	text := or.bodyMasker.MaskText(cutText(body, or.brokenBodyLimit))

	return []slog.Attr{slog.String("broken_response", text), size}
}

// cutText returns at most limit bytes of text, ending on a rune boundary.
func cutText(text []byte, limit int) string {
	if len(text) <= limit {
		return string(text)
	}

	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}

	return string(text[:limit])
}
