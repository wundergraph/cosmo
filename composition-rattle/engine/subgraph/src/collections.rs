//! Maps and sets that keep their insertion order, keyed by symbols.
//! Most hold a handful of entries, which are scanned. A hash index takes over once there are more.
use syntax::interner::Sym;

const SCANNED: usize = 12;

fn slot_of(key: u64, mask: usize) -> usize {
    (key.wrapping_mul(0x9E37_79B9_7F4A_7C15) >> 32) as usize & mask
}

pub struct SymMap<V> {
    keys: Vec<Sym>,
    values: Vec<V>,
    /// Open addressing: an entry's position plus one. Empty while the keys are scanned.
    slots: Vec<u32>,
}

impl<V> Default for SymMap<V> {
    fn default() -> SymMap<V> {
        SymMap { keys: Vec::new(), values: Vec::new(), slots: Vec::new() }
    }
}

impl<V> SymMap<V> {
    pub fn new() -> SymMap<V> {
        SymMap::default()
    }

    /// Makes room for exactly this many more keys.
    pub fn reserve(&mut self, count: usize) {
        self.keys.reserve_exact(count);
        self.values.reserve_exact(count);
    }

    pub fn len(&self) -> usize {
        self.keys.len()
    }

    pub fn is_empty(&self) -> bool {
        self.keys.is_empty()
    }

    pub fn keys(&self) -> &[Sym] {
        &self.keys
    }

    pub fn values(&self) -> &[V] {
        &self.values
    }

    pub fn value_at(&self, position: usize) -> &V {
        &self.values[position]
    }

    pub fn value_at_mut(&mut self, position: usize) -> &mut V {
        &mut self.values[position]
    }

    pub fn position(&self, key: Sym) -> Option<usize> {
        if self.slots.is_empty() {
            return self.keys.iter().position(|existing| *existing == key);
        }
        let mask = self.slots.len() - 1;
        let mut slot = slot_of(key.0 as u64, mask);
        loop {
            let entry = self.slots[slot];
            if entry == 0 {
                return None;
            }
            if self.keys[entry as usize - 1] == key {
                return Some(entry as usize - 1);
            }
            slot = (slot + 1) & mask;
        }
    }

    pub fn contains(&self, key: Sym) -> bool {
        self.position(key).is_some()
    }

    pub fn get(&self, key: Sym) -> Option<&V> {
        match self.position(key) {
            Some(position) => Some(&self.values[position]),
            None => None,
        }
    }

    pub fn get_mut(&mut self, key: Sym) -> Option<&mut V> {
        match self.position(key) {
            Some(position) => Some(&mut self.values[position]),
            None => None,
        }
    }

    /// Replaces the value of an existing key, which keeps its position.
    pub fn insert(&mut self, key: Sym, value: V) -> usize {
        match self.position(key) {
            Some(position) => {
                self.values[position] = value;
                position
            }
            None => self.push(key, value),
        }
    }

    /// Adds a key that is known to be new.
    pub fn push(&mut self, key: Sym, value: V) -> usize {
        self.keys.push(key);
        self.values.push(value);
        let count = self.keys.len();
        // Once there is an index it keeps growing, so that a probe always ends at an empty slot.
        if (count > SCANNED || !self.slots.is_empty()) && count * 2 > self.slots.len() {
            self.index();
        } else if !self.slots.is_empty() {
            self.occupy(count - 1);
        }
        count - 1
    }

    pub fn remove(&mut self, key: Sym) -> Option<V> {
        let position = self.position(key)?;
        self.keys.remove(position);
        let value = self.values.remove(position);
        if !self.slots.is_empty() {
            self.index();
        }
        Some(value)
    }

    fn index(&mut self) {
        self.slots = vec![0; (self.keys.len() * 2).next_power_of_two()];
        for position in 0..self.keys.len() {
            self.occupy(position);
        }
    }

    fn occupy(&mut self, position: usize) {
        let mask = self.slots.len() - 1;
        let mut slot = slot_of(self.keys[position].0 as u64, mask);
        while self.slots[slot] != 0 {
            slot = (slot + 1) & mask;
        }
        self.slots[slot] = position as u32 + 1;
    }
}

impl<V: Default> SymMap<V> {
    /// The value of `key`, which is added first if it is missing.
    pub fn entry(&mut self, key: Sym) -> &mut V {
        let position = match self.position(key) {
            Some(position) => position,
            None => self.push(key, V::default()),
        };
        &mut self.values[position]
    }
}

#[derive(Default)]
pub struct SymSet {
    map: SymMap<()>,
}

impl SymSet {
    pub fn new() -> SymSet {
        SymSet::default()
    }

    pub fn of(names: &[Sym]) -> SymSet {
        let mut set = SymSet::new();
        for name in names {
            set.insert(*name);
        }
        set
    }

    /// Returns false if the name was already there.
    pub fn insert(&mut self, name: Sym) -> bool {
        if self.map.contains(name) {
            return false;
        }
        self.map.push(name, ());
        true
    }

    pub fn remove(&mut self, name: Sym) -> bool {
        self.map.remove(name).is_some()
    }

    pub fn contains(&self, name: Sym) -> bool {
        self.map.contains(name)
    }

    pub fn as_slice(&self) -> &[Sym] {
        self.map.keys()
    }

    pub fn len(&self) -> usize {
        self.map.len()
    }

    pub fn is_empty(&self) -> bool {
        self.map.is_empty()
    }

    pub fn is_disjoint(&self, other: &SymSet) -> bool {
        !self.as_slice().iter().any(|name| other.contains(*name))
    }
}

/// A hash map from a pair of numbers to a number.
#[derive(Default)]
pub struct PairMap {
    keys: Vec<u64>,
    /// A value plus one. Zero marks an empty slot.
    values: Vec<u32>,
    count: usize,
}

impl PairMap {
    pub fn new() -> PairMap {
        PairMap::default()
    }

    pub fn clear(&mut self) {
        self.values.fill(0);
        self.count = 0;
    }

    pub fn get(&self, first: u32, second: u32) -> Option<u32> {
        if self.count == 0 {
            return None;
        }
        let key = (first as u64) << 32 | second as u64;
        let mask = self.keys.len() - 1;
        let mut slot = slot_of(key, mask);
        while self.values[slot] != 0 {
            if self.keys[slot] == key {
                return Some(self.values[slot] - 1);
            }
            slot = (slot + 1) & mask;
        }
        None
    }

    pub fn insert(&mut self, first: u32, second: u32, value: u32) {
        if self.count * 2 >= self.keys.len() {
            self.grow();
        }
        let key = (first as u64) << 32 | second as u64;
        let mask = self.keys.len() - 1;
        let mut slot = slot_of(key, mask);
        while self.values[slot] != 0 {
            if self.keys[slot] == key {
                self.values[slot] = value + 1;
                return;
            }
            slot = (slot + 1) & mask;
        }
        self.keys[slot] = key;
        self.values[slot] = value + 1;
        self.count += 1;
    }

    fn grow(&mut self) {
        let size = (self.keys.len() * 2).max(64);
        let mask = size - 1;
        let mut keys: Vec<u64> = vec![0; size];
        let mut values: Vec<u32> = vec![0; size];
        for old in 0..self.keys.len() {
            if self.values[old] == 0 {
                continue;
            }
            let mut slot = slot_of(self.keys[old], mask);
            while values[slot] != 0 {
                slot = (slot + 1) & mask;
            }
            keys[slot] = self.keys[old];
            values[slot] = self.values[old];
        }
        self.keys = keys;
        self.values = values;
    }
}
