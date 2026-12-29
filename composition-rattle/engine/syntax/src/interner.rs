//! Every name and string of every subgraph becomes a number once, so later stages compare numbers.
use crate::ast::roomy;
use crate::names;

#[derive(Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Hash, Debug, Default)]
pub struct Sym(pub u32);

impl Sym {
    pub fn index(self) -> usize {
        self.0 as usize
    }

    /// The bit of a well-known directive, or zero for any other name.
    pub fn directive_bit(self) -> u64 {
        if self.0 < names::KNOWN_DIRECTIVES_END { 1 << self.0 } else { 0 }
    }
}

pub struct Interner {
    text: String,
    // Symbol `i` is `text[ends[i]..ends[i + 1]]`.
    ends: Vec<u32>,
    hashes: Vec<u32>,
    // Open addressing. A slot holds a symbol plus one, and zero means empty.
    slots: Vec<u32>,
}

fn hash(bytes: &[u8]) -> u32 {
    const FACTOR: u64 = 0x9E37_79B9_7F4A_7C15;
    let mut state: u64 = bytes.len() as u64;
    let mut at = 0;
    while at + 8 <= bytes.len() {
        let word = u64::from_le_bytes([
            bytes[at],
            bytes[at + 1],
            bytes[at + 2],
            bytes[at + 3],
            bytes[at + 4],
            bytes[at + 5],
            bytes[at + 6],
            bytes[at + 7],
        ]);
        state = (state.rotate_left(5) ^ word).wrapping_mul(FACTOR);
        at += 8;
    }
    let mut tail: u64 = 0;
    while at < bytes.len() {
        tail = (tail << 8) | bytes[at] as u64;
        at += 1;
    }
    state = (state.rotate_left(5) ^ tail).wrapping_mul(FACTOR);
    (state ^ (state >> 32)) as u32
}

impl Interner {
    pub fn new() -> Interner {
        let mut interner = Interner {
            text: String::with_capacity(1 << 19),
            ends: roomy(),
            hashes: roomy(),
            slots: vec![0; 1 << 13],
        };
        interner.ends.push(0);
        for (index, text) in names::TEXTS.iter().enumerate() {
            let symbol = interner.intern(text);
            assert!(symbol.index() == index, "a well-known name is listed twice");
        }
        interner
    }

    pub fn len(&self) -> usize {
        self.hashes.len()
    }

    pub fn is_empty(&self) -> bool {
        self.hashes.is_empty()
    }

    pub fn text(&self, symbol: Sym) -> &str {
        let index = symbol.index();
        &self.text[self.ends[index] as usize..self.ends[index + 1] as usize]
    }

    pub fn find(&self, text: &str) -> Option<Sym> {
        let hashed = hash(text.as_bytes());
        let mask = self.slots.len() - 1;
        let mut slot = hashed as usize & mask;
        loop {
            let entry = self.slots[slot];
            if entry == 0 {
                return None;
            }
            let symbol = Sym(entry - 1);
            if self.hashes[symbol.index()] == hashed && self.text(symbol) == text {
                return Some(symbol);
            }
            slot = (slot + 1) & mask;
        }
    }

    pub fn intern(&mut self, text: &str) -> Sym {
        let hashed = hash(text.as_bytes());
        let mask = self.slots.len() - 1;
        let mut slot = hashed as usize & mask;
        loop {
            let entry = self.slots[slot];
            if entry == 0 {
                break;
            }
            let symbol = Sym(entry - 1);
            if self.hashes[symbol.index()] == hashed && self.text(symbol) == text {
                return symbol;
            }
            slot = (slot + 1) & mask;
        }
        let symbol = Sym(self.hashes.len() as u32);
        self.text.push_str(text);
        self.ends.push(self.text.len() as u32);
        self.hashes.push(hashed);
        self.slots[slot] = symbol.0 + 1;
        if self.hashes.len() * 2 > self.slots.len() {
            self.grow();
        }
        symbol
    }

    fn grow(&mut self) {
        let size = self.slots.len() * 2;
        let mask = size - 1;
        let mut slots: Vec<u32> = vec![0; size];
        for index in 0..self.hashes.len() {
            let mut slot = self.hashes[index] as usize & mask;
            while slots[slot] != 0 {
                slot = (slot + 1) & mask;
            }
            slots[slot] = index as u32 + 1;
        }
        self.slots = slots;
    }
}

impl Default for Interner {
    fn default() -> Interner {
        Interner::new()
    }
}
