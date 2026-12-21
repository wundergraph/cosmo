// Splits GraphQL text into tokens. The error messages are those of graphql-js, which users already know.
package syntax

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

type TokenKind uint8

const (
	TokenKindEnd TokenKind = iota
	TokenKindBang
	TokenKindDollar
	TokenKindAmpersand
	TokenKindParenOpen
	TokenKindParenClose
	TokenKindSpread
	TokenKindColon
	TokenKindEquals
	TokenKindAt
	TokenKindBracketOpen
	TokenKindBracketClose
	TokenKindBraceOpen
	TokenKindPipe
	TokenKindBraceClose
	TokenKindName
	TokenKindInt
	TokenKindFloat
	TokenKindString
	TokenKindBlockString
)

func (k TokenKind) Label() string {
	switch k {
	case TokenKindEnd:
		return "<EOF>"
	case TokenKindBang:
		return "\"!\""
	case TokenKindDollar:
		return "\"$\""
	case TokenKindAmpersand:
		return "\"&\""
	case TokenKindParenOpen:
		return "\"(\""
	case TokenKindParenClose:
		return "\")\""
	case TokenKindSpread:
		return "\"...\""
	case TokenKindColon:
		return "\":\""
	case TokenKindEquals:
		return "\"=\""
	case TokenKindAt:
		return "\"@\""
	case TokenKindBracketOpen:
		return "\"[\""
	case TokenKindBracketClose:
		return "\"]\""
	case TokenKindBraceOpen:
		return "\"{\""
	case TokenKindPipe:
		return "\"|\""
	case TokenKindBraceClose:
		return "\"}\""
	case TokenKindName:
		return "Name"
	case TokenKindInt:
		return "Int"
	case TokenKindFloat:
		return "Float"
	case TokenKindString:
		return "String"
	case TokenKindBlockString:
		return "BlockString"
	}
	panic("unreachable")
}

func (k TokenKind) hasText() bool {
	switch k {
	case TokenKindName, TokenKindInt, TokenKindFloat, TokenKindString, TokenKindBlockString:
		return true
	}
	return false
}

type Token struct {
	Kind TokenKind
	// The name, number or string value. Empty for punctuation.
	Text Sym
}

func Describe(token Token, interner *Interner) string {
	output := token.Kind.Label()
	if token.Kind.hasText() {
		output += " \""
		output += interner.Text(token.Text)
		output += "\""
	}
	return output
}

type Lexer struct {
	source   string
	position int
}

const nameStart uint8 = 1
const digit uint8 = 2
const ignored uint8 = 4

var classes = classes_()

func classes_() [256]uint8 {
	var table [256]uint8
	byte_ := 0
	for byte_ < 256 {
		character := uint8(byte_)
		if (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') || character == '_' {
			table[byte_] = nameStart
		} else if character >= '0' && character <= '9' {
			table[byte_] = digit
		} else if character == ' ' || character == '\t' || character == '\n' || character == '\r' || character == ',' {
			table[byte_] = ignored
		}
		byte_ += 1
	}
	return table
}

func hexDigit(byte_ uint8) (uint32, bool) {
	switch {
	case byte_ >= '0' && byte_ <= '9':
		return uint32(byte_ - '0'), true
	case byte_ >= 'a' && byte_ <= 'f':
		return uint32(byte_-'a') + 10, true
	case byte_ >= 'A' && byte_ <= 'F':
		return uint32(byte_-'A') + 10, true
	}
	return 0, false
}

func isASCIIDigit(byte_ uint8) bool {
	return byte_ >= '0' && byte_ <= '9'
}

func NewLexer(source string) Lexer {
	return Lexer{source: source, position: 0}
}

// The byte at `at`, or zero past the end. A zero byte inside the text is never valid where this is used.
func (l *Lexer) byte(at int) uint8 {
	bytes := l.source
	if at < len(bytes) {
		return bytes[at]
	}
	return 0
}

func (l *Lexer) describeCharacter(at int) string {
	if at >= len(l.source) {
		return "<EOF>"
	}
	character, _ := utf8.DecodeRuneInString(l.source[at:])
	switch {
	case character == '"':
		return "'\"'"
	case character >= ' ' && character <= '~':
		return "\"" + string(character) + "\""
	default:
		return fmt.Sprintf("U+%04X", uint32(character))
	}
}

func (l *Lexer) Next(interner *Interner) (Token, string, bool) {
	source := l.source
	bytes := source
	position := l.position
	for position < len(bytes) {
		byte_ := bytes[position]
		class := classes[byte_]
		if class == ignored {
			position += 1
			continue
		}
		if class == nameStart {
			start := position
			position += 1
			for position < len(bytes) && classes[bytes[position]]&(nameStart|digit) != 0 {
				position += 1
			}
			l.position = position
			return Token{Kind: TokenKindName, Text: interner.Intern(source[start:position])}, "", true
		}
		var kind TokenKind
		switch {
		case byte_ == '#':
			for position < len(bytes) && bytes[position] != '\n' && bytes[position] != '\r' {
				position += 1
			}
			continue
		case byte_ == '!':
			kind = TokenKindBang
		case byte_ == '$':
			kind = TokenKindDollar
		case byte_ == '&':
			kind = TokenKindAmpersand
		case byte_ == '(':
			kind = TokenKindParenOpen
		case byte_ == ')':
			kind = TokenKindParenClose
		case byte_ == ':':
			kind = TokenKindColon
		case byte_ == '=':
			kind = TokenKindEquals
		case byte_ == '@':
			kind = TokenKindAt
		case byte_ == '[':
			kind = TokenKindBracketOpen
		case byte_ == ']':
			kind = TokenKindBracketClose
		case byte_ == '{':
			kind = TokenKindBraceOpen
		case byte_ == '|':
			kind = TokenKindPipe
		case byte_ == '}':
			kind = TokenKindBraceClose
		case byte_ == '.' && l.byte(position+1) == '.' && l.byte(position+2) == '.':
			l.position = position + 3
			return Token{Kind: TokenKindSpread, Text: Empty}, "", true
		case byte_ == '"':
			l.position = position
			if l.byte(position+1) == '"' && l.byte(position+2) == '"' {
				return l.blockString(interner)
			}
			return l.string(interner)
		// The byte order mark.
		case byte_ == 0xEF && l.byte(position+1) == 0xBB && l.byte(position+2) == 0xBF:
			position += 3
			continue
		default:
			if class == digit || byte_ == '-' {
				l.position = position
				return l.number(interner)
			}
			if byte_ == '\'' {
				return Token{}, "Unexpected single quote character ('), did you mean to use a double quote (\")?", false
			}
			return Token{}, "Unexpected character: " + l.describeCharacter(position) + ".", false
		}
		l.position = position + 1
		return Token{Kind: kind, Text: Empty}, "", true
	}
	l.position = position
	return Token{Kind: TokenKindEnd, Text: Empty}, "", true
}

func (l *Lexer) digits(start int) (int, string, bool) {
	position := start
	for isASCIIDigit(l.byte(position)) {
		position += 1
	}
	if position == start {
		return 0, "Invalid number, expected digit but got: " + l.describeCharacter(start) + ".", false
	}
	return position, "", true
}

func (l *Lexer) number(interner *Interner) (Token, string, bool) {
	start := l.position
	position := start
	kind := TokenKindInt
	if l.byte(position) == '-' {
		position += 1
	}
	if l.byte(position) == '0' {
		position += 1
		if isASCIIDigit(l.byte(position)) {
			return Token{}, "Invalid number, unexpected digit after 0: " + l.describeCharacter(position) + ".", false
		}
	} else {
		var err string
		var ok bool
		if position, err, ok = l.digits(position); !ok {
			return Token{}, err, false
		}
	}
	if l.byte(position) == '.' {
		kind = TokenKindFloat
		var err string
		var ok bool
		if position, err, ok = l.digits(position + 1); !ok {
			return Token{}, err, false
		}
	}
	if l.byte(position) == 'e' || l.byte(position) == 'E' {
		kind = TokenKindFloat
		position += 1
		if l.byte(position) == '+' || l.byte(position) == '-' {
			position += 1
		}
		var err string
		var ok bool
		if position, err, ok = l.digits(position); !ok {
			return Token{}, err, false
		}
	}
	following := l.byte(position)
	if following == '.' || classes[following] == nameStart {
		return Token{}, "Invalid number, expected digit but got: " + l.describeCharacter(position) + ".", false
	}
	l.position = position
	return Token{Kind: kind, Text: interner.Intern(l.source[start:position])}, "", true
}

func (l *Lexer) string(interner *Interner) (Token, string, bool) {
	source := l.source
	bytes := source
	start := l.position + 1
	position := start
loop:
	for position < len(bytes) {
		switch bytes[position] {
		case '"':
			l.position = position + 1
			return Token{Kind: TokenKindString, Text: interner.Intern(source[start:position])}, "", true
		case '\\':
			return l.escapedString(interner, start, position)
		case '\n', '\r':
			break loop
		default:
			position += 1
		}
	}
	return Token{}, "Unterminated string.", false
}

func (l *Lexer) escapedString(interner *Interner, start int, escape int) (Token, string, bool) {
	source := l.source
	bytes := source
	var value strings.Builder
	value.WriteString(source[start:escape])
	position := escape
	chunk := escape
loop:
	for position < len(bytes) {
		switch bytes[position] {
		case '"':
			value.WriteString(source[chunk:position])
			l.position = position + 1
			return Token{Kind: TokenKindString, Text: interner.Intern(value.String())}, "", true
		case '\\':
			value.WriteString(source[chunk:position])
			character, size, err, ok := l.escape(position)
			if !ok {
				return Token{}, err, false
			}
			value.WriteRune(character)
			position += size
			chunk = position
		case '\n', '\r':
			break loop
		default:
			position += 1
		}
	}
	return Token{}, "Unterminated string.", false
}

// The source from `start`, cut after `count` characters.
func (l *Lexer) excerpt(start int, count int) string {
	rest := l.source[start:]
	nth := 0
	for end := range rest {
		if nth == count {
			return rest[:end]
		}
		nth += 1
	}
	return rest
}

func (l *Lexer) fixedCode(at int) (uint32, bool) {
	var code uint32 = 0
	for offset := range 4 {
		digit, ok := hexDigit(l.byte(at + offset))
		if !ok {
			return 0, false
		}
		code = code<<4 | digit
	}
	return code, true
}

// `char::from_u32`: a scalar value, which is no surrogate and no more than U+10FFFF.
func charFromU32(code uint32) (rune, bool) {
	if code > utf8.MaxRune || !utf8.ValidRune(rune(code)) {
		return 0, false
	}
	return rune(code), true
}

func (l *Lexer) escape(position int) (rune, int, string, bool) {
	var character rune
	switch l.byte(position + 1) {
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
		return l.unicodeEscape(position)
	default:
		return 0, 0, "Invalid character escape sequence: \"" + l.excerpt(position, 2) + "\".", false
	}
	return character, 2, "", true
}

func (l *Lexer) unicodeEscape(position int) (rune, int, string, bool) {
	if l.byte(position+2) == '{' {
		var code uint32 = 0
		size := 3
		for size < 12 {
			byte_ := l.byte(position + size)
			size += 1
			if byte_ == '}' {
				if size < 5 {
					break
				}
				character, ok := charFromU32(code)
				if ok {
					return character, size, "", true
				}
				break
			}
			// Eight digits fit, and a value over the range of `char` is refused above.
			digit, ok := hexDigit(byte_)
			if ok && code < 1<<27 {
				code = code<<4 | digit
			} else {
				break
			}
		}
		return 0, 0, "Invalid Unicode escape sequence: \"" + l.excerpt(position, size) + "\".", false
	}
	if code, ok := l.fixedCode(position + 2); ok {
		if character, ok := charFromU32(code); ok {
			return character, 6, "", true
		}
		if code < 0xDC00 && l.byte(position+6) == '\\' && l.byte(position+7) == 'u' {
			if low, ok := l.fixedCode(position + 8); ok {
				if low >= 0xDC00 && low < 0xE000 {
					combined := 0x10000 + ((code - 0xD800) << 10) + (low - 0xDC00)
					if character, ok := charFromU32(combined); ok {
						return character, 12, "", true
					}
				}
			}
		}
	}
	return 0, 0, "Invalid Unicode escape sequence: \"" + l.excerpt(position, 6) + "\".", false
}

func (l *Lexer) blockString(interner *Interner) (Token, string, bool) {
	source := l.source
	bytes := source
	start := l.position + 3
	position := start
	isPlain := true
	for position < len(bytes) {
		switch {
		case bytes[position] == '"' && l.byte(position+1) == '"' && l.byte(position+2) == '"':
			l.position = position + 3
			raw := source[start:position]
			var text Sym
			if isPlain {
				// A single line keeps its spaces, unless it has nothing else.
				allBlank := true
				for index := range len(raw) {
					if !isBlank(raw[index]) {
						allBlank = false
						break
					}
				}
				if allBlank {
					text = Empty
				} else {
					text = interner.Intern(raw)
				}
			} else {
				text = interner.Intern(dedent(strings.ReplaceAll(raw, "\\\"\"\"", "\"\"\"")))
			}
			return Token{Kind: TokenKindBlockString, Text: text}, "", true
		case bytes[position] == '\\' &&
			l.byte(position+1) == '"' &&
			l.byte(position+2) == '"' &&
			l.byte(position+3) == '"':
			isPlain = false
			position += 4
		case bytes[position] == '\n' || bytes[position] == '\r':
			isPlain = false
			position += 1
		default:
			position += 1
		}
	}
	return Token{}, "Unterminated string.", false
}

func isBlank(byte_ uint8) bool {
	return byte_ == ' ' || byte_ == '\t'
}

// Splits at `\n`, `\r\n` and a lone `\r`.
func splitLines(text string) []string {
	bytes := text
	var lines []string
	start := 0
	at := 0
	for at < len(bytes) {
		if bytes[at] == '\n' || bytes[at] == '\r' {
			lines = append(lines, text[start:at])
			if bytes[at] == '\r' && at+1 < len(bytes) && bytes[at+1] == '\n' {
				at += 1
			}
			start = at + 1
		}
		at += 1
	}
	lines = append(lines, text[start:])
	return lines
}

// The value of a block string: without its common indent and its blank first and last lines.
func dedent(raw string) string {
	lines := splitLines(raw)
	common := math.MaxInt
	first := math.MaxInt
	last := 0
	for index, line := range lines {
		indent := 0
		for indent < len(line) && isBlank(line[indent]) {
			indent += 1
		}
		if indent == len(line) {
			continue
		}
		if first == math.MaxInt {
			first = index
		}
		last = index
		if index != 0 && indent < common {
			common = indent
		}
	}
	var output strings.Builder
	output.Grow(len(raw))
	if first == math.MaxInt {
		return output.String()
	}
	for index := first; index <= last; index++ {
		line := lines[index]
		if index > first {
			output.WriteByte('\n')
		}
		if index == 0 {
			output.WriteString(line)
		} else if common < len(line) {
			output.WriteString(line[common:])
		}
	}
	return output.String()
}
