package core

import (
	"bytes"
	"context"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/engine/resolve"
)

type HttpDeferWriter struct {
	ctx     context.Context
	writer  io.Writer
	flusher http.Flusher
	buf     *bytes.Buffer
	started bool
}

var _ resolve.DeferResponseWriter = (*HttpDeferWriter)(nil)

const (
	// CRLF comes before each boundary, the first one too:
	// some readers find a boundary only after a CRLF.
	// CRLF follows each boundary so readers can tell a part boundary from the close.
	// CRLF also ends the close line: some readers need it to read the last part.
	deferNextPartHeader  = "Content-Type: " + jsonContent + "\r\n\r\n"
	deferFirstPartHeader = multipartStart + "\r\n" + deferNextPartHeader
	deferPartBoundary    = multipartStart + "\r\n"
	deferCloseLine       = "--" + multipartBoundary + "--\r\n"
)

// Complete only satisfies resolve.DeferResponseWriter; Flush owns all output.
// Flush(true) closes a successful response, and an execution that stops before
// it must remain an incomplete stream, so there is nothing left to write here.
func (f *HttpDeferWriter) Complete() {}

// Committed reports whether a part has reached the client. After that the
// response is a multipart stream, so a later error cannot become an error response.
func (f *HttpDeferWriter) Committed() bool {
	return f.started
}

func (f *HttpDeferWriter) Write(p []byte) (n int, err error) {
	if err = f.ctx.Err(); err != nil {
		return
	}

	return f.buf.Write(p)
}

func (f *HttpDeferWriter) Flush(final bool) (err error) {
	if err = f.ctx.Err(); err != nil {
		return err
	}

	// resp points at the buffer's backing array; it stays valid until the next
	// Write into f.buf, which can't happen before we finish writing it out here.
	// resp sometimes ends with newlines, trim them so the trailer attaches cleanly.
	resp := bytes.TrimRight(f.buf.Bytes(), "\n")
	f.buf.Reset()

	header := deferNextPartHeader
	if !f.started {
		header = deferFirstPartHeader
		f.started = true
	}
	if _, err = io.WriteString(f.writer, header); err != nil {
		return err
	}
	if _, err = f.writer.Write(resp); err != nil {
		return err
	}
	// End each part immediately so clients can consume it without waiting for
	// the next payload. A final payload closes the stream instead of opening
	// another part, including an initial result with no surviving defers.
	boundary := deferPartBoundary
	if final {
		boundary = "\r\n" + deferCloseLine
	}
	if _, err = io.WriteString(f.writer, boundary); err != nil {
		return err
	}

	// Flush before closing the writer to ensure all data is sent
	f.flusher.Flush()

	return nil
}

func GetDeferResponseWriter(ctx *resolve.Context, r *http.Request, w http.ResponseWriter) (*resolve.Context, resolve.DeferResponseWriter, bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return ctx, nil, false
	}

	contentType := deferContentTypeIncrementalSpec
	if ctx.ExecutionOptions.DeferResponseFormat == resolve.DeferResponseFormatLegacy {
		contentType = deferContentTypeLegacySpec
	}
	w.Header().Set("Content-Type", contentType)
	// HTTP/2 forbids Transfer-Encoding and frames the stream itself, so only
	// HTTP/1.1 responses announce chunked transfer.
	if r.ProtoMajor == 1 {
		w.Header().Set("Transfer-Encoding", "chunked")
	}
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// allow unbuffered responses, it's used when it's necessary just to pass response through
	// setting this to “yes” will allow the response to be cached
	w.Header().Set("X-Accel-Buffering", "no")

	flushWriter := &HttpDeferWriter{
		writer:  w,
		flusher: flusher,
		buf:     &bytes.Buffer{},
	}

	flushWriter.ctx = ctx.Context()

	// execution engine heartbeat not needed for defer?
	return ctx, flushWriter, true
}

// deferIncrementalSpec is the version of the incremental delivery format the
// router produces by default. It is advertised in the response Content-Type and matched
// against the incrementalSpec parameter of the request Accept header.
const deferIncrementalSpec = "v0.2"

// deferLegacySpec is the version of the older format that Apollo Client 3 requests
// with the deferSpec parameter of the Accept header.
const deferLegacySpec = "20220824"

const (
	deferContentTypeIncrementalSpec = multipartMime + "; boundary=\"" + multipartBoundary + "\"; incrementalSpec=" + deferIncrementalSpec
	deferContentTypeLegacySpec      = multipartMime + "; boundary=\"" + multipartBoundary + "\"; deferSpec=" + deferLegacySpec
)

type deferAcceptVerdict int

const (
	// deferAcceptCompatible: the client accepts multipart/mixed in the
	// incrementalSpec=v0.2 format, or accepts anything.
	deferAcceptCompatible deferAcceptVerdict = iota
	// deferAcceptLegacy: a multipart/mixed element has deferSpec=20220824.
	// No multipart/mixed element lacks a format parameter, and none has incrementalSpec=v0.2.
	deferAcceptLegacy
	// deferAcceptNoMultipart: the Accept header allows neither multipart/mixed
	// nor a matching wildcard.
	deferAcceptNoMultipart
	// deferAcceptUnsupportedSpec: the multipart/mixed elements name only
	// incremental delivery formats the router does not produce.
	deferAcceptUnsupportedSpec
)

// deferAccept inspects the Accept header of a request whose operation contains @defer.
// It picks the newest format among those that the header names and the router produces.
// A multipart/mixed element without a format parameter, or with
// incrementalSpec set to the supported version, is compatible, wherever it stands in the list.
// Otherwise an element with deferSpec=20220824 selects the legacy format.
// An element with another deferSpec or incrementalSpec version is not supported.
// Two format parameters in one element count like two elements.
// Both a legacy and an unsupported element win over "multipart/*" and "*/*" wildcards:
// a client that names the format it can parse is more specific than a wildcard next to it.
// A missing Accept header means the client accepts anything (RFC 9110).
// For an unsupported format the offending parameter is returned as "name=value".
func deferAccept(r *http.Request) (deferAcceptVerdict, string) {
	acceptHeader := r.Header.Get("Accept")
	if acceptHeader == "" {
		return deferAcceptCompatible, ""
	}

	var (
		wildcard    bool
		legacy      bool
		unsupported string
	)
	for element := range strings.SplitSeq(acceptHeader, ",") {
		mediaType, params, err := mime.ParseMediaType(element)
		if err != nil {
			continue
		}
		switch mediaType {
		case "multipart/*", "*/*":
			wildcard = true
		case multipartMime:
			// mime.ParseMediaType lowercases parameter names.
			if v, ok := params["incrementalspec"]; ok && v == deferIncrementalSpec {
				return deferAcceptCompatible, ""
			}
			if v, ok := params["deferspec"]; ok {
				if v == deferLegacySpec {
					legacy = true
				} else {
					unsupported = "deferSpec=" + v
				}
				continue
			}
			if v, ok := params["incrementalspec"]; ok {
				unsupported = "incrementalSpec=" + v
				continue
			}
			return deferAcceptCompatible, ""
		}
	}

	switch {
	case legacy:
		return deferAcceptLegacy, ""
	case unsupported != "":
		return deferAcceptUnsupportedSpec, unsupported
	case wildcard:
		return deferAcceptCompatible, ""
	}
	return deferAcceptNoMultipart, ""
}
