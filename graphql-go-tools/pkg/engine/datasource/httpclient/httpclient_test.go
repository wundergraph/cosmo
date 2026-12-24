package httpclient

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/sjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/quotes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
)

func TestHttpClient(t *testing.T) {
	in := SetInputMethod(nil, literal.HTTP_METHOD_GET)
	assert.Equal(t, `{"method":"GET"}`, string(in))

	in = SetInputMethod(nil, quotes.WrapBytes(literal.HTTP_METHOD_POST))
	assert.Equal(t, `{"method":"POST"}`, string(in))

	in = SetInputURL(nil, []byte("foo.bar.com"))
	assert.Equal(t, `{"url":"foo.bar.com"}`, string(in))

	in = SetInputURL(nil, []byte("\"foo.bar.com\""))
	assert.Equal(t, `{"url":"foo.bar.com"}`, string(in))

	in = SetInputQueryParams(nil, []byte(`{"foo":"bar"}`))
	assert.Equal(t, `{"query_params":{"foo":"bar"}}`, string(in))

	in = SetInputHeader(nil, []byte(`{"foo":"bar"}`))
	assert.Equal(t, `{"header":{"foo":"bar"}}`, string(in))

	in = SetInputHeader(nil, []byte(`[true]`))
	assert.Equal(t, `{"header":[true]}`, string(in))

	in = SetInputHeader(nil, []byte(`[null]`))
	assert.Equal(t, `{"header":[null]}`, string(in))

	in = SetInputHeader(nil, []byte(`["str"]`))
	assert.Equal(t, `{"header":["str"]}`, string(in))

	in = SetInputBody(nil, []byte(`{"foo":"bar"}`))
	assert.Equal(t, `{"body":{"foo":"bar"}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`{"foo":"bar"}`), "variables")
	assert.Equal(t, `{"body":{"variables":{"foo":"bar"}}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`query { foo }`), "query")
	assert.Equal(t, `{"body":{"query":"query { foo }"}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`{ foo }`), "query")
	assert.Equal(t, `{"body":{"query":"{ foo }"}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`{foo}`), "query")
	assert.Equal(t, `{"body":{"query":"{foo}"}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`{`), "query")
	assert.Equal(t, `{"body":{"query":"{"}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`{topProducts {upc name price}}}`), "query")
	assert.Equal(t, `{"body":{"query":"{topProducts {upc name price}}}"}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`$$0$$`), "variables.foo")
	assert.Equal(t, `{"body":{"variables":{"foo":$$0$$}}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`"$$0$$"`), "variables.foo")
	assert.Equal(t, `{"body":{"variables":{"foo":"$$0$$"}}}`, string(in))

	in = SetInputBodyWithPath(nil, []byte(`{"bar":$$0$$}`), "variables.foo")
	assert.Equal(t, `{"body":{"variables":{"foo":{"bar":$$0$$}}}}`, string(in))
}

func TestHttpClientDo(t *testing.T) {

	runTest := func(ctx context.Context, input []byte, expectedOutput string) func(t *testing.T) {
		return func(t *testing.T) {
			output, err := Do(http.DefaultClient, ctx, nil, input)
			assert.NoError(t, err)
			assert.Equal(t, expectedOutput, string(output))
		}
	}

	background := context.Background()

	t.Run("simple get", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := httputil.DumpRequest(r, true)
			assert.NoError(t, err)
			_, err = w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer server.Close()
		var input []byte
		input = SetInputMethod(input, []byte("GET"))
		input = SetInputURL(input, []byte(server.URL))
		t.Run("net", runTest(background, input, `ok`))
	})

	t.Run("query params simple", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fooValues := r.URL.Query()["foo"]
			assert.Len(t, fooValues, 1)
			assert.Equal(t, fooValues[0], "bar")
			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer server.Close()
		var input []byte
		input = SetInputMethod(input, []byte("GET"))
		input = SetInputURL(input, []byte(server.URL))
		input = SetInputQueryParams(input, []byte(`[{"name":"foo","value":"bar"}]`))
		t.Run("net", runTest(background, input, `ok`))
	})

	t.Run("query params multiple", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fooValues := r.URL.Query()["foo"]
			assert.Len(t, fooValues, 2)
			assert.Equal(t, fooValues[0], "bar")
			assert.Equal(t, fooValues[1], "baz")

			yearValues := r.URL.Query()["year"]
			assert.Len(t, yearValues, 1)
			assert.Equal(t, yearValues[0], "2020")

			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer server.Close()
		var input []byte
		input = SetInputMethod(input, []byte("GET"))
		input = SetInputURL(input, []byte(server.URL))
		input = SetInputQueryParams(input, []byte(`[{"name":"foo","value":"bar"},{"name":"foo","value":"baz"},{"name":"year","value":"2020"}]`))
		t.Run("net", runTest(background, input, `ok`))
	})

	t.Run("query params multiple as array", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fooValues := r.URL.Query()["foo"]
			assert.Len(t, fooValues, 2)
			assert.Equal(t, fooValues[0], "bar")
			assert.Equal(t, fooValues[1], "baz")
			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer server.Close()
		var input []byte
		input = SetInputMethod(input, []byte("GET"))
		input = SetInputURL(input, []byte(server.URL))
		input = SetInputQueryParams(input, []byte(`[{"name":"foo","value":["bar","baz"]}]`))
		t.Run("net", runTest(background, input, `ok`))
	})

	t.Run("post", func(t *testing.T) {
		body := []byte(`{"foo":"bar"}`)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
			actualBody, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.Equal(t, string(body), string(actualBody))
		}))
		defer server.Close()
		var input []byte
		input = SetInputMethod(input, []byte("POST"))
		input = SetInputBody(input, body)
		input = SetInputURL(input, []byte(server.URL))
		t.Run("net", runTest(background, input, `ok`))
	})

	t.Run("gzip", func(t *testing.T) {
		body := []byte(`{"foo":"bar"}`)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			acceptEncoding := r.Header.Get("Accept-Encoding")
			assert.Equal(t, "gzip", acceptEncoding)
			actualBody, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.Equal(t, string(body), string(actualBody))
			gzipWriter := gzip.NewWriter(w)
			defer gzipWriter.Close()
			w.Header().Set("Content-Encoding", "gzip")
			_, err = gzipWriter.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer server.Close()
		var input []byte
		input = SetInputMethod(input, []byte("POST"))
		input = SetInputBody(input, body)
		input = SetInputURL(input, []byte(server.URL))
		t.Run("net", runTest(background, input, `ok`))
	})

	t.Run("redact sensitive headers", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := httputil.DumpRequest(r, true)
			assert.NoError(t, err)
			w.Header().Set("Authorization", "test")
			_, err = w.Write([]byte(`{"extensions": {"trace": {}}"}`))
			assert.NoError(t, err)
		}))
		defer server.Close()
		var input []byte
		input = SetInputMethod(input, []byte("GET"))
		input = SetInputURL(input, []byte(server.URL))
		input, err := sjson.SetBytes(input, TRACE, true)
		assert.NoError(t, err)
		output, err := Do(http.DefaultClient, context.Background(), nil, input)
		assert.NoError(t, err)
		assert.Contains(t, string(output), `"Authorization":["****"]`)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestMakeHTTPRequestDecodesHeaderValues(t *testing.T) {
	t.Parallel()

	var values []string
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		values = req.Header.Values("Authorization")
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	headers := []byte(`{"Authorization":["plain","part\\name","say \"hi\""]}`)

	_, err := makeHTTPRequest(client, t.Context(), nil, "http://example.test",
		http.MethodGet, headers, nil, nil, false, ContentTypeJSON, 0)
	assert.NoError(t, err)
	assert.Equal(t, []string{"plain", `part\name`, `say "hi"`}, values)
}

func TestDoDecodesRequestStrings(t *testing.T) {
	t.Parallel()

	t.Run("URL", func(t *testing.T) {
		t.Parallel()
		var value string
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			value = req.URL.Query().Get("value")
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})}
		_, err := Do(client, t.Context(), nil, []byte(`{"url":"http://example.test/?value=part\\name"}`))
		assert.NoError(t, err)
		assert.Equal(t, `part\name`, value)
	})

	t.Run("method and body", func(t *testing.T) {
		t.Parallel()
		var method string
		var body []byte
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			method = req.Method
			var err error
			body, err = io.ReadAll(req.Body)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, err
		})}
		input := []byte(`{"url":"http://example.test","method":"\u0050OST","body":"say \"hi\"\n"}`)
		_, err := Do(client, t.Context(), nil, input)
		assert.NoError(t, err)
		assert.Equal(t, http.MethodPost, method)
		assert.Equal(t, "say \"hi\"\n", string(body))
	})
}

func TestDoDecodesQueryParams(t *testing.T) {
	t.Parallel()

	var query url.Values
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		query = req.URL.Query()
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	input := []byte(`{"url":"http://example.test","query_params":[
		{"name":"filter\u005bname\u005d","value":"part\\name"},
		{"name":"tag","value":["say \"hi\"",23]},
		{"name":"text","value":"[123]"}
	]}`)
	_, err := Do(client, t.Context(), nil, input)
	assert.NoError(t, err)
	assert.Equal(t, url.Values{
		"filter[name]": {`part\name`},
		"tag":          {`say "hi"`, "23"},
		"text":         {"[123]"},
	}, query)
}

func TestDoRejectsInvalidQueryEscape(t *testing.T) {
	t.Parallel()

	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("request was sent with an invalid query parameter")
		return nil, nil
	})}
	input := []byte(`{"url":"http://example.test","query_params":[{"name":"tag","value":["bad\q","valid"]}]}`)
	_, err := Do(client, t.Context(), nil, input)
	assert.Error(t, err)
}

func TestSetInputURLEscapesLiteral(t *testing.T) {
	t.Parallel()

	input := SetInputURL(nil, []byte(`http://example.test/?value=part\name`))
	assert.Equal(t, `{"url":"http://example.test/?value=part\\name"}`, string(input))
}

func TestAssembleGraphQLRequestInput(t *testing.T) {
	variables := []byte(`{"representations":[$$0$$]}`)
	query := []byte(`query{me{id}}`)

	t.Run("with header", func(t *testing.T) {
		input := AssembleGraphQLRequestInput(variables, query, []byte(`{"Authorization":["secret"]}`), "https://example.com/graphql", "POST")
		assert.Equal(t, `{"method":"POST","url":"https://example.com/graphql","header":{"Authorization":["secret"]},"body":{"query":"query{me{id}}","variables":{"representations":[$$0$$]}}}`, string(input))
	})

	t.Run("without header", func(t *testing.T) {
		input := AssembleGraphQLRequestInput(variables, query, nil, "https://example.com/graphql", "POST")
		assert.Equal(t, `{"method":"POST","url":"https://example.com/graphql","body":{"query":"query{me{id}}","variables":{"representations":[$$0$$]}}}`, string(input))
	})

	t.Run("null header omitted like without header", func(t *testing.T) {
		input := AssembleGraphQLRequestInput(variables, query, []byte("null"), "https://example.com/graphql", "POST")
		assert.Equal(t, `{"method":"POST","url":"https://example.com/graphql","body":{"query":"query{me{id}}","variables":{"representations":[$$0$$]}}}`, string(input))
	})
}

func TestAssembleGraphQLRequestInputEscapesOperationText(t *testing.T) {
	t.Parallel()

	query := []byte(`{a @b(c: "{{ name }} $$0$$")}`)
	variables := []byte(`{"d":$$0$$}`)

	input := AssembleGraphQLRequestInput(variables, query, []byte(`{"Authorization":["{{ .request.headers.Authorization }}"]}`), "https://example.com/graphql", "POST")
	assert.Equal(t,
		`{"method":"POST","url":"https://example.com/graphql","header":{"Authorization":["{{ .request.headers.Authorization }}"]},"body":{"query":"{a @b(c: \"{\u007b name }} $\u00240$\u0024\")}","variables":{"d":$$0$$}}}`,
		string(input),
	)
}

func TestAssembleGraphQLRequestInputKeepsRenderedVariables(t *testing.T) {
	t.Parallel()

	for name, variables := range map[string]string{
		"template delimiters in different objects": `{"representations":[{"key":{"id":"{{"},"name":"}}"}]}`,
		"number outside the range of a float":      `{"first":1e999}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			input := AssembleGraphQLRequestInput([]byte(variables), []byte(`{a}`), nil, "", "")
			assert.Equal(t, `{"body":{"query":"{a}","variables":`+variables+`}}`, string(input))
		})
	}
}

func TestInputQueryRoundTrip(t *testing.T) {
	t.Parallel()

	const query = `"Preview {{ name }} $$0$$"
query Preview { title }`
	for name, input := range map[string][]byte{
		"fetch":        AssembleGraphQLRequestInput(nil, []byte(query), nil, "", ""),
		"subscription": SetInputQuery(nil, []byte(query)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.NotContains(t, string(input), "{{")
			assert.NotContains(t, string(input), "$$")
			var envelope struct {
				Body struct{ Query string }
			}
			require.NoError(t, json.Unmarshal(input, &envelope))
			assert.Equal(t, query, envelope.Body.Query)
		})
	}
}

func TestAssembleGraphQLRequestInputSplitVariables(t *testing.T) {
	query := []byte(`query{me{id}}`)

	t.Run("with header", func(t *testing.T) {
		prefix, suffix, err := AssembleGraphQLRequestInputSplitVariables(query, []byte(`{"Authorization":["secret"]}`), "https://example.com/graphql", "POST")
		assert.NoError(t, err)
		assert.Equal(t, `{"method":"POST","url":"https://example.com/graphql","header":{"Authorization":["secret"]},"body":{"query":"query{me{id}}","variables":{`, prefix)
		assert.Equal(t, `}}}`, suffix)
	})

	t.Run("without header", func(t *testing.T) {
		prefix, suffix, err := AssembleGraphQLRequestInputSplitVariables(query, nil, "https://example.com/graphql", "POST")
		assert.NoError(t, err)
		assert.Equal(t, `{"method":"POST","url":"https://example.com/graphql","body":{"query":"query{me{id}}","variables":{`, prefix)
		assert.Equal(t, `}}}`, suffix)
	})

	// A header whose raw JSON contains the literal text `"variables":{}` would
	// defeat a first-occurrence marker search: sjson prepends, so the header sits
	// BEFORE the body slot in the assembled document. The tail-based split lands
	// on the body slot regardless.
	t.Run("header value containing the variables marker", func(t *testing.T) {
		header := []byte(`{"X-Decoy":{"variables":{}}}`)
		prefix, suffix, err := AssembleGraphQLRequestInputSplitVariables(query, header, "https://example.com/graphql", "POST")
		assert.NoError(t, err)
		assert.Equal(t, `{"method":"POST","url":"https://example.com/graphql","header":{"X-Decoy":{"variables":{}}},"body":{"query":"query{me{id}}","variables":{`, prefix)
		assert.Equal(t, `}}}`, suffix)
	})

	// Reassembling prefix + rendered variables + suffix must be byte-identical to
	// a plain AssembleGraphQLRequestInput call with the same variables.
	t.Run("prefix and suffix reassemble to the unsplit envelope", func(t *testing.T) {
		header := []byte(`{"Authorization":["secret"]}`)
		prefix, suffix, err := AssembleGraphQLRequestInputSplitVariables(query, header, "https://example.com/graphql", "POST")
		assert.NoError(t, err)
		unsplit := AssembleGraphQLRequestInput([]byte(`{"representations":[$$0$$]}`), query, header, "https://example.com/graphql", "POST")
		assert.Equal(t, string(unsplit), prefix+`"representations":[$$0$$]`+suffix)
	})
}
