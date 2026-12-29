//! Splits GraphQL text into tokens. The error messages are those of graphql-js, which users already know.
use crate::interner::{Interner, Sym};
use crate::names;

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum TokenKind {
    End,
    Bang,
    Dollar,
    Ampersand,
    ParenOpen,
    ParenClose,
    Spread,
    Colon,
    Equals,
    At,
    BracketOpen,
    BracketClose,
    BraceOpen,
    Pipe,
    BraceClose,
    Name,
    Int,
    Float,
    String,
    BlockString,
}

impl TokenKind {
    pub fn label(self) -> &'static str {
        match self {
            TokenKind::End => "<EOF>",
            TokenKind::Bang => "\"!\"",
            TokenKind::Dollar => "\"$\"",
            TokenKind::Ampersand => "\"&\"",
            TokenKind::ParenOpen => "\"(\"",
            TokenKind::ParenClose => "\")\"",
            TokenKind::Spread => "\"...\"",
            TokenKind::Colon => "\":\"",
            TokenKind::Equals => "\"=\"",
            TokenKind::At => "\"@\"",
            TokenKind::BracketOpen => "\"[\"",
            TokenKind::BracketClose => "\"]\"",
            TokenKind::BraceOpen => "\"{\"",
            TokenKind::Pipe => "\"|\"",
            TokenKind::BraceClose => "\"}\"",
            TokenKind::Name => "Name",
            TokenKind::Int => "Int",
            TokenKind::Float => "Float",
            TokenKind::String => "String",
            TokenKind::BlockString => "BlockString",
        }
    }

    fn has_text(self) -> bool {
        matches!(
            self,
            TokenKind::Name | TokenKind::Int | TokenKind::Float | TokenKind::String | TokenKind::BlockString
        )
    }
}

#[derive(Clone, Copy, Debug)]
pub struct Token {
    pub kind: TokenKind,
    /// The name, number or string value. Empty for punctuation.
    pub text: Sym,
}

pub fn describe(token: Token, interner: &Interner) -> String {
    let mut output = String::from(token.kind.label());
    if token.kind.has_text() {
        output.push_str(" \"");
        output.push_str(interner.text(token.text));
        output.push('"');
    }
    output
}

pub struct Lexer<'a> {
    source: &'a str,
    position: usize,
}

const NAME_START: u8 = 1;
const DIGIT: u8 = 2;
const IGNORED: u8 = 4;

const CLASSES: [u8; 256] = classes();

const fn classes() -> [u8; 256] {
    let mut table = [0u8; 256];
    let mut byte = 0;
    while byte < 256 {
        let character = byte as u8;
        if character.is_ascii_alphabetic() || character == b'_' {
            table[byte] = NAME_START;
        } else if character.is_ascii_digit() {
            table[byte] = DIGIT;
        } else if character == b' ' || character == b'\t' || character == b'\n' || character == b'\r' || character == b',' {
            table[byte] = IGNORED;
        }
        byte += 1;
    }
    table
}

fn hex_digit(byte: u8) -> Option<u32> {
    (byte as char).to_digit(16)
}

impl<'a> Lexer<'a> {
    pub fn new(source: &'a str) -> Lexer<'a> {
        Lexer { source, position: 0 }
    }

    /// The byte at `at`, or zero past the end. A zero byte inside the text is never valid where this is used.
    fn byte(&self, at: usize) -> u8 {
        let bytes = self.source.as_bytes();
        if at < bytes.len() { bytes[at] } else { 0 }
    }

    fn describe_character(&self, at: usize) -> String {
        match self.source[at..].chars().next() {
            None => String::from("<EOF>"),
            Some('"') => String::from("'\"'"),
            Some(character) if (' '..='~').contains(&character) => format!("\"{}\"", character),
            Some(character) => format!("U+{:04X}", character as u32),
        }
    }

    pub fn next(&mut self, interner: &mut Interner) -> Result<Token, String> {
        let source = self.source;
        let bytes = source.as_bytes();
        let mut position = self.position;
        while position < bytes.len() {
            let byte = bytes[position];
            let class = CLASSES[byte as usize];
            if class == IGNORED {
                position += 1;
                continue;
            }
            if class == NAME_START {
                let start = position;
                position += 1;
                while position < bytes.len() && CLASSES[bytes[position] as usize] & (NAME_START | DIGIT) != 0 {
                    position += 1;
                }
                self.position = position;
                return Ok(Token { kind: TokenKind::Name, text: interner.intern(&source[start..position]) });
            }
            let kind = match byte {
                b'#' => {
                    while position < bytes.len() && bytes[position] != b'\n' && bytes[position] != b'\r' {
                        position += 1;
                    }
                    continue;
                }
                b'!' => TokenKind::Bang,
                b'$' => TokenKind::Dollar,
                b'&' => TokenKind::Ampersand,
                b'(' => TokenKind::ParenOpen,
                b')' => TokenKind::ParenClose,
                b':' => TokenKind::Colon,
                b'=' => TokenKind::Equals,
                b'@' => TokenKind::At,
                b'[' => TokenKind::BracketOpen,
                b']' => TokenKind::BracketClose,
                b'{' => TokenKind::BraceOpen,
                b'|' => TokenKind::Pipe,
                b'}' => TokenKind::BraceClose,
                b'.' if self.byte(position + 1) == b'.' && self.byte(position + 2) == b'.' => {
                    self.position = position + 3;
                    return Ok(Token { kind: TokenKind::Spread, text: names::EMPTY });
                }
                b'"' => {
                    self.position = position;
                    if self.byte(position + 1) == b'"' && self.byte(position + 2) == b'"' {
                        return self.block_string(interner);
                    }
                    return self.string(interner);
                }
                // The byte order mark.
                0xEF if self.byte(position + 1) == 0xBB && self.byte(position + 2) == 0xBF => {
                    position += 3;
                    continue;
                }
                _ => {
                    if class == DIGIT || byte == b'-' {
                        self.position = position;
                        return self.number(interner);
                    }
                    if byte == b'\'' {
                        return Err(String::from(
                            "Unexpected single quote character ('), did you mean to use a double quote (\")?",
                        ));
                    }
                    return Err(format!("Unexpected character: {}.", self.describe_character(position)));
                }
            };
            self.position = position + 1;
            return Ok(Token { kind, text: names::EMPTY });
        }
        self.position = position;
        Ok(Token { kind: TokenKind::End, text: names::EMPTY })
    }

    fn digits(&self, start: usize) -> Result<usize, String> {
        let mut position = start;
        while self.byte(position).is_ascii_digit() {
            position += 1;
        }
        if position == start {
            return Err(format!("Invalid number, expected digit but got: {}.", self.describe_character(start)));
        }
        Ok(position)
    }

    fn number(&mut self, interner: &mut Interner) -> Result<Token, String> {
        let start = self.position;
        let mut position = start;
        let mut kind = TokenKind::Int;
        if self.byte(position) == b'-' {
            position += 1;
        }
        if self.byte(position) == b'0' {
            position += 1;
            if self.byte(position).is_ascii_digit() {
                return Err(format!(
                    "Invalid number, unexpected digit after 0: {}.",
                    self.describe_character(position)
                ));
            }
        } else {
            position = self.digits(position)?;
        }
        if self.byte(position) == b'.' {
            kind = TokenKind::Float;
            position = self.digits(position + 1)?;
        }
        if self.byte(position) == b'e' || self.byte(position) == b'E' {
            kind = TokenKind::Float;
            position += 1;
            if self.byte(position) == b'+' || self.byte(position) == b'-' {
                position += 1;
            }
            position = self.digits(position)?;
        }
        let following = self.byte(position);
        if following == b'.' || CLASSES[following as usize] == NAME_START {
            return Err(format!("Invalid number, expected digit but got: {}.", self.describe_character(position)));
        }
        self.position = position;
        Ok(Token { kind, text: interner.intern(&self.source[start..position]) })
    }

    fn string(&mut self, interner: &mut Interner) -> Result<Token, String> {
        let source = self.source;
        let bytes = source.as_bytes();
        let start = self.position + 1;
        let mut position = start;
        while position < bytes.len() {
            match bytes[position] {
                b'"' => {
                    self.position = position + 1;
                    return Ok(Token { kind: TokenKind::String, text: interner.intern(&source[start..position]) });
                }
                b'\\' => return self.escaped_string(interner, start, position),
                b'\n' | b'\r' => break,
                _ => position += 1,
            }
        }
        Err(String::from("Unterminated string."))
    }

    fn escaped_string(&mut self, interner: &mut Interner, start: usize, escape: usize) -> Result<Token, String> {
        let source = self.source;
        let bytes = source.as_bytes();
        let mut value = String::from(&source[start..escape]);
        let mut position = escape;
        let mut chunk = escape;
        while position < bytes.len() {
            match bytes[position] {
                b'"' => {
                    value.push_str(&source[chunk..position]);
                    self.position = position + 1;
                    return Ok(Token { kind: TokenKind::String, text: interner.intern(&value) });
                }
                b'\\' => {
                    value.push_str(&source[chunk..position]);
                    let (character, size) = self.escape(position)?;
                    value.push(character);
                    position += size;
                    chunk = position;
                }
                b'\n' | b'\r' => break,
                _ => position += 1,
            }
        }
        Err(String::from("Unterminated string."))
    }

    /// The source from `start`, cut after `count` characters.
    fn excerpt(&self, start: usize, count: usize) -> &'a str {
        let rest = &self.source[start..];
        match rest.char_indices().nth(count) {
            Some((end, _)) => &rest[..end],
            None => rest,
        }
    }

    fn fixed_code(&self, at: usize) -> Option<u32> {
        let mut code = 0;
        for offset in 0..4 {
            code = code << 4 | hex_digit(self.byte(at + offset))?;
        }
        Some(code)
    }

    fn escape(&self, position: usize) -> Result<(char, usize), String> {
        let character = match self.byte(position + 1) {
            b'"' => '"',
            b'\\' => '\\',
            b'/' => '/',
            b'b' => '\u{8}',
            b'f' => '\u{c}',
            b'n' => '\n',
            b'r' => '\r',
            b't' => '\t',
            b'u' => return self.unicode_escape(position),
            _ => {
                return Err(format!("Invalid character escape sequence: \"{}\".", self.excerpt(position, 2)));
            }
        };
        Ok((character, 2))
    }

    fn unicode_escape(&self, position: usize) -> Result<(char, usize), String> {
        if self.byte(position + 2) == b'{' {
            let mut code: u32 = 0;
            let mut size = 3;
            while size < 12 {
                let byte = self.byte(position + size);
                size += 1;
                if byte == b'}' {
                    if size < 5 {
                        break;
                    }
                    match char::from_u32(code) {
                        Some(character) => return Ok((character, size)),
                        None => break,
                    }
                }
                match hex_digit(byte) {
                    // Eight digits fit, and a value over the range of `char` is refused above.
                    Some(digit) if code < 1 << 27 => code = code << 4 | digit,
                    _ => break,
                }
            }
            return Err(format!("Invalid Unicode escape sequence: \"{}\".", self.excerpt(position, size)));
        }
        if let Some(code) = self.fixed_code(position + 2) {
            if let Some(character) = char::from_u32(code) {
                return Ok((character, 6));
            }
            if code < 0xDC00 && self.byte(position + 6) == b'\\' && self.byte(position + 7) == b'u' {
                if let Some(low) = self.fixed_code(position + 8) {
                    if (0xDC00..0xE000).contains(&low) {
                        let combined = 0x10000 + ((code - 0xD800) << 10) + (low - 0xDC00);
                        if let Some(character) = char::from_u32(combined) {
                            return Ok((character, 12));
                        }
                    }
                }
            }
        }
        Err(format!("Invalid Unicode escape sequence: \"{}\".", self.excerpt(position, 6)))
    }

    fn block_string(&mut self, interner: &mut Interner) -> Result<Token, String> {
        let source = self.source;
        let bytes = source.as_bytes();
        let start = self.position + 3;
        let mut position = start;
        let mut is_plain = true;
        while position < bytes.len() {
            match bytes[position] {
                b'"' if self.byte(position + 1) == b'"' && self.byte(position + 2) == b'"' => {
                    self.position = position + 3;
                    let raw = &source[start..position];
                    let text = if is_plain {
                        // A single line keeps its spaces, unless it has nothing else.
                        if raw.bytes().all(is_blank) { names::EMPTY } else { interner.intern(raw) }
                    } else {
                        interner.intern(&dedent(&raw.replace("\\\"\"\"", "\"\"\"")))
                    };
                    return Ok(Token { kind: TokenKind::BlockString, text });
                }
                b'\\'
                    if self.byte(position + 1) == b'"'
                        && self.byte(position + 2) == b'"'
                        && self.byte(position + 3) == b'"' =>
                {
                    is_plain = false;
                    position += 4;
                }
                b'\n' | b'\r' => {
                    is_plain = false;
                    position += 1;
                }
                _ => position += 1,
            }
        }
        Err(String::from("Unterminated string."))
    }
}

fn is_blank(byte: u8) -> bool {
    byte == b' ' || byte == b'\t'
}

/// Splits at `\n`, `\r\n` and a lone `\r`.
fn split_lines(text: &str) -> Vec<&str> {
    let bytes = text.as_bytes();
    let mut lines = Vec::new();
    let mut start = 0;
    let mut at = 0;
    while at < bytes.len() {
        if bytes[at] == b'\n' || bytes[at] == b'\r' {
            lines.push(&text[start..at]);
            if bytes[at] == b'\r' && at + 1 < bytes.len() && bytes[at + 1] == b'\n' {
                at += 1;
            }
            start = at + 1;
        }
        at += 1;
    }
    lines.push(&text[start..]);
    lines
}

/// The value of a block string: without its common indent and its blank first and last lines.
fn dedent(raw: &str) -> String {
    let lines = split_lines(raw);
    let mut common = usize::MAX;
    let mut first = usize::MAX;
    let mut last = 0;
    for (index, line) in lines.iter().enumerate() {
        let indent = line.bytes().take_while(|byte| is_blank(*byte)).count();
        if indent == line.len() {
            continue;
        }
        if first == usize::MAX {
            first = index;
        }
        last = index;
        if index != 0 && indent < common {
            common = indent;
        }
    }
    let mut output = String::with_capacity(raw.len());
    if first == usize::MAX {
        return output;
    }
    for index in first..=last {
        let line = lines[index];
        if index > first {
            output.push('\n');
        }
        if index == 0 {
            output.push_str(line);
        } else if common < line.len() {
            output.push_str(&line[common..]);
        }
    }
    output
}
