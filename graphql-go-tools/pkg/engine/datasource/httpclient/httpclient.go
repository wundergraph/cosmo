package httpclient

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/buger/jsonparser"
	bytetemplate "github.com/jensneuse/byte-template"
	"github.com/pkg/errors"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/escape"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
)

const (
	PATH                                        = "path"
	URL                                         = "url"
	URLENCODE_BODY                              = "url_encode_body"
	BASEURL                                     = "base_url"
	METHOD                                      = "method"
	BODY                                        = "body"
	HEADER                                      = "header"
	QUERYPARAMS                                 = "query_params"
	USE_SSE                                     = "use_sse"
	SSE_METHOD_POST                             = "sse_method_post"
	SCHEME                                      = "scheme"
	HOST                                        = "host"
	UNDEFINED_VARIABLES                         = "undefined"
	FORWARDED_CLIENT_HEADER_NAMES               = "forwarded_client_header_names"
	FORWARDED_CLIENT_HEADER_REGULAR_EXPRESSIONS = "forwarded_client_header_regular_expressions"
	TRACE                                       = "__trace__"
	WsSubProtocol                               = "ws_sub_protocol"
)

var (
	inputPaths = [][]string{
		{URL},
		{METHOD},
		{BODY},
		{HEADER},
		{QUERYPARAMS},
		{TRACE},
	}
	subscriptionInputPaths = [][]string{
		{URL},
		{HEADER},
		{BODY},
	}
)

func wrapQuotesIfString(b []byte) []byte {

	if bytes.HasPrefix(b, []byte("$$")) && bytes.HasSuffix(b, []byte("$$")) {
		return b
	}

	if bytes.HasPrefix(b, []byte("{{")) && bytes.HasSuffix(b, []byte("}}")) {
		return b
	}

	// Valid JSON stays as it is, with or without placeholders. Rendered values can hold
	// a lot of data and text that looks like a template, so they are not decoded.
	if (bytes.HasPrefix(b, []byte("{")) || bytes.HasPrefix(b, []byte("["))) && json.Valid(b) {
		return b
	}

	inType := gjson.ParseBytes(b).Type
	switch inType {
	case gjson.Number, gjson.String:
		return b
	case gjson.JSON:
		var value any
		withoutTemplate := bytes.ReplaceAll(b, []byte("$$"), nil)

		buf := &bytes.Buffer{}
		tmpl := bytetemplate.New()
		_, _ = tmpl.Execute(buf, withoutTemplate, func(w io.Writer, path []byte) (n int, err error) {
			return w.Write([]byte("0"))
		})

		withoutTemplate = buf.Bytes()

		err := json.Unmarshal(withoutTemplate, &value)
		if err == nil {
			return b
		}
	case gjson.False:
		if bytes.Equal(b, literal.FALSE) {
			return b
		}
	case gjson.True:
		if bytes.Equal(b, literal.TRUE) {
			return b
		}
	case gjson.Null:
		if bytes.Equal(b, literal.NULL) {
			return b
		}
	}
	return quoteJSONString(b)
}

func quoteJSONString(b []byte) []byte {
	quoted := make([]byte, 1, len(b)+2)
	quoted[0] = '"'
	return append(escape.JSONString(quoted, string(b)), '"')
}

func SetInputURL(input, url []byte) []byte {
	if len(url) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, URL, wrapQuotesIfString(url))
	return out
}

func SetInputURLEncodeBody(input []byte, urlEncodeBody bool) []byte {
	if !urlEncodeBody {
		return input
	}
	out, _ := sjson.SetRawBytes(input, URLENCODE_BODY, []byte("true"))
	return out
}

func SetInputFlag(input []byte, flagName string) []byte {
	out, _ := sjson.SetRawBytes(input, flagName, []byte("true"))
	return out
}

func SetInputWSSubprotocol(input, wsSubProtocol []byte) []byte {
	if len(wsSubProtocol) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, WsSubProtocol, wrapQuotesIfString(wsSubProtocol))
	return out
}

func IsInputFlagSet(input []byte, flagName string) bool {
	value, dataType, _, err := jsonparser.Get(input, flagName)
	if err != nil {
		return false
	}
	if dataType != jsonparser.Boolean {
		return false
	}
	return bytes.Equal(value, literal.TRUE)
}

func SetInputMethod(input, method []byte) []byte {
	if len(method) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, METHOD, wrapQuotesIfString(method))
	return out
}

func SetInputBody(input, body []byte) []byte {
	return SetInputBodyWithPath(input, body, "")
}

func SetInputBodyWithPath(input, body []byte, path string) []byte {
	if len(body) == 0 {
		return input
	}
	if path != "" {
		path = BODY + "." + path
	} else {
		path = BODY
	}
	out, _ := sjson.SetRawBytes(input, path, wrapQuotesIfString(body))
	return out
}

func SetInputHeader(input, headers []byte) []byte {
	if len(headers) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, HEADER, wrapQuotesIfString(headers))
	return out
}

func SetForwardedClientHeaderNames(input, headers []byte) []byte {
	if len(headers) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, FORWARDED_CLIENT_HEADER_NAMES, wrapQuotesIfString(headers))
	return out
}

func SetForwardedClientHeaderRegularExpressions(input, headers []byte) []byte {
	if len(headers) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, FORWARDED_CLIENT_HEADER_REGULAR_EXPRESSIONS, wrapQuotesIfString(headers))
	return out
}

func SetInputQueryParams(input, queryParams []byte) []byte {
	if len(queryParams) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, QUERYPARAMS, wrapQuotesIfString(queryParams))
	return out
}

func SetInputScheme(input, scheme []byte) []byte {
	if len(scheme) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, SCHEME, wrapQuotesIfString(scheme))
	return out
}

func SetInputHost(input, host []byte) []byte {
	if len(host) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, HOST, wrapQuotesIfString(host))
	return out
}

func SetInputPath(input, path []byte) []byte {
	if len(path) == 0 {
		return input
	}
	out, _ := sjson.SetRawBytes(input, PATH, wrapQuotesIfString(path))
	return out
}

func requestInputParams(input []byte) (url, method, body, headers, queryParams []byte, trace bool, err error) {
	visit := func(i int, value []byte, valueType jsonparser.ValueType, fieldErr error) {
		if err != nil {
			return
		}
		if fieldErr != nil {
			err = fieldErr
			return
		}
		switch i {
		case 0, 1:
			decoded, decodeErr := escape.JSONValueBytes(value, valueType)
			if decodeErr != nil {
				// Preserve the error returned by JSONValueString for these fields.
				err = jsonparser.MalformedValueError
				return
			}
			if i == 0 {
				url = decoded
			} else {
				method = decoded
			}
		case 2:
			body, err = escape.JSONValueBytes(value, valueType)
		case 3:
			headers = value
		case 4:
			queryParams = value
		case 5:
			trace = len(value) != 0 && value[0] == 't'
		}
	}
	fields, ok := splitInput(input)
	if !ok {
		jsonparser.EachKey(input, visit, inputPaths...)
		return
	}
	for i, field := range fields {
		if field.kind != jsonparser.NotExist {
			visit(i, field.value, field.kind, nil)
		}
	}
	return
}

func GetSubscriptionInput(input []byte) (url, header, body []byte) {
	jsonparser.EachKey(input, func(i int, bytes []byte, valueType jsonparser.ValueType, err error) {
		switch i {
		case 0:
			url = bytes
		case 1:
			header = bytes
		case 2:
			body = bytes
		}
	}, subscriptionInputPaths...)
	return
}

func SetUndefinedVariables(data []byte, undefinedVariables []string) ([]byte, error) {
	if len(undefinedVariables) > 0 {
		encoded, err := json.Marshal(undefinedVariables)
		if err != nil {
			return nil, errors.Wrap(err, "could not set undefined variables")
		}
		return sjson.SetRawBytes(data, UNDEFINED_VARIABLES, encoded)
	}
	return data, nil
}

func UndefinedVariables(data []byte) []string {
	// Most requests have none, and SetUndefinedVariables writes the key without escapes.
	if !bytes.Contains(data, []byte(`"`+UNDEFINED_VARIABLES+`"`)) {
		return nil
	}
	var undefinedVariables []string
	gjson.GetBytes(data, UNDEFINED_VARIABLES).ForEach(func(key, value gjson.Result) bool {
		undefinedVariables = append(undefinedVariables, value.Str)
		return true
	})
	return undefinedVariables
}
