//! A JSON reader that hands out values one at a time, and a writer that passes its output on in pieces.
use std::io::Write;

pub struct Reader<'a> {
    text: &'a str,
    at: usize,
}

pub type Read<T> = Result<T, String>;

/// A string that is still written as JSON, known to be valid.
#[derive(Clone, Copy, Debug, Default)]
pub struct Encoded<'a> {
    text: &'a str,
}

impl Encoded<'_> {
    /// Appends the string.
    pub fn decode(&self, output: &mut String) {
        let mut reader = Reader::new(self.text);
        while reader.at < self.text.len() {
            let start = reader.at;
            while reader.at < self.text.len() && reader.byte() != b'\\' {
                reader.at += 1;
            }
            output.push_str(&self.text[start..reader.at]);
            if reader.at < self.text.len() {
                reader.at += 1;
                reader.escape(output).expect("the text was checked");
            }
        }
    }
}

impl<'a> Reader<'a> {
    pub fn new(text: &'a str) -> Reader<'a> {
        Reader { text, at: 0 }
    }

    fn fail<T>(&self, expected: &str) -> Read<T> {
        Err(["Invalid JSON: expected ", expected, " at byte ", &self.at.to_string(), "."].concat())
    }

    fn byte(&self) -> u8 {
        match self.text.as_bytes().get(self.at) {
            Some(byte) => *byte,
            None => 0,
        }
    }

    fn skip_space(&mut self) {
        while matches!(self.byte(), b' ' | b'\n' | b'\r' | b'\t') {
            self.at += 1;
        }
    }

    /// Steps over a byte if it comes next.
    fn accept(&mut self, byte: u8) -> bool {
        self.skip_space();
        if self.byte() != byte {
            return false;
        }
        self.at += 1;
        true
    }

    fn accept_word(&mut self, word: &str) -> bool {
        self.skip_space();
        if !self.text[self.at..].starts_with(word) {
            return false;
        }
        self.at += word.len();
        true
    }

    /// Checks that nothing but space follows the value that was read.
    pub fn end(&mut self) -> Read<()> {
        self.skip_space();
        if self.at < self.text.len() {
            return self.fail("the end of the text");
        }
        Ok(())
    }

    /// The key of the next member of an object, or nothing at its end.
    /// `is_first` tells whether the object was only just entered.
    pub fn next_key(&mut self, is_first: bool) -> Read<Option<String>> {
        if is_first && !self.accept(b'{') {
            return self.fail("an object");
        }
        if self.accept(b'}') {
            return Ok(None);
        }
        if !is_first && !self.accept(b',') {
            return self.fail("a comma");
        }
        let key = self.string()?;
        if !self.accept(b':') {
            return self.fail("a colon");
        }
        Ok(Some(key))
    }

    /// Whether an array has another item.
    pub fn next_item(&mut self, is_first: bool) -> Read<bool> {
        if is_first && !self.accept(b'[') {
            return self.fail("an array");
        }
        if self.accept(b']') {
            return Ok(false);
        }
        if !is_first && !self.accept(b',') {
            return self.fail("a comma");
        }
        Ok(true)
    }

    pub fn boolean(&mut self) -> Read<bool> {
        if self.accept_word("true") {
            return Ok(true);
        }
        if self.accept_word("false") {
            return Ok(false);
        }
        self.fail("a boolean")
    }

    /// `null` is nothing.
    pub fn optional_string(&mut self) -> Read<Option<String>> {
        if self.accept_word("null") {
            return Ok(None);
        }
        Ok(Some(self.string()?))
    }

    pub fn strings(&mut self) -> Read<Vec<String>> {
        let mut strings = Vec::new();
        while self.next_item(strings.is_empty())? {
            strings.push(self.string()?);
        }
        Ok(strings)
    }

    /// Checks a string without keeping a copy.
    pub fn encoded(&mut self) -> Read<Encoded<'a>> {
        if !self.accept(b'"') {
            return self.fail("a string");
        }
        let start = self.at;
        let mut escaped = String::new();
        loop {
            match self.byte() {
                b'"' => {
                    self.at += 1;
                    return Ok(Encoded { text: &self.text[start..self.at - 1] });
                }
                b'\\' => {
                    self.at += 1;
                    self.escape(&mut escaped)?;
                    escaped.clear();
                }
                0..=0x1f => return self.fail("a character"),
                _ => self.at += 1,
            }
        }
    }

    pub fn string(&mut self) -> Read<String> {
        if !self.accept(b'"') {
            return self.fail("a string");
        }
        let mut output = String::new();
        let mut start = self.at;
        loop {
            match self.byte() {
                b'"' => {
                    output.push_str(&self.text[start..self.at]);
                    self.at += 1;
                    return Ok(output);
                }
                b'\\' => {
                    output.push_str(&self.text[start..self.at]);
                    self.at += 1;
                    self.escape(&mut output)?;
                    start = self.at;
                }
                0..=0x1f => return self.fail("a character"),
                _ => self.at += 1,
            }
        }
    }

    fn escape(&mut self, output: &mut String) -> Read<()> {
        let escaped = self.byte();
        self.at += 1;
        output.push(match escaped {
            b'"' => '"',
            b'\\' => '\\',
            b'/' => '/',
            b'b' => '\u{8}',
            b'f' => '\u{c}',
            b'n' => '\n',
            b'r' => '\r',
            b't' => '\t',
            b'u' => {
                let first = self.code_unit()?;
                let mut code = first;
                if (0xD800..0xDC00).contains(&first) && self.text[self.at..].starts_with("\\u") {
                    let before = self.at;
                    self.at += 2;
                    let second = self.code_unit()?;
                    if (0xDC00..0xE000).contains(&second) {
                        code = 0x10000 + ((first - 0xD800) << 10) + (second - 0xDC00);
                    } else {
                        // Not a pair: the second escape is read on its own.
                        self.at = before;
                    }
                }
                char::from_u32(code).unwrap_or('\u{fffd}')
            }
            _ => return self.fail("an escape"),
        });
        Ok(())
    }

    fn code_unit(&mut self) -> Read<u32> {
        let mut code = 0;
        for _ in 0..4 {
            let digit = match self.byte() {
                byte @ b'0'..=b'9' => byte - b'0',
                byte @ b'a'..=b'f' => byte - b'a' + 10,
                byte @ b'A'..=b'F' => byte - b'A' + 10,
                _ => return self.fail("a hexadecimal digit"),
            };
            code = code * 16 + digit as u32;
            self.at += 1;
        }
        Ok(code)
    }

    /// Steps over a value of any kind.
    pub fn skip(&mut self) -> Read<()> {
        self.skip_space();
        match self.byte() {
            b'"' => {
                self.string()?;
            }
            b'{' => {
                let mut is_first = true;
                while self.next_key(is_first)?.is_some() {
                    is_first = false;
                    self.skip()?;
                }
            }
            b'[' => {
                let mut is_first = true;
                while self.next_item(is_first)? {
                    is_first = false;
                    self.skip()?;
                }
            }
            _ => {
                if !(self.accept_word("true") || self.accept_word("false") || self.accept_word("null")) {
                    self.number()?;
                }
            }
        }
        Ok(())
    }

    fn digits(&mut self) -> usize {
        let start = self.at;
        while self.byte().is_ascii_digit() {
            self.at += 1;
        }
        self.at - start
    }

    /// Steps over a number, as JSON writes them.
    fn number(&mut self) -> Read<()> {
        if self.byte() == b'-' {
            self.at += 1;
        }
        let leading = self.byte();
        let count = self.digits();
        if count == 0 || (leading == b'0' && count > 1) {
            return self.fail("a value");
        }
        if self.byte() == b'.' {
            self.at += 1;
            if self.digits() == 0 {
                return self.fail("a digit");
            }
        }
        if matches!(self.byte(), b'e' | b'E') {
            self.at += 1;
            if matches!(self.byte(), b'+' | b'-') {
                self.at += 1;
            }
            if self.digits() == 0 {
                return self.fail("a digit");
            }
        }
        Ok(())
    }
}

/// Writes the content of a string.
fn escape(output: &mut String, text: &str) {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    let bytes = text.as_bytes();
    let mut start = 0;
    for at in 0..bytes.len() {
        let byte = bytes[at];
        if byte >= 0x20 && byte != b'"' && byte != b'\\' {
            continue;
        }
        output.push_str(&text[start..at]);
        start = at + 1;
        match byte {
            b'"' => output.push_str("\\\""),
            b'\\' => output.push_str("\\\\"),
            b'\n' => output.push_str("\\n"),
            b'\r' => output.push_str("\\r"),
            b'\t' => output.push_str("\\t"),
            _ => {
                output.push_str("\\u00");
                output.push(DIGITS[(byte >> 4) as usize] as char);
                output.push(DIGITS[(byte & 15) as usize] as char);
            }
        }
    }
    output.push_str(&text[start..]);
}

/// So much output is gathered before it is passed on.
const BUFFERED: usize = 1 << 16;

/// Writes nested objects and arrays, and puts the commas between their entries.
pub struct Writer {
    output: String,
    needs_comma: bool,
    target: Box<dyn Write>,
}

impl Writer {
    pub fn new(target: Box<dyn Write>) -> Writer {
        Writer { output: String::with_capacity(2 * BUFFERED), needs_comma: false, target }
    }

    pub fn flush(&mut self) {
        self.target.write_all(self.output.as_bytes()).expect("the results can be written");
        self.output.clear();
    }

    /// Ends one result.
    pub fn end_line(&mut self) {
        self.output.push('\n');
        self.needs_comma = false;
    }

    fn separate(&mut self) {
        if self.output.len() > BUFFERED {
            self.flush();
        }
        if self.needs_comma {
            self.output.push(',');
        }
        self.needs_comma = true;
    }

    /// `{` or `[`
    pub fn open(&mut self, bracket: char) {
        self.separate();
        self.output.push(bracket);
        self.needs_comma = false;
    }

    pub fn close(&mut self, bracket: char) {
        self.output.push(bracket);
        self.needs_comma = true;
    }

    pub fn key(&mut self, key: &str) {
        self.separate();
        self.output.push('"');
        escape(&mut self.output, key);
        self.output.push_str("\":");
        self.needs_comma = false;
    }

    pub fn string(&mut self, text: &str) {
        self.separate();
        self.output.push('"');
        let mut rest = text;
        while rest.len() > BUFFERED {
            let mut end = BUFFERED;
            while !rest.is_char_boundary(end) {
                end -= 1;
            }
            escape(&mut self.output, &rest[..end]);
            self.flush();
            rest = &rest[end..];
        }
        escape(&mut self.output, rest);
        self.output.push('"');
    }

    pub fn boolean(&mut self, value: bool) {
        self.separate();
        self.output.push_str(if value { "true" } else { "false" });
    }

    /// JSON has no infinite numbers, which are written as `null` like JavaScript does.
    pub fn number(&mut self, value: f64) {
        self.separate();
        if value.is_finite() {
            self.output.push_str(&value.to_string());
        } else {
            self.output.push_str("null");
        }
    }

    pub fn null(&mut self) {
        self.separate();
        self.output.push_str("null");
    }

    pub fn strings(&mut self, texts: &[&str]) {
        self.open('[');
        for text in texts {
            self.string(text);
        }
        self.close(']');
    }
}
