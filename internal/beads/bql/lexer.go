package bql

import (
	"unicode"
	"unicode/utf8"
)

// Lexer tokenizes BQL input. It walks bytes, so token positions are byte
// offsets, but reads a non-ASCII character as one unit: a letter, digit or
// combining mark belongs to an identifier, so unquoted values such as größe or
// fête keep the text as typed (as bd query does from bd 1.4.0, #7539).
type Lexer struct {
	input string
	pos   int  // current position in input
	ch    byte // current character under examination
}

// NewLexer creates a new lexer for the input string.
func NewLexer(input string) *Lexer {
	l := &Lexer{input: input}
	l.readChar()
	return l
}

// NextToken returns the next token from the input.
func (l *Lexer) NextToken() Token {
	l.skipWhitespace()

	tok := Token{Pos: l.pos}

	switch l.ch {
	case '(':
		tok.Type = TokenLParen
		tok.Literal = "("
	case ')':
		tok.Type = TokenRParen
		tok.Literal = ")"
	case ',':
		tok.Type = TokenComma
		tok.Literal = ","
	case '=':
		tok.Type = TokenEq
		tok.Literal = "="
	case '!':
		if l.peekChar() == '=' {
			l.readChar()
			tok.Type = TokenNeq
			tok.Literal = "!="
		} else if l.peekChar() == '~' {
			l.readChar()
			tok.Type = TokenNotContains
			tok.Literal = "!~"
		} else {
			tok.Type = TokenIllegal
			tok.Literal = string(l.ch)
		}
	case '<':
		if l.peekChar() == '=' {
			l.readChar()
			tok.Type = TokenLte
			tok.Literal = "<="
		} else {
			tok.Type = TokenLt
			tok.Literal = "<"
		}
	case '>':
		if l.peekChar() == '=' {
			l.readChar()
			tok.Type = TokenGte
			tok.Literal = ">="
		} else {
			tok.Type = TokenGt
			tok.Literal = ">"
		}
	case '~':
		tok.Type = TokenContains
		tok.Literal = "~"
	case '*':
		tok.Type = TokenStar
		tok.Literal = "*"
	case '"', '\'':
		tok.Type = TokenString
		tok.Literal = l.readString(l.ch)
		return tok
	case 0:
		tok.Type = TokenEOF
		tok.Literal = ""
		return tok
	default:
		if isIdentStartChar(l.ch) || l.atUnicodeLetter() {
			tok.Literal = l.readIdentifier()
			tok.Type = LookupKeyword(tok.Literal)
			return tok
		} else if isDigit(l.ch) || (l.ch == '-' && isDigit(l.peekChar())) {
			tok.Literal = l.readNumber()
			tok.Type = TokenNumber
			return tok
		} else if l.ch >= utf8.RuneSelf {
			// Report the whole character, not its first byte.
			r, width := l.currentRune()
			tok.Type = TokenIllegal
			tok.Literal = string(r)
			l.skipBytes(width - 1)
		} else {
			tok.Type = TokenIllegal
			tok.Literal = string(l.ch)
		}
	}

	l.readChar()
	return tok
}

// readChar reads the next character and advances position.
func (l *Lexer) readChar() {
	if l.pos >= len(l.input) {
		l.ch = 0
	} else {
		l.ch = l.input[l.pos]
	}
	l.pos++
}

// peekChar returns the next character without advancing.
func (l *Lexer) peekChar() byte {
	if l.pos >= len(l.input) {
		return 0
	}
	return l.input[l.pos]
}

// skipWhitespace advances past whitespace characters.
func (l *Lexer) skipWhitespace() {
	for l.ch == ' ' || l.ch == '\t' || l.ch == '\n' || l.ch == '\r' {
		l.readChar()
	}
}

// readIdentifier reads an identifier.
func (l *Lexer) readIdentifier() string {
	start := l.pos - 1
	for {
		if isIdentChar(l.ch) {
			l.readChar()
			continue
		}
		if l.ch >= utf8.RuneSelf {
			if r, width := l.currentRune(); isUnicodeIdentRune(r) {
				l.skipBytes(width)
				continue
			}
		}
		return l.input[start : l.pos-1]
	}
}

// currentRune decodes the character starting at the current byte. Invalid
// UTF-8 decodes as utf8.RuneError with width 1.
func (l *Lexer) currentRune() (rune, int) {
	if l.ch < utf8.RuneSelf {
		return rune(l.ch), 1
	}
	return utf8.DecodeRuneInString(l.input[l.pos-1:])
}

// skipBytes advances past n bytes.
func (l *Lexer) skipBytes(n int) {
	for range n {
		l.readChar()
	}
}

// atUnicodeLetter reports whether the current byte starts a non-ASCII letter.
func (l *Lexer) atUnicodeLetter() bool {
	if l.ch < utf8.RuneSelf {
		return false
	}
	r, _ := l.currentRune()
	return r != utf8.RuneError && unicode.IsLetter(r)
}

// isUnicodeIdentRune reports whether a non-ASCII r can continue an
// identifier: a letter, digit or combining mark.
func isUnicodeIdentRune(r rune) bool {
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
}

// isIdentStartChar returns true if c can start an identifier.
// Identifiers can start with letters, _, or these special characters: . / @ # +
func isIdentStartChar(c byte) bool {
	return isLetter(c) ||
		c == '.' || c == '/' || c == '@' ||
		c == '#' || c == '+'
}

// isIdentChar returns true if c can appear in an identifier.
// Allowed: letters, digits, and these special characters: _ - : . / @ # +
func isIdentChar(c byte) bool {
	return isLetter(c) || isDigit(c) ||
		c == '_' || c == '-' || c == ':' ||
		c == '.' || c == '/' || c == '@' ||
		c == '#' || c == '+'
}

// readString reads a quoted string (supports both " and ').
func (l *Lexer) readString(quote byte) string {
	l.readChar() // skip opening quote
	start := l.pos - 1
	for l.ch != quote && l.ch != 0 {
		l.readChar()
	}
	str := l.input[start : l.pos-1]
	if l.ch == quote {
		l.readChar() // skip closing quote
	}
	return str
}

// readNumber reads a number (including negative numbers and date/time offsets like -7d, -24h, -3m).
func (l *Lexer) readNumber() string {
	start := l.pos - 1
	if l.ch == '-' {
		l.readChar()
	}
	for isDigit(l.ch) {
		l.readChar()
	}
	// Support time offset formats: -7d (days), -24h (hours), -3m (months)
	if l.ch == 'd' || l.ch == 'D' || l.ch == 'h' || l.ch == 'H' || l.ch == 'm' || l.ch == 'M' {
		l.readChar()
	}
	return l.input[start : l.pos-1]
}

// isLetter returns true if c is a letter or underscore.
func isLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

// isDigit returns true if c is a digit.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}
