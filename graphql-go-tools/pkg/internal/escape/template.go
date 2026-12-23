package escape

import (
	"encoding/binary"
	"math/bits"
	"slices"
)

// TemplateDelimiters protects literal data embedded in a fetch template.
// It replaces the second byte of each {{ or $$ pair with a JSON Unicode escape.
// The pairs must occur in JSON string content so decoding restores the original
// text. When there are no pairs, it returns b itself.
func TemplateDelimiters(b []byte) []byte {
	i := templateDelimiterIndex(b)
	if i == len(b) {
		return b
	}

	out := slices.Grow([]byte(nil), len(b)+5)
	for i < len(b) {
		out = append(out, b[:i+1]...)
		if b[i] == '{' {
			out = append(out, `\u007b`...)
		} else {
			out = append(out, `\u0024`...)
		}
		b = b[i+2:]
		i = templateDelimiterIndex(b)
	}
	return append(out, b...)
}

// templateDelimiterIndex returns the start of the first {{ or $$, or len(b).
func templateDelimiterIndex(b []byte) int {
	i := 0
	for ; len(b)-i >= 9; i += 8 {
		left := binary.LittleEndian.Uint64(b[i:])
		right := binary.LittleEndian.Uint64(b[i+1:])
		// Each byte compares a pair of neighbors. A zero in brace or dollar
		// marks a matching pair. As in jsonEscapeIndex, the lowest flag is exact.
		different := left ^ right
		if (different-lowBits)&^different&highBits == 0 {
			continue
		}
		brace := different | (left ^ (lowBits * '{'))
		dollar := different | (left ^ (lowBits * '$'))
		flags := ((brace - lowBits) &^ brace) | ((dollar - lowBits) &^ dollar)
		if flags &= highBits; flags != 0 {
			return i + bits.TrailingZeros64(flags)/8
		}
	}
	for ; i+1 < len(b); i++ {
		if b[i] == b[i+1] && (b[i] == '{' || b[i] == '$') {
			return i
		}
	}
	return len(b)
}
