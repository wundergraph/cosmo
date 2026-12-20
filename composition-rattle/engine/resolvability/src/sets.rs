//! Sets of subgraphs as bits, all of the same width, in one vector.

/// A set in `Sets`.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub struct SetId(u32);

pub struct Sets {
    width: usize,
    words: Vec<u64>,
}

impl Sets {
    pub fn new(subgraphs: usize) -> Sets {
        Sets { width: subgraphs.div_ceil(64).max(1), words: Vec::new() }
    }

    pub fn empty(&self) -> Vec<u64> {
        vec![0; self.width]
    }

    pub fn get(&self, set: SetId) -> &[u64] {
        let start = set.0 as usize * self.width;
        &self.words[start..start + self.width]
    }

    pub fn add(&mut self, set: &[u64]) -> SetId {
        let id = SetId((self.words.len() / self.width) as u32);
        self.words.extend_from_slice(set);
        id
    }

    /// Reuses an equal set among `candidates`.
    pub fn add_among(&mut self, set: &[u64], candidates: &mut Vec<SetId>) -> SetId {
        for candidate in candidates.iter() {
            if self.get(*candidate) == set {
                return *candidate;
            }
        }
        let id = self.add(set);
        candidates.push(id);
        id
    }
}

pub fn insert(set: &mut [u64], subgraph: u32) {
    set[subgraph as usize / 64] |= 1 << (subgraph % 64);
}

pub fn contains(set: &[u64], subgraph: u32) -> bool {
    set[subgraph as usize / 64] >> (subgraph % 64) & 1 == 1
}

pub fn is_empty(set: &[u64]) -> bool {
    set.iter().all(|word| *word == 0)
}

pub fn intersects(first: &[u64], second: &[u64]) -> bool {
    first.iter().zip(second).any(|(first, second)| first & second != 0)
}

pub fn is_subset(inner: &[u64], outer: &[u64]) -> bool {
    inner.iter().zip(outer).all(|(inner, outer)| inner & !outer == 0)
}

pub fn unite(target: &mut [u64], other: &[u64]) {
    for (target, other) in target.iter_mut().zip(other) {
        *target |= other;
    }
}

/// `target` becomes what `first` and `second` have in common.
pub fn intersect(target: &mut [u64], first: &[u64], second: &[u64]) {
    for (index, target) in target.iter_mut().enumerate() {
        *target = first[index] & second[index];
    }
}

pub fn members(set: &[u64]) -> Vec<u32> {
    let mut members = Vec::new();
    for (index, word) in set.iter().enumerate() {
        let mut word = *word;
        while word != 0 {
            members.push(index as u32 * 64 + word.trailing_zeros());
            word &= word - 1;
        }
    }
    members
}
