package resolve

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"unicode/utf8"

	"github.com/wundergraph/astjson"
)

type GraphQLError struct {
	Message   string     `json:"message"`
	Locations []Location `json:"locations,omitempty"`
	// Path is a list of path segments that lead to the error, can be number or string
	Path       []any          `json:"path"`
	Extensions *astjson.Value `json:"extensions,omitempty"`
}

type Location struct {
	Line   uint32 `json:"line"`
	Column uint32 `json:"column"`
}

// UnmarshalJSON unmarshals the GraphQLError from JSON.
// It unmarshals the Extensions field as a json.RawMessage and then parses it into an astjson.Value.
// This is necessary because we want to be able to keep the orginal order of the extensions fields.
func (e *GraphQLError) UnmarshalJSON(data []byte) error {
	type Alias GraphQLError

	aux := &struct {
		*Alias

		Extensions json.RawMessage `json:"extensions,omitempty"`
	}{
		Alias: (*Alias)(e),
	}

	if err := json.Unmarshal(data, aux); err != nil {
		return err
	}

	if len(aux.Extensions) > 0 {
		extensions, err := astjson.ParseBytes(aux.Extensions)
		if err != nil {
			return err
		}

		if extensions.Type() != astjson.TypeNull {
			e.Extensions = extensions
		}
	}

	return nil
}

// MarshalJSON marshals the GraphQLError to JSON.
// This is necessary because we need to marshal the Extensions field from an astjson.Value to a json.RawMessage.
func (e GraphQLError) MarshalJSON() ([]byte, error) {
	type Alias GraphQLError
	aux := &struct {
		*Alias

		Extensions json.RawMessage `json:"extensions,omitempty"`
	}{
		Alias: (*Alias)(&e),
	}

	if e.Extensions != nil {
		aux.Extensions = e.Extensions.MarshalTo(nil)
	}

	return json.Marshal(aux)
}

// readGraphQLErrors copies standard errors out of the response arena.
// Check every object's keys first so a late extra or duplicate field
// sends the whole array to encoding/json before we copy any values.
func readGraphQLErrors(values []*astjson.Value, dst []GraphQLError) bool {
	for _, v := range values {
		obj := v.GetObject()
		if obj == nil || obj.Len() > 4 || obj.Get("message") == nil {
			return false
		}
		fields := 1
		for _, key := range [...]string{"locations", "path", "extensions"} {
			if obj.Get(key) != nil {
				fields++
			}
		}
		if fields != obj.Len() {
			return false
		}
	}

	for i, v := range values {
		if !readGraphQLError(v.GetObject(), &dst[i]) {
			// Unmarshal reuses slice elements and leaves some fields untouched on null.
			clear(dst[:i+1])
			return false
		}
	}
	return true
}

func readGraphQLError(v *astjson.Object, dst *GraphQLError) bool {
	message := v.Get("message")
	if message.Type() != astjson.TypeString || !utf8.Valid(message.GetStringBytes()) {
		return false
	}
	dst.Message = string(message.GetStringBytes())
	if locations := v.Get("locations"); locations != nil {
		if locations.Type() != astjson.TypeArray {
			return false
		}
		items := locations.GetArray()
		dst.Locations = make([]Location, len(items))
		for i, item := range items {
			obj := item.GetObject()
			if obj == nil || obj.Len() != 2 {
				return false
			}
			line, ok := errorUint(obj.Get("line"), math.MaxUint32)
			if !ok {
				return false
			}
			column, ok := errorUint(obj.Get("column"), math.MaxUint32)
			if !ok {
				return false
			}
			dst.Locations[i] = Location{Line: uint32(line), Column: uint32(column)}
		}
	}
	if path := v.Get("path"); path != nil {
		if path.Type() != astjson.TypeArray {
			return false
		}
		items := path.GetArray()
		dst.Path = make([]any, len(items))
		for i, item := range items {
			switch item.Type() {
			case astjson.TypeString:
				s := item.GetStringBytes()
				if !utf8.Valid(s) {
					return false
				}
				dst.Path[i] = string(s)
			case astjson.TypeNumber:
				// Path numbers decode into float64. Only convert exact integers here.
				index, ok := errorUint(item, 1<<53)
				if !ok {
					return false
				}
				dst.Path[i] = float64(index)
			default:
				return false
			}
		}
	}
	if ext := v.Get("extensions"); ext != nil {
		if ext.Type() != astjson.TypeNull {
			// Preserve key order and number spelling in independent storage.
			raw := ext.MarshalTo(nil)
			if !json.Valid(raw) {
				return false
			}
			value, err := astjson.ParseBytes(raw)
			if err != nil {
				return false
			}
			dst.Extensions = value
		}
	}
	return true
}

func errorUint(v *astjson.Value, limit uint64) (uint64, bool) {
	if v == nil || v.Type() != astjson.TypeNumber {
		return 0, false
	}
	n, err := v.Uint64()
	if err != nil || n > limit {
		return 0, false
	}
	// Uint64 also accepts leading zeroes, which JSON forbids.
	var buf [20]byte
	return n, json.Valid(v.MarshalTo(buf[:0]))
}

type SubgraphError struct {
	DataSourceInfo DataSourceInfo
	Path           string
	Reason         string
	ResponseCode   int

	DownstreamErrors []*GraphQLError
}

func NewSubgraphError(ds DataSourceInfo, path, reason string, responseCode int) *SubgraphError {
	return &SubgraphError{
		Path:           path,
		Reason:         reason,
		ResponseCode:   responseCode,
		DataSourceInfo: ds,
	}
}

func (e *SubgraphError) AppendDownstreamError(error *GraphQLError) {
	e.DownstreamErrors = append(e.DownstreamErrors, error)
}

func (e *SubgraphError) Codes() []string {
	codes := make([]string, 0, len(e.DownstreamErrors))

	for _, downstreamError := range e.DownstreamErrors {
		if code := downstreamError.Extensions.Get("code"); code != nil {
			codeStr := string(code.GetStringBytes())
			if !slices.Contains(codes, codeStr) {
				codes = append(codes, codeStr)
			}
		}
	}

	return codes
}

// Error returns the high-level error without downstream errors. For more details, call Summary().
func (e *SubgraphError) Error() string {
	var bf bytes.Buffer

	if e.DataSourceInfo.Name != "" && e.Path != "" {
		fmt.Fprintf(&bf, "Failed to fetch from Subgraph '%s' at Path: '%s'", e.DataSourceInfo.Name, e.Path)
	} else {
		fmt.Fprintf(&bf, "Failed to fetch from Subgraph '%s'", e.DataSourceInfo.Name)
	}

	if e.Reason != "" {
		fmt.Fprintf(&bf, ", Reason: %s.", e.Reason)
	} else {
		fmt.Fprintf(&bf, ".")
	}

	return bf.String()
}

func NewRateLimitError(subgraphName, path, reason string) *RateLimitError {
	return &RateLimitError{
		SubgraphName: subgraphName,
		Path:         path,
		Reason:       reason,
	}
}

type RateLimitError struct {
	SubgraphName string
	Path         string
	Reason       string
}

func (e *RateLimitError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("Rate limit rejected for Subgraph '%s' at Path '%s'.", e.SubgraphName, e.Path)
	}
	return fmt.Sprintf("Rate limit rejected for Subgraph '%s' at Path '%s', Reason: %s.", e.SubgraphName, e.Path, e.Reason)
}
