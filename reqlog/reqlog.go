// Package reqlog logs outgoing requests to external APIs — with duration,
// status and masking of sensitive data — through the logger stored in the
// context (see [advslog.Ctx]).
//
// Requests and successful responses are debug records. An erroneous response
// is an error record: it is written with debug logging disabled as well and
// repeats the request it answers, so the failure can be traced without the
// debug records around it.
//
// It is a separate package so that its JSON-masking dependencies (via
// logmask) stay out of programs that do not log outgoing requests.
package reqlog

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"time"

	advslog "github.com/adventures-team/go-adv-slog"
	"github.com/adventures-team/go-adv-slog/logmask"
)

// OutgoingRequestLogger logs requests to an external API. The struct holds
// only the settings, not a logger, so it can be stored globally; the logger
// is taken from the context passed to [OutgoingRequestLogger.LogRequest].
type OutgoingRequestLogger struct {
	APIName     string // external API name, written with every request/response record
	paramMasker logmask.ValuesMasker
	respMasker  logmask.XPathMasker
}

// OutgoingRequest logs the response matching a request passed to
// [OutgoingRequestLogger.LogRequest]. Do not retain it after
// [OutgoingRequest.LogResponse].
type OutgoingRequest struct {
	ctx         context.Context //nolint:containedctx // request-scoped short-lived object, like a span
	logger      *slog.Logger
	started     time.Time
	apiName     string
	method      string
	url         string
	params      url.Values
	paramMasker logmask.ValuesMasker
	respMasker  logmask.XPathMasker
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

	return OutgoingRequestLogger{
		APIName:     apiName,
		paramMasker: logmask.NewValuesMasker(sensitiveParams),
		respMasker:  logmask.NewXPathMasker(sensitiveResponsePaths),
	}
}

// SetNeedTrimSpace sets the NeedTrimSpace flag of the response masker:
// additional whitespace removal from the JSON (for servers responding with
// pretty-printed JSON). Off by default, as the operation is not fast.
func (orl *OutgoingRequestLogger) SetNeedTrimSpace(val bool) {
	orl.respMasker.NeedTrimSpace = val
}

// LogRequest logs a request to requestURL with the given params at
// [slog.LevelDebug] through the logger from ctx. Parameters listed in
// sensitiveParams are masked.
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
		ctx:         ctx,
		logger:      logger,
		started:     time.Now(),
		apiName:     orl.APIName,
		method:      httpMethod,
		url:         requestURL,
		params:      params,
		paramMasker: orl.paramMasker,
		respMasker:  orl.respMasker,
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
		slog.String("url", or.url),
		slog.Any("params", or.paramMasker.MaskValues(or.params)),
	}
}

// LogResponse logs the external API response together with the request
// duration: at [slog.LevelDebug], or at [slog.LevelError] when err is not nil.
//
// The record of an erroneous response repeats the request — method, URL and
// masked params. It is written even if the request itself was not logged
// (debug logging disabled, or a per-package level dropping debug records, see
// [advslog.WithConfig]), and has to tell which request failed on its own.
//
// The body is expected to be JSON: it is masked and embedded verbatim as the
// "response" attr. A body that fails to parse is logged as a string under
// "broken_response".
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

	attrs := make([]slog.Attr, 0, 7)

	if err != nil {
		attrs = append(attrs, advslog.Err(err))
		attrs = append(attrs, or.requestAttrs()...)
	}

	if statusCode != 0 {
		attrs = append(attrs, slog.Int("status", statusCode))
	}

	attrs = append(attrs, slog.Duration("duration", time.Since(or.started)))

	if masked, maskErr := or.respMasker.MaskJSON(body); maskErr == nil {
		attrs = append(attrs, slog.Any("response", json.RawMessage(masked)))
	} else {
		// TODO strip sensitive data from the broken body with regexps, see the comments in logmask
		attrs = append(attrs, slog.String("broken_response", string(body)))
	}

	or.logger.LogAttrs(or.ctx, level, or.apiName+" Response", attrs...)
}
