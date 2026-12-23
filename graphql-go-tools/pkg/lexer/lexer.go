// Package lexer contains the logic to turn an ast.Input into lexed tokens
package lexer

import (
	"bytes"

	"github.com/wundergraph/graphql-go-tools/v2/pkg/ast"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/keyword"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/runes"
	"github.com/wundergraph/graphql-go-tools/v2/pkg/lexer/token"
)

// Lexer emits tokens from a input reader
type Lexer struct {
	input *ast.Input
}

func (l *Lexer) SetInput(input *ast.Input) {
	l.input = input
}

// Read emits the next token
func (l *Lexer) Read() (tok token.Token) {

	var next byte

	for {
		tok.SetStart(l.input.InputPosition, l.input.TextPosition)
		next = l.readRune()
		if !l.byteIsWhitespace(next) {
			break
		}
	}

	if l.matchSingleRuneToken(next, &tok) {
		return
	}

	switch next {
	case runes.HASHTAG:
		l.readComment(&tok)
		return
	case runes.QUOTE:
		l.readString(&tok)
		return
	case runes.DOT:
		l.readDotOrSpread(&tok)
		return
	}

	if runeIsDigit(next) {
		l.readDigit(&tok)
		return
	}

	l.readIdent()
	tok.Keyword = keyword.IDENT
	tok.SetEnd(l.input.InputPosition, l.input.TextPosition)
	return
}

func (l *Lexer) matchSingleRuneToken(r byte, tok *token.Token) bool {

	switch r {
	case runes.EOF:
		tok.Keyword = keyword.EOF
	case runes.PIPE:
		tok.Keyword = keyword.PIPE
	case runes.EQUALS:
		tok.Keyword = keyword.EQUALS
	case runes.AT:
		tok.Keyword = keyword.AT
	case runes.COLON:
		tok.Keyword = keyword.COLON
	case runes.BANG:
		tok.Keyword = keyword.BANG
	case runes.LPAREN:
		tok.Keyword = keyword.LPAREN
	case runes.RPAREN:
		tok.Keyword = keyword.RPAREN
	case runes.LBRACE:
		tok.Keyword = keyword.LBRACE
	case runes.RBRACE:
		tok.Keyword = keyword.RBRACE
	case runes.LBRACK:
		tok.Keyword = keyword.LBRACK
	case runes.RBRACK:
		tok.Keyword = keyword.RBRACK
	case runes.AND:
		tok.Keyword = keyword.AND
	case runes.SUB:
		tok.Keyword = keyword.SUB
	case runes.DOLLAR:
		tok.Keyword = keyword.DOLLAR
	default:
		return false
	}

	tok.SetEnd(l.input.InputPosition, l.input.TextPosition)

	return true
}

func (l *Lexer) readIdent() {
	for {
		if l.input.InputPosition < l.input.Length {
			if !l.runeIsIdent(l.input.RawBytes[l.input.InputPosition]) {
				return
			}
			l.input.TextPosition.CharStart++
			l.input.InputPosition++
		} else {
			return
		}
	}
}

func (l *Lexer) readDotOrSpread(tok *token.Token) {

	isSpread := l.peekEquals(false, runes.DOT, runes.DOT)

	if isSpread {
		l.swallowAmount(2)
		tok.Keyword = keyword.SPREAD
	} else {
		tok.Keyword = keyword.DOT
	}

	tok.SetEnd(l.input.InputPosition, l.input.TextPosition)
}

func (l *Lexer) readComment(tok *token.Token) {

	tok.Keyword = keyword.COMMENT
	tok.SetEnd(l.input.InputPosition, l.input.TextPosition)

	for {
		next := l.readRune()
		switch next {
		case runes.EOF:
			return
		case runes.CARRIAGERETURN, runes.LINETERMINATOR:
			if l.peekRune(true) != runes.HASHTAG {
				return
			}
		default:
			tok.SetEnd(l.input.InputPosition, l.input.TextPosition)
		}
	}
}

func (l *Lexer) readString(tok *token.Token) {

	if l.peekEquals(false, runes.QUOTE, runes.QUOTE) {
		l.swallowAmount(2)
		l.readBlockString(tok)
	} else {
		l.readSingleLineString(tok)
	}
}

func (l *Lexer) swallowAmount(amount int) {
	for range amount {
		l.readRune()
	}
}

func (l *Lexer) peekEquals(ignoreWhitespace bool, equals ...byte) bool {

	var whitespaceOffset int
	if ignoreWhitespace {
		whitespaceOffset = l.peekWhitespaceLength()
	}

	start := l.input.InputPosition + whitespaceOffset
	end := l.input.InputPosition + len(equals) + whitespaceOffset

	if end > l.input.Length {
		return false
	}

	for i := range equals {
		if l.input.RawBytes[start+i] != equals[i] {
			return false
		}
	}

	return true
}

func (l *Lexer) peekWhitespaceLength() (amount int) {
	for i := l.input.InputPosition; i < l.input.Length; i++ {
		if l.byteIsWhitespace(l.input.RawBytes[i]) {
			amount++
		} else {
			break
		}
	}

	return amount
}

func (l *Lexer) readDigit(tok *token.Token) {

	var r byte
	for {
		r = l.peekRune(false)
		if !runeIsDigit(r) {
			break
		}
		l.readRune()
	}

	hasExponent := r == runes.EXPONENT_LOWER || r == runes.EXPONENT_UPPER
	isFloat := r == runes.DOT || hasExponent

	if isFloat {
		l.readRune()
		l.readFloat(hasExponent, tok)
		return
	}

	tok.Keyword = keyword.INTEGER
	tok.SetEnd(l.input.InputPosition, l.input.TextPosition)
}

func (l *Lexer) readFloat(hasReadExponentAlready bool, tok *token.Token) {

	var r byte
	for {
		r = l.peekRune(false)
		if !runeIsDigit(r) {
			break
		}
		l.readRune()
	}

	if hasReadExponentAlready {
		float := keyword.FLOAT
		tok.Keyword = float
		tok.SetEnd(l.input.InputPosition, l.input.TextPosition)
		return
	}

	optionalExponent := l.peekRune(false)
	if optionalExponent == runes.EXPONENT_LOWER || optionalExponent == runes.EXPONENT_UPPER {
		l.readRune()
	}

	optionalPlusMinus := l.peekRune(false)
	if optionalPlusMinus == runes.SUB || optionalPlusMinus == runes.ADD {
		l.readRune()
	}

	for {
		r = l.peekRune(false)
		if !runeIsDigit(r) {
			break
		}
		l.readRune()
	}

	float := keyword.FLOAT
	tok.Keyword = float
	tok.SetEnd(l.input.InputPosition, l.input.TextPosition)
}

func (l *Lexer) readRune() (r byte) {

	if l.input.InputPosition < l.input.Length {
		r = l.input.RawBytes[l.input.InputPosition]

		if r == runes.LINETERMINATOR {
			l.input.TextPosition.LineStart++
			l.input.TextPosition.CharStart = 1
		} else {
			l.input.TextPosition.CharStart++
		}

		l.input.InputPosition++
	} else {
		r = runes.EOF
	}

	return
}

func (l *Lexer) peekRune(ignoreWhitespace bool) (r byte) {

	for i := l.input.InputPosition; i < l.input.Length; i++ {
		r = l.input.RawBytes[i]
		if !ignoreWhitespace {
			return r
		} else if !l.byteIsWhitespace(r) {
			return r
		}
	}

	return runes.EOF
}

func (l *Lexer) runeIsIdent(r byte) bool {

	switch {
	case r >= 'a' && r <= 'z':
		return true
	case r >= 'A' && r <= 'Z':
		return true
	case r >= '0' && r <= '9':
		return true
	case r == runes.SUB:
		return true
	case r == runes.UNDERSCORE:
		return true
	default:
		return false
	}
}

func runeIsDigit(r byte) bool {
	switch {
	case r >= '0' && r <= '9':
		return true
	default:
		return false
	}
}

func (l *Lexer) byteIsWhitespace(r byte) bool {
	switch r {
	case runes.SPACE, runes.TAB, runes.CARRIAGERETURN, runes.LINETERMINATOR, runes.COMMA:
		return true
	default:
		return false
	}
}

// readBlockString reads a block string after its opening quotes, see
// https://spec.graphql.org/draft/#BlockString. The literal is the text without
// the whitespace around it.
func (l *Lexer) readBlockString(tok *token.Token) {
	tok.Keyword = keyword.BLOCKSTRING

	tok.SetStart(l.input.InputPosition, l.input.TextPosition)
	tok.TextPosition.CharStart -= 3

	quoteCount := 0
	closed := false

	// A null byte is content, so the end of the input is found by position.
	for !closed && l.input.InputPosition < l.input.Length {
		switch l.readRune() {
		case runes.QUOTE:
			quoteCount++
			closed = quoteCount == 3
		case runes.BACKSLASH:
			quoteCount = 0
			if l.peekEquals(false, runes.QUOTE, runes.QUOTE, runes.QUOTE) {
				l.swallowAmount(3)
			}
		default:
			quoteCount = 0
		}
	}

	end := l.input.InputPosition
	if closed {
		end -= 3
	}
	tok.SetEnd(end, l.input.TextPosition)

	content := l.input.RawBytes[tok.Literal.Start:end]
	text := bytes.TrimLeft(content, blockStringWhitespace)
	tok.Literal.Start += uint32(len(content) - len(text))
	tok.Literal.End = tok.Literal.Start + uint32(len(bytes.TrimRight(text, blockStringWhitespace)))
}

const blockStringWhitespace = " \t\r\n"

func (l *Lexer) readSingleLineString(tok *token.Token) {
	tok.Keyword = keyword.STRING

	tok.SetStart(l.input.InputPosition, l.input.TextPosition)
	tok.TextPosition.CharStart -= 1

	escaped := false

	for {
		// A null byte is content, so the end of the input is found by position.
		if l.input.InputPosition >= l.input.Length {
			tok.SetEnd(l.input.InputPosition, l.input.TextPosition)
			return
		}
		next := l.readRune()
		switch next {
		case runes.SPACE, runes.TAB:
			escaped = false
		case runes.QUOTE, runes.CARRIAGERETURN, runes.LINETERMINATOR:
			if escaped {
				escaped = !escaped
				continue
			}

			tok.SetEnd(l.input.InputPosition-1, l.input.TextPosition)
			return
		case runes.BACKSLASH:
			escaped = !escaped
		default:
			escaped = false
		}
	}
}
