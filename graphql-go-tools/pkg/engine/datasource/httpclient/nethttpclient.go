package httpclient

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/buger/jsonparser"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/escape"
)

const (
	ContentEncodingHeader = "Content-Encoding"
	AcceptEncodingHeader  = "Accept-Encoding"
	AcceptHeader          = "Accept"
	ContentTypeHeader     = "Content-Type"
	ContentLengthHeader   = "Content-Length"

	EncodingGzip    = "gzip"
	EncodingDeflate = "deflate"

	ContentTypeJSON = "application/json"
)

var (
	DefaultNetHttpClient = &http.Client{
		Timeout: time.Second * 10,
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 1024,
			TLSHandshakeTimeout: 0 * time.Second,
		},
	}
	queryParamsKeys = [][]string{
		{"name"},
		{"value"},
	}
)

type TraceHTTP struct {
	Request  TraceHTTPRequest  `json:"request"`
	Response TraceHTTPResponse `json:"response"`
}

type TraceHTTPRequest struct {
	Method  string      `json:"method"`
	URL     string      `json:"url"`
	Headers http.Header `json:"headers"`
}

type TraceHTTPResponse struct {
	StatusCode int         `json:"status_code"`
	Status     string      `json:"status"`
	Headers    http.Header `json:"headers"`
	BodySize   int         `json:"body_size"`
}

type responseContextKey struct{}

type ResponseContext struct {
	StatusCode int
	Request    *http.Request
	Response   *http.Response

	// PoolBody lets the client read an identity encoded response into a pooled buffer.
	// The caller releases Body when nothing refers to the response any more, or leaves it to the GC.
	PoolBody bool
	Body     *Body

	// BorrowedHeaders says that others read the base headers of the next Do too, so it must not change them.
	// Do clears it, because it gives everybody else a copy.
	BorrowedHeaders bool
}

func InjectResponseContext(ctx context.Context) (context.Context, *ResponseContext) {
	value := &ResponseContext{}
	return context.WithValue(ctx, responseContextKey{}, value), value
}

// GetResponseContext retrieves the ResponseContext previously injected into ctx
// via InjectResponseContext. Returns nil if no ResponseContext is present.
func GetResponseContext(ctx context.Context) *ResponseContext {
	value, _ := ctx.Value(responseContextKey{}).(*ResponseContext)
	return value
}

// SetResponseStatus records an HTTP attempt in the response context, if present.
func SetResponseStatus(ctx context.Context, request *http.Request, response *http.Response) {
	if value, ok := ctx.Value(responseContextKey{}).(*ResponseContext); ok {
		if response != nil {
			value.StatusCode = response.StatusCode
		} else {
			value.StatusCode = 0
		}
		value.Request = request
		value.Response = response
	}
}

var headersToRedact = []string{
	"authorization",
	"www-authenticate",
	"proxy-authenticate",
	"proxy-authorization",
	"cookie",
	"set-cookie",
}

func redactHeaders(headers http.Header) http.Header {
	redactedHeaders := make(http.Header)
	for key, values := range headers {
		if slices.Contains(headersToRedact, strings.ToLower(key)) {
			redactedHeaders[key] = []string{"****"}
		} else {
			redactedHeaders[key] = values
		}
	}
	return redactedHeaders
}

func readBody(r io.Reader, buf []byte) ([]byte, error) {
	for {
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err == nil && len(buf) == cap(buf) {
			// Some readers report EOF on the next read even for an exact fit.
			var probe [1]byte
			n, err = r.Read(probe[:])
			if n > 0 {
				next := make([]byte, len(buf), 2*cap(buf))
				copy(next, buf)
				buf = append(next, probe[0])
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, nil
			}
			return nil, err
		}
	}
}

type gzipDecoder struct {
	input  bufio.Reader
	reader gzip.Reader
}

var gzipDecoders = sync.Pool{New: func() any { return new(gzipDecoder) }}

func readResponseBody(ctx context.Context, res *http.Response) ([]byte, error) {
	rc := GetResponseContext(ctx)
	if rc != nil {
		rc.Body = nil // It can hold an earlier response of the same context.
	}
	if res.Body == http.NoBody {
		return []byte{}, nil
	}
	hint, _ := ctx.Value(sizeHintKey).(int)
	// Ignore implausible sizes that would overflow a 32-bit allocation.
	if hint <= 0 || hint > math.MaxInt32 {
		hint = 1024
	}
	switch res.Header.Get(ContentEncodingHeader) {
	case EncodingGzip:
		d := gzipDecoders.Get().(*gzipDecoder)
		d.input.Reset(res.Body)
		defer func() {
			// Detach the response and its request context before pooling.
			d.input.Reset(nil)
			gzipDecoders.Put(d)
		}()
		if err := d.reader.Reset(&d.input); err != nil {
			if errors.Is(err, io.EOF) && res.ContentLength <= 0 {
				return []byte{}, nil
			}
			return nil, err
		}
		return readDecoded(&d.reader, hint)
	case EncodingDeflate:
		// A deflate stream can finish before the HTTP reader reports a
		// truncated chunk or trailer. Check its buffered error before reuse.
		input := bufio.NewReader(res.Body)
		data, err := readDecoded(flate.NewReader(input), hint)
		if err != nil {
			return nil, err
		}
		// Bytes after the stream are ignored, as compress/flate does it.
		if _, err = input.ReadByte(); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return data, nil
	default:
		return readIdentityBody(ctx, res)
	}
}

func readIdentityBody(ctx context.Context, res *http.Response) ([]byte, error) {
	if res.Body == http.NoBody {
		return []byte{}, nil
	}
	rc := GetResponseContext(ctx)
	hint, _ := ctx.Value(sizeHintKey).(int)
	// Ignore implausible sizes that would overflow a 32-bit allocation.
	if hint <= 0 || hint > math.MaxInt32 {
		hint = 1024
	}
	if res.ContentLength > 0 {
		// A peer can overstate the length. Only a caller hint can raise
		// the initial allocation above 1 MiB. Grow as bytes arrive.
		hint = int(min(res.ContentLength, int64(max(hint, 1<<20))))
	}
	var pooled *Body
	var buf []byte
	if rc != nil && rc.PoolBody {
		pooled = acquireBody(hint)
		buf = pooled.Data
	} else {
		buf = make([]byte, 0, hint)
	}
	data, err := readBody(res.Body, buf)
	if err == nil && int64(len(data)) < res.ContentLength {
		return nil, io.ErrUnexpectedEOF
	}
	if err == nil && pooled != nil {
		pooled.Data, rc.Body = data, pooled
		// The rest of the buffer can have bytes of another response.
		data = slices.Clip(data)
	}
	return data, err
}

func readDecoded(reader io.ReadCloser, hint int) ([]byte, error) {
	data, err := readBody(reader, make([]byte, 0, hint))
	return finishBody(data, err, reader.Close())
}

func finishBody(data []byte, err, closeErr error) ([]byte, error) {
	if err == nil && closeErr != nil {
		return nil, closeErr
	}
	return data, err
}

// ReadResponseBody reads and decompresses the response, closing its body on
// both success and failure. The returned bytes belong to the caller.
func ReadResponseBody(ctx context.Context, res *http.Response) ([]byte, error) {
	data, err := readResponseBody(ctx, res)
	return finishBody(data, err, res.Body.Close())
}

type httpClientContext string

const (
	sizeHintKey httpClientContext = "size-hint"
)

// WithHTTPClientSizeHint allows the engine to keep track of response sizes per subgraph fetch
// If a hint is supplied, we can create a buffer of size close to the required size
// This reduces allocations by reducing the buffer grow calls, which always copies the buffer
func WithHTTPClientSizeHint(ctx context.Context, size int) context.Context {
	return context.WithValue(ctx, sizeHintKey, size)
}

// eachJSONArrayValue preserves the first error from visit because ArrayEach
// cannot stop iterating in response to a callback error.
func eachJSONArrayValue(array []byte, visit func([]byte, jsonparser.ValueType) error) error {
	var visitErr error
	_, err := jsonparser.ArrayEach(array, func(value []byte, valueType jsonparser.ValueType, _ int, _ error) {
		if visitErr == nil {
			visitErr = visit(value, valueType)
		}
	})
	if err != nil {
		return err
	}
	return visitErr
}

func addQueryParam(query url.Values, input []byte) error {
	var name, value []byte
	var nameType, valueType jsonparser.ValueType
	jsonparser.EachKey(input, func(i int, data []byte, dataType jsonparser.ValueType, err error) {
		if err != nil {
			return
		}
		switch i {
		case 0:
			name, nameType = data, dataType
		case 1:
			value, valueType = data, dataType
		}
	}, queryParamsKeys...)
	if len(name) == 0 || len(value) == 0 {
		return nil
	}
	parameterName, err := escape.JSONValueString(name, nameType)
	if err != nil {
		return err
	}
	addValue := func(value []byte, valueType jsonparser.ValueType) error {
		decoded, err := escape.JSONValueString(value, valueType)
		if err != nil {
			return err
		}
		query.Add(parameterName, decoded)
		return nil
	}
	if valueType == jsonparser.Array {
		return eachJSONArrayValue(value, addValue)
	}
	return addValue(value, valueType)
}

func buildRequest(ctx context.Context, baseHeaders http.Header, url, method string, headers, queryParams []byte, body io.Reader, contentType string, contentLength int) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}

	if baseHeaders != nil {
		request.Header = baseHeaders
	}

	if headers != nil {
		err = jsonparser.ObjectEach(headers, func(key, values []byte, _ jsonparser.ValueType, _ int) error {
			return eachJSONArrayValue(values, func(value []byte, valueType jsonparser.ValueType) error {
				if len(value) == 0 {
					return nil
				}
				headerValue, err := escape.JSONValueString(value, valueType)
				if err != nil {
					return err
				}
				request.Header.Add(string(key), headerValue)
				return nil
			})
		})
		if err != nil {
			return nil, err
		}
	}

	if queryParams != nil {
		query := request.URL.Query()
		err = eachJSONArrayValue(queryParams, func(value []byte, _ jsonparser.ValueType) error {
			return addQueryParam(query, value)
		})
		if err != nil {
			return nil, err
		}
		request.URL.RawQuery = query.Encode()
	}

	request.Header.Add(AcceptHeader, ContentTypeJSON)
	request.Header.Add(ContentTypeHeader, contentType)
	request.Header[AcceptEncodingHeader] = []string{EncodingGzip, EncodingDeflate}
	if contentLength > 0 {
		// always set the ContentLength field so that chunking can be avoided
		// and other parties can more efficiently parse
		request.ContentLength = int64(contentLength)
	}

	return request, nil
}

func makeHTTPRequest(client *http.Client, ctx context.Context, baseHeaders http.Header, url, method string, headers, queryParams []byte, body io.Reader, enableTrace bool, contentType string, contentLength int) ([]byte, error) {
	request, err := buildRequest(ctx, baseHeaders, url, method, headers, queryParams, body, contentType, contentLength)
	if err != nil {
		return nil, err
	}
	return doRequest(client, ctx, request, enableTrace)
}

func doRequest(client *http.Client, ctx context.Context, request *http.Request, enableTrace bool) ([]byte, error) {
	SetResponseStatus(ctx, request, nil)
	// Expose the base to avoid the legacy cancellation goroutine. Cache
	// only the last timeout and never retain a caller's jar or redirect hook.
	if tr, ok := client.Transport.(*DirectHTTP1Transport); ok && client.Timeout > 0 && client.Jar == nil && client.CheckRedirect == nil {
		fallback := tr.fallback.Load()
		if fallback == nil || fallback.Timeout != client.Timeout {
			fallback = &http.Client{Transport: tr.base, Timeout: client.Timeout}
			tr.fallback.Store(fallback)
		}
		client = fallback
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	SetResponseStatus(ctx, request, response)

	data, err := ReadResponseBody(ctx, response)
	if err != nil {
		return nil, err
	}
	if !enableTrace {
		return data, nil
	}

	responseTrace := TraceHTTP{
		Request: TraceHTTPRequest{
			Method:  request.Method,
			URL:     request.URL.String(),
			Headers: redactHeaders(request.Header),
		},
		Response: TraceHTTPResponse{
			StatusCode: response.StatusCode,
			Status:     response.Status,
			Headers:    redactHeaders(response.Header),
			BodySize:   len(data),
		},
	}
	trace, err := json.Marshal(responseTrace)
	if err != nil {
		return nil, err
	}
	responseWithTraceExtension, err := jsonparser.Set(data, trace, "extensions", "trace")
	if err != nil {
		return nil, err
	}
	return responseWithTraceExtension, nil
}

// Do adds fetch headers and defaults to baseHeaders when non-nil.
// Provide a fresh map for each request. Only with BorrowedHeaders of the response context,
// the map can be shared, and Do does not change it.
func Do(client *http.Client, ctx context.Context, baseHeaders http.Header, requestInput []byte) (data []byte, err error) {
	SetResponseStatus(ctx, nil, nil)
	borrowed := false
	if rc := GetResponseContext(ctx); rc != nil {
		borrowed, rc.BorrowedHeaders = rc.BorrowedHeaders, false
	}
	url, method, body, headers, queryParams, enableTrace, err := requestInputParams(requestInput)
	if err != nil {
		return nil, err
	}
	if doer, ok := client.Transport.(DirectHTTP1Doer); ok && directTarget(url, method) {
		if !enableTrace && queryParams == nil && client.Jar == nil && client.CheckRedirect == nil && httptrace.ContextClientTrace(ctx) == nil {
			if len(method) == 0 {
				method = []byte(http.MethodGet)
			}
			data, handled, err := dispatchDirect(doer, ctx, baseHeaders, borrowed, url, method, headers, body, client.Timeout)
			if handled || err != nil {
				return data, err
			}
		}
	}
	if borrowed {
		baseHeaders = baseHeaders.Clone()
	}
	// RoundTrip can return before the transport finishes reading Body.
	// GetBody also retains the reader's bytes for redirects and retries.
	body = bytes.Clone(body)
	return makeHTTPRequest(client, ctx, baseHeaders, string(url), string(method), headers, queryParams, bytes.NewReader(body), enableTrace, ContentTypeJSON, len(body))
}

func DoMultipartForm(
	client *http.Client, ctx context.Context, baseHeaders http.Header, requestInput []byte, files []*FileUpload,
) (data []byte, err error) {
	SetResponseStatus(ctx, nil, nil)
	if len(files) == 0 {
		return nil, errors.New("no files provided")
	}

	url, method, body, headers, queryParams, enableTrace, err := requestInputParams(requestInput)
	if err != nil {
		return nil, err
	}

	formValues := map[string]io.Reader{
		"operations": bytes.NewReader(body),
	}

	var tempFiles []*os.File

	defer func() {
		for _, file := range tempFiles {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}()

	fileMap := bytes.NewBuffer(nil)
	fileMap.WriteString("{")
	hasWrittenFileName := false

	for i, file := range files {
		if hasWrittenFileName {
			fileMap.WriteString(",")
		}
		hasWrittenFileName = true
		_, _ = fmt.Fprintf(fileMap, `"%d":["%s"]`, i, file.variablePath)
		key := strconv.Itoa(i)
		temporaryFile, err := os.Open(file.Path())
		if err != nil {
			return nil, err
		}
		tempFiles = append(tempFiles, temporaryFile)
		formValues[key] = bufio.NewReader(temporaryFile)
	}
	fileMap.WriteString("}")
	formValues["map"] = strings.NewReader(fileMap.String())

	multipartBody, contentType, err := multipartBytes(formValues, files)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = multipartBody.Close()
	}()

	return makeHTTPRequest(client, ctx, baseHeaders, string(url), string(method), headers, queryParams, multipartBody, enableTrace, contentType, 0)
}

func multipartBytes(values map[string]io.Reader, files []*FileUpload) (*io.PipeReader, string, error) {
	byteBuf := &bytes.Buffer{}
	mpWriter := multipart.NewWriter(byteBuf)
	contentType := mpWriter.FormDataContentType()

	// First create the fields to control the file upload
	valuesInOrder := []string{"operations", "map"}
	for _, key := range valuesInOrder {
		r := values[key]
		fw, err := mpWriter.CreateFormField(key)
		if err != nil {
			return nil, contentType, err
		}
		if _, err = io.Copy(fw, r); err != nil {
			return nil, contentType, err
		}
	}

	// Insert parts for files
	boundaries := make([][]byte, 0, len(files))
	for i, file := range files {
		key := strconv.Itoa(i)
		_, err := mpWriter.CreateFormFile(key, file.Name())
		if err != nil {
			return nil, contentType, err
		}

		// We read the files using pipe later
		// So we need to keep store boundaries to insert contents in the correct place
		lengthOfBufferTillBoundary := byteBuf.Len()
		boundary := make([]byte, lengthOfBufferTillBoundary)
		if _, err = byteBuf.Read(boundary); err != nil {
			return nil, contentType, err
		}
		boundaries = append(boundaries, boundary)
	}

	err := mpWriter.Close()
	if err != nil {
		return nil, contentType, err
	}

	rd, wr := io.Pipe()

	go func() {
		defer func() {
			err := wr.Close()
			if err != nil {
				fmt.Println("Error closing pipe: ", err)
			}
		}()

		// 4MB chunks
		buf := make([]byte, 2048*2048)
		for i, file := range files {
			if _, err = wr.Write(boundaries[i]); err != nil {
				return
			}

			f, err := os.Open(file.Path())
			if err != nil {
				return
			}

			for {
				n, err := f.Read(buf)
				if err != nil && errors.Is(err, io.EOF) {
					break
				} else if err != nil {
					return
				}

				if _, err = wr.Write(buf[:n]); err != nil {
					return
				}
			}
			if err := f.Close(); err != nil {
				return
			}
		}
		// Write last boundary
		_, _ = wr.Write(byteBuf.Bytes())
	}()

	return rd, contentType, nil
}
