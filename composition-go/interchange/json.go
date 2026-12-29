// A JSON reader that hands out values one at a time, and a writer that passes its output on in pieces.
package interchange

import (
	"bufio"
	"math"
	"math/bits"
	"strconv"
	"strings"
	"unicode/utf8"
)

type Reader struct {
	text string
	at   int
}

// pub type Read<T> = Result<T, String>;
// A `Read<T>` is returned as `(T, string, bool)`: the value, the failure, and `true` for `Ok`.

// A string that is still written as JSON, known to be valid.
type Encoded struct {
	text string
}

// Appends the string.
func (self Encoded) Decode(output *[]byte) {
	reader := NewReader(self.text)
	for reader.at < len(self.text) {
		start := reader.at
		// `IndexByte` finds the next backslash as the byte loop of Rattle does, only several bytes at a time.
		if found := strings.IndexByte(self.text[start:], '\\'); found < 0 {
			reader.at = len(self.text)
		} else {
			reader.at = start + found
		}
		*output = append(*output, self.text[start:reader.at]...)
		if reader.at < len(self.text) {
			reader.at += 1
			if _, ok := reader.escape(output); !ok {
				panic("the text was checked")
			}
		}
	}
}

func NewReader(text string) Reader {
	return Reader{text: text, at: 0}
}

func (self *Reader) fail(expected string) string {
	return strings.Join([]string{"Invalid JSON: expected ", expected, " at byte ", strconv.Itoa(self.at), "."}, "")
}

func (self *Reader) byte_() uint8 {
	if self.at < len(self.text) {
		return self.text[self.at]
	}
	return 0
}

func (self *Reader) skipSpace() {
	for {
		switch self.byte_() {
		case ' ', '\n', '\r', '\t':
			self.at += 1
		default:
			return
		}
	}
}

// Steps over a byte if it comes next.
func (self *Reader) accept(byte_ uint8) bool {
	self.skipSpace()
	if self.byte_() != byte_ {
		return false
	}
	self.at += 1
	return true
}

func (self *Reader) acceptWord(word string) bool {
	self.skipSpace()
	if !strings.HasPrefix(self.text[self.at:], word) {
		return false
	}
	self.at += len(word)
	return true
}

// Checks that nothing but space follows the value that was read.
func (self *Reader) End() (string, bool) {
	self.skipSpace()
	if self.at < len(self.text) {
		return self.fail("the end of the text"), false
	}
	return "", true
}

// The key of the next member of an object, or nothing at its end.
// `is_first` tells whether the object was only just entered.
func (self *Reader) NextKey(isFirst bool) (string, bool, string, bool) {
	if isFirst && !self.accept('{') {
		return "", false, self.fail("an object"), false
	}
	if self.accept('}') {
		return "", false, "", true
	}
	if !isFirst && !self.accept(',') {
		return "", false, self.fail("a comma"), false
	}
	key, failure, ok := self.String()
	if !ok {
		return "", false, failure, false
	}
	if !self.accept(':') {
		return "", false, self.fail("a colon"), false
	}
	return key, true, "", true
}

// Whether an array has another item.
func (self *Reader) NextItem(isFirst bool) (bool, string, bool) {
	if isFirst && !self.accept('[') {
		return false, self.fail("an array"), false
	}
	if self.accept(']') {
		return false, "", true
	}
	if !isFirst && !self.accept(',') {
		return false, self.fail("a comma"), false
	}
	return true, "", true
}

func (self *Reader) Boolean() (bool, string, bool) {
	if self.acceptWord("true") {
		return true, "", true
	}
	if self.acceptWord("false") {
		return false, "", true
	}
	return false, self.fail("a boolean"), false
}

// `null` is nothing.
func (self *Reader) OptionalString() (string, bool, string, bool) {
	if self.acceptWord("null") {
		return "", false, "", true
	}
	text, failure, ok := self.String()
	if !ok {
		return "", false, failure, false
	}
	return text, true, "", true
}

func (self *Reader) Strings() ([]string, string, bool) {
	var strings []string
	for {
		hasItem, failure, ok := self.NextItem(len(strings) == 0)
		if !ok {
			return nil, failure, false
		}
		if !hasItem {
			break
		}
		text, failure, ok := self.String()
		if !ok {
			return nil, failure, false
		}
		strings = append(strings, text)
	}
	return strings, "", true
}

// Checks a string without keeping a copy.
func (self *Reader) Encoded() (Encoded, string, bool) {
	if !self.accept('"') {
		return Encoded{}, self.fail("a string"), false
	}
	start := self.at
	var escaped []byte
	for {
		// Steps over the plain bytes eight at a time, which the byte loop below would step over one by one.
		self.at = skipPlain(self.text, self.at)
		switch byte_ := self.byte_(); {
		case byte_ == '"':
			self.at += 1
			return Encoded{text: self.text[start : self.at-1]}, "", true
		case byte_ == '\\':
			self.at += 1
			if failure, ok := self.escape(&escaped); !ok {
				return Encoded{}, failure, false
			}
			escaped = escaped[:0]
		case byte_ <= 0x1f:
			return Encoded{}, self.fail("a character"), false
		default:
			self.at += 1
		}
	}
}

func (self *Reader) String() (string, string, bool) {
	if !self.accept('"') {
		return "", self.fail("a string"), false
	}
	var output []byte
	start := self.at
	for {
		switch byte_ := self.byte_(); {
		case byte_ == '"':
			output = append(output, self.text[start:self.at]...)
			self.at += 1
			return string(output), "", true
		case byte_ == '\\':
			output = append(output, self.text[start:self.at]...)
			self.at += 1
			if failure, ok := self.escape(&output); !ok {
				return "", failure, false
			}
			start = self.at
		case byte_ <= 0x1f:
			return "", self.fail("a character"), false
		default:
			self.at += 1
		}
	}
}

func (self *Reader) escape(output *[]byte) (string, bool) {
	escaped := self.byte_()
	self.at += 1
	var character rune
	switch escaped {
	case '"':
		character = '"'
	case '\\':
		character = '\\'
	case '/':
		character = '/'
	case 'b':
		character = '\u0008'
	case 'f':
		character = '\u000c'
	case 'n':
		character = '\n'
	case 'r':
		character = '\r'
	case 't':
		character = '\t'
	case 'u':
		first, failure, ok := self.codeUnit()
		if !ok {
			return failure, false
		}
		code := first
		if (0xD800 <= first && first < 0xDC00) && strings.HasPrefix(self.text[self.at:], "\\u") {
			before := self.at
			self.at += 2
			second, failure, ok := self.codeUnit()
			if !ok {
				return failure, false
			}
			if 0xDC00 <= second && second < 0xE000 {
				code = 0x10000 + ((first - 0xD800) << 10) + (second - 0xDC00)
			} else {
				// Not a pair: the second escape is read on its own.
				self.at = before
			}
		}
		// `char::from_u32` refuses surrogates and anything above U+10FFFF.
		if (0xD800 <= code && code < 0xE000) || code > 0x10FFFF {
			character = '\uFFFD'
		} else {
			character = rune(code)
		}
	default:
		return self.fail("an escape"), false
	}
	*output = utf8.AppendRune(*output, character)
	return "", true
}

func (self *Reader) codeUnit() (uint32, string, bool) {
	var code uint32 = 0
	for range 4 {
		var digit uint8
		switch byte_ := self.byte_(); {
		case '0' <= byte_ && byte_ <= '9':
			digit = byte_ - '0'
		case 'a' <= byte_ && byte_ <= 'f':
			digit = byte_ - 'a' + 10
		case 'A' <= byte_ && byte_ <= 'F':
			digit = byte_ - 'A' + 10
		default:
			return 0, self.fail("a hexadecimal digit"), false
		}
		code = code*16 + uint32(digit)
		self.at += 1
	}
	return code, "", true
}

// Steps over a value of any kind.
func (self *Reader) Skip() (string, bool) {
	self.skipSpace()
	switch self.byte_() {
	case '"':
		if _, failure, ok := self.String(); !ok {
			return failure, false
		}
	case '{':
		isFirst := true
		for {
			_, hasKey, failure, ok := self.NextKey(isFirst)
			if !ok {
				return failure, false
			}
			if !hasKey {
				break
			}
			isFirst = false
			if failure, ok := self.Skip(); !ok {
				return failure, false
			}
		}
	case '[':
		isFirst := true
		for {
			hasItem, failure, ok := self.NextItem(isFirst)
			if !ok {
				return failure, false
			}
			if !hasItem {
				break
			}
			isFirst = false
			if failure, ok := self.Skip(); !ok {
				return failure, false
			}
		}
	default:
		if !(self.acceptWord("true") || self.acceptWord("false") || self.acceptWord("null")) {
			if failure, ok := self.number(); !ok {
				return failure, false
			}
		}
	}
	return "", true
}

func (self *Reader) digits() int {
	start := self.at
	for '0' <= self.byte_() && self.byte_() <= '9' {
		self.at += 1
	}
	return self.at - start
}

// Steps over a number, as JSON writes them.
func (self *Reader) number() (string, bool) {
	if self.byte_() == '-' {
		self.at += 1
	}
	leading := self.byte_()
	count := self.digits()
	if count == 0 || (leading == '0' && count > 1) {
		return self.fail("a value"), false
	}
	if self.byte_() == '.' {
		self.at += 1
		if self.digits() == 0 {
			return self.fail("a digit"), false
		}
	}
	if self.byte_() == 'e' || self.byte_() == 'E' {
		self.at += 1
		if self.byte_() == '+' || self.byte_() == '-' {
			self.at += 1
		}
		if self.digits() == 0 {
			return self.fail("a digit"), false
		}
	}
	return "", true
}

// The eight bytes of `text` from `at`, the first in the lowest bits.
func load64(text string, at int) uint64 {
	text = text[at : at+8]
	return uint64(text[0]) | uint64(text[1])<<8 | uint64(text[2])<<16 | uint64(text[3])<<24 |
		uint64(text[4])<<32 | uint64(text[5])<<40 | uint64(text[6])<<48 | uint64(text[7])<<56
}

// The high bit of the first of the eight bytes that is a control character, a quote or a backslash, or zero.
func attention(word uint64) uint64 {
	const ones = 0x0101_0101_0101_0101
	const highs = 0x8080_8080_8080_8080
	// A byte below 0x20 borrows into its high bit; so does a zero byte after the XOR with a quote or a backslash.
	// A borrow can mark a later byte too, but only after a byte that is marked rightly.
	quotes := word ^ (ones * '"')
	backslashes := word ^ (ones * '\\')
	marks := (word - ones*0x20) | (quotes - ones) | (backslashes - ones)
	return marks &^ word & highs
}

// The position of the first control character, quote or backslash from `at`,
// or of the last seven bytes or fewer, which are left to the byte loop.
func skipPlain(text string, at int) int {
	for at+8 <= len(text) {
		if marks := attention(load64(text, at)); marks != 0 {
			return at + bits.TrailingZeros64(marks)/8
		}
		at += 8
	}
	return at
}

// Writes the content of a string.
func escape(output *[]byte, text string) {
	const digits = "0123456789abcdef"
	start := 0
	for at := 0; at < len(text); at++ {
		// Steps over the bytes that need no escape eight at a time, which the loop would step over one by one.
		at = skipPlain(text, at)
		if at == len(text) {
			break
		}
		byte_ := text[at]
		if byte_ >= 0x20 && byte_ != '"' && byte_ != '\\' {
			continue
		}
		*output = append(*output, text[start:at]...)
		start = at + 1
		switch byte_ {
		case '"':
			*output = append(*output, "\\\""...)
		case '\\':
			*output = append(*output, "\\\\"...)
		case '\n':
			*output = append(*output, "\\n"...)
		case '\r':
			*output = append(*output, "\\r"...)
		case '\t':
			*output = append(*output, "\\t"...)
		default:
			*output = append(*output, "\\u00"...)
			*output = append(*output, digits[byte_>>4])
			*output = append(*output, digits[byte_&15])
		}
	}
	*output = append(*output, text[start:]...)
}

// So much output is gathered before it is passed on.
const buffered = 1 << 16

// Writes nested objects and arrays, and puts the commas between their entries.
type Writer struct {
	output     []byte
	needsComma bool
	target     *bufio.Writer
}

func NewWriter(target *bufio.Writer) *Writer {
	return &Writer{output: make([]byte, 0, 2*buffered), needsComma: false, target: target}
}

func (self *Writer) Flush() {
	// `write_all` on the unbuffered target: the `bufio.Writer` is flushed with it.
	if _, err := self.target.Write(self.output); err != nil {
		panic("the results can be written")
	}
	if err := self.target.Flush(); err != nil {
		panic("the results can be written")
	}
	self.output = self.output[:0]
}

// Ends one result.
func (self *Writer) EndLine() {
	self.output = append(self.output, '\n')
	self.needsComma = false
}

func (self *Writer) separate() {
	if len(self.output) > buffered {
		self.Flush()
	}
	if self.needsComma {
		self.output = append(self.output, ',')
	}
	self.needsComma = true
}

// `{` or `[`
func (self *Writer) Open(bracket rune) {
	self.separate()
	self.output = utf8.AppendRune(self.output, bracket)
	self.needsComma = false
}

func (self *Writer) Close(bracket rune) {
	self.output = utf8.AppendRune(self.output, bracket)
	self.needsComma = true
}

func (self *Writer) Key(key string) {
	self.separate()
	self.output = append(self.output, '"')
	escape(&self.output, key)
	self.output = append(self.output, "\":"...)
	self.needsComma = false
}

func (self *Writer) String(text string) {
	self.separate()
	self.output = append(self.output, '"')
	rest := text
	for len(rest) > buffered {
		end := buffered
		for !utf8.RuneStart(rest[end]) {
			end -= 1
		}
		escape(&self.output, rest[:end])
		self.Flush()
		rest = rest[end:]
	}
	escape(&self.output, rest)
	self.output = append(self.output, '"')
}

func (self *Writer) Boolean(value bool) {
	self.separate()
	if value {
		self.output = append(self.output, "true"...)
	} else {
		self.output = append(self.output, "false"...)
	}
}

// JSON has no infinite numbers, which are written as `null` like JavaScript does.
func (self *Writer) Number(value float64) {
	self.separate()
	if math.IsInf(value, 0) || math.IsNaN(value) {
		self.output = append(self.output, "null"...)
	} else {
		self.output = append(self.output, toString(value)...)
	}
}

func (self *Writer) Null() {
	self.separate()
	self.output = append(self.output, "null"...)
}

func (self *Writer) Strings(texts []string) {
	self.Open('[')
	for _, text := range texts {
		self.String(text)
	}
	self.Close(']')
}

// `f64::to_string`, as the Rattle standard library's `Display for f64` prints it: the fewest digits that are read
// back as the float, never with an exponent, `NaN`, `inf` and `-inf`, and `-0` for negative zero.
func toString(value float64) string {
	bits := math.Float64bits(value)
	isNonnegative := bits < 0x8000_0000_0000_0000
	if math.IsNaN(value) {
		return "NaN"
	}
	if math.IsInf(value, 0) {
		if isNonnegative {
			return "inf"
		}
		return "-inf"
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}
