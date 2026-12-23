package resolve

import (
	"bytes"
	"errors"
	"regexp"

	"github.com/buger/jsonparser"

	"github.com/wundergraph/astjson"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/internal/escape"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/literal"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/pool"
)

type SubscriptionFilter struct {
	And []SubscriptionFilter
	Or  []SubscriptionFilter
	Not *SubscriptionFilter
	In  *SubscriptionFieldFilter
}

type SubscriptionFieldFilter struct {
	FieldPath []string
	Values    []InputTemplate
}

func (f *SubscriptionFilter) SkipEvent(ctx *Context, data []byte) (bool, error) {
	if f == nil {
		return false, nil
	}

	if f.And != nil {
		for _, filter := range f.And {
			skip, err := filter.SkipEvent(ctx, data)
			if err != nil {
				return false, err
			}
			/* Skip will be true if any AND predicate is false, so immediately return true
			 * because all AND predicates must be true for the event to be included */
			if skip {
				return true, nil
			}
		}
		return false, nil
	}

	if f.Or != nil {
		for _, filter := range f.Or {
			skip, err := filter.SkipEvent(ctx, data)
			if err != nil {
				return false, err
			}
			/* Skip will be false if any OR predicate is true, so immediately return false
			 * because only a single OR predicate must be true for the event to be included */
			if !skip {
				return false, nil
			}
		}
		return true, nil
	}

	if f.Not != nil {
		skip, err := f.Not.SkipEvent(ctx, data)
		if err != nil {
			return false, err
		}
		return !skip, nil
	}

	if f.In != nil {
		return f.In.SkipEvent(ctx, data)
	}

	return false, nil
}

var (
	// findArray is a regex to find all array values in a string
	// e.g. [1, 2, 3] or ["a", "b", "c"]
	// it will skip prefix and suffix non array values, e.g. "foo[1, 2, 3]bar" will return [1, 2, 3]
	findArray = regexp.MustCompile(`\[(.*?)\]`)

	ErrInvalidSubscriptionFilterTemplate = errors.New("invalid subscription filter template")
)

func (f *SubscriptionFieldFilter) SkipEvent(ctx *Context, data []byte) (bool, error) {
	if f == nil {
		return false, nil
	}

	expected, expectedDataType, _, err := jsonparser.Get(data, f.FieldPath...)
	if err != nil {
		return true, nil
	}
	expected, err = escape.JSONValueBytes(expected, expectedDataType)
	if err != nil {
		return true, nil
	}

	// Scratch buffer for rendering filter template values. Pooled to avoid
	// per-event allocations.
	buf := pool.BytesBuffer.Get()
	defer pool.BytesBuffer.Put(buf)

	for i := range f.Values {
		buf.Reset()
		err := f.Values[i].Render(ctx, nil, buf)
		if err != nil {
			return false, err
		}
		actualRawBytes := buf.Bytes()
		// cheap pre-check to see if we can skip the more expensive array check
		if !bytes.Contains(actualRawBytes, literal.LBRACK) || !bytes.Contains(actualRawBytes, literal.RBRACK) {
			// We only try to compare the types if a variable segment is used, otherwise we just compare the bytes.
			// When more than one segment is used, we always byte-compare the values because two segments
			// are concatenated, and the type is always a string.
			if len(f.Values[i].Segments) == 1 {
				segment := f.Values[i].Segments[0]
				var valueType jsonparser.ValueType

				switch segment.SegmentType {
				case VariableSegmentType:
					value := ctx.VariablesView().Get(segment.VariableSourcePath...)
					if value == nil {
						return true, nil
					}
					switch value.Type() {
					case astjson.TypeString:
						valueType = jsonparser.String
					case astjson.TypeNumber:
						valueType = jsonparser.Number
					case astjson.TypeTrue, astjson.TypeFalse:
						valueType = jsonparser.Boolean
					case astjson.TypeNull:
						valueType = jsonparser.Null
					case astjson.TypeObject:
						valueType = jsonparser.Object
					case astjson.TypeArray:
						valueType = jsonparser.Array
					default:
						return true, nil
					}
				case StaticSegmentType:
					_, valueType, _, err = jsonparser.Get(segment.Data)
					if err != nil {
						return true, nil
					}
				}

				if valueType != jsonparser.NotExist && expectedDataType != valueType {
					return true, nil
				}

				if valueType == jsonparser.String && (segment.SegmentType == StaticSegmentType ||
					segment.Renderer != nil && segment.Renderer.GetKind() != VariableRendererKindPlain) {
					value, kind, end, err := jsonparser.Get(actualRawBytes)
					if err == nil && kind == jsonparser.String && len(bytes.TrimSpace(actualRawBytes[end:])) == 0 {
						actualRawBytes, err = escape.JSONValueBytes(value, kind)
						if err != nil {
							return true, nil
						}
					}
				}
			}
			if bytes.Equal(expected, actualRawBytes) {
				return false, nil
			}
			continue
		}
		// check if the actual value contains an array, e.g. [1, 2, 3] or ["a", "b", "c"]
		// if it does, explode the array values into multiple values and compare each one
		// it's possible that the array is prefixed or suffixed with a non array value, e.g. "foo[1, 2, 3]bar"
		// so we need to check for that as well
		// start with a regex to find all array values
		// then check if the actual value contains the expected value
		matches := findArray.FindAllSubmatch(actualRawBytes, -1)
		if matches == nil {
			if bytes.Equal(expected, actualRawBytes) {
				return false, nil
			}
			continue
		}
		if len(matches) != 1 || len(matches[0]) != 2 {
			return false, ErrInvalidSubscriptionFilterTemplate
		}
		arrayValue := matches[0][0]
		arrayMatch := false
		_, _ = jsonparser.ArrayEach(arrayValue, func(value []byte, dataType jsonparser.ValueType, _ int, err error) {
			// type must match
			if err != nil || expectedDataType != dataType {
				return
			}
			value, err = escape.JSONValueBytes(value, dataType)
			if err != nil {
				return
			}
			replaced := bytes.Replace(actualRawBytes, matches[0][0], value, 1)
			if bytes.Equal(expected, replaced) {
				arrayMatch = true
			}
		})
		if arrayMatch {
			return false, nil
		}
	}

	return true, nil
}
