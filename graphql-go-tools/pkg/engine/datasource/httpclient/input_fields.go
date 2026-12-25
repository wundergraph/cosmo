package httpclient

import (
	"bytes"

	"github.com/buger/jsonparser"
)

type inputField struct {
	value []byte
	kind  jsonparser.ValueType
}

// splitInput finds the values of inputPaths in one pass over the input. jsonparser.EachKey
// goes through the body more than once. It returns false for an input that it does not expect
// from the planner, for example one with an escaped name or a number at the top level.
func splitInput(input []byte) (fields [6]inputField, ok bool) {
	if len(input) == 0 || input[0] != '{' {
		return fields, false
	}
	for i := 1; ; i++ {
		if i >= len(input) || input[i] != '"' {
			return fields, false
		}
		end := jsonStringEnd(input, i)
		if end < 0 || end+1 >= len(input) || input[end] != ':' {
			return fields, false
		}
		key := input[i+1 : end-1]
		if bytes.IndexByte(key, '\\') >= 0 {
			return fields, false
		}
		start := end + 1
		field := inputField{}
		switch input[start] {
		case '"':
			if i = jsonStringEnd(input, start); i < 0 {
				return fields, false
			}
			field = inputField{input[start+1 : i-1], jsonparser.String}
		case '{', '[':
			if i = jsonBlockEnd(input, start); i < 0 {
				return fields, false
			}
			field = inputField{input[start:i], jsonparser.Object}
			if input[start] == '[' {
				field.kind = jsonparser.Array
			}
		default:
			return fields, false
		}
		for n, path := range inputPaths {
			if string(key) == path[0] && fields[n].kind == jsonparser.NotExist {
				fields[n] = field
			}
		}
		if i < len(input) && input[i] == '}' {
			return fields, i == len(input)-1
		}
		if i >= len(input) || input[i] != ',' {
			return fields, false
		}
	}
}

// jsonStringEnd returns the index after the string that starts at i, or -1.
func jsonStringEnd(data []byte, i int) int {
	for i++; ; i++ {
		n := bytes.IndexByte(data[i:], '"')
		if n < 0 {
			return -1
		}
		i += n
		escapes := i
		for data[escapes-1] == '\\' {
			escapes--
		}
		if (i-escapes)%2 == 0 {
			return i + 1
		}
	}
}

// jsonBlockEnd returns the index after the object or array that starts at i, or -1. Like jsonparser,
// it only counts the brackets of the same kind.
func jsonBlockEnd(data []byte, i int) int {
	start, end := data[i], data[i]+2 // '}' and ']' are two after '{' and '['.
	for depth := 0; i < len(data); {
		switch data[i] {
		case '"':
			if i = jsonStringEnd(data, i); i < 0 {
				return -1
			}
			continue
		case start:
			depth++
		case end:
			if depth--; depth == 0 {
				return i + 1
			}
		}
		i++
	}
	return -1
}
