// Every name and string of every subgraph becomes a number once, so later stages compare numbers.
package syntax

import (
	"encoding/binary"
	"math/bits"
	"strings"
)

type Sym uint32

func (s Sym) Index() int {
	return int(s)
}

// The bit of a well-known directive, or zero for any other name.
func (s Sym) DirectiveBit() uint64 {
	if uint32(s) < KnownDirectivesEnd {
		return 1 << uint32(s)
	}
	return 0
}

type Interner struct {
	text strings.Builder
	// Symbol `i` is `text[ends[i]..ends[i + 1]]`.
	ends   []uint32
	hashes []uint32
	// Open addressing. A slot holds a symbol plus one, and zero means empty.
	slots []uint32
}

func hash(bytes []byte) uint32 {
	const factor uint64 = 0x9E37_79B9_7F4A_7C15
	var state uint64 = uint64(len(bytes))
	at := 0
	for at+8 <= len(bytes) {
		word := binary.LittleEndian.Uint64(bytes[at : at+8])
		state = (bits.RotateLeft64(state, 5) ^ word) * factor
		at += 8
	}
	var tail uint64 = 0
	for at < len(bytes) {
		tail = (tail << 8) | uint64(bytes[at])
		at += 1
	}
	state = (bits.RotateLeft64(state, 5) ^ tail) * factor
	return uint32(state ^ (state >> 32))
}

func NewInterner() *Interner {
	interner := &Interner{
		ends:   Roomy[uint32](),
		hashes: Roomy[uint32](),
		slots:  make([]uint32, 1<<13),
	}
	interner.text.Grow(1 << 19)
	interner.ends = append(interner.ends, 0)
	for index, text := range Texts {
		symbol := interner.Intern(text)
		if !(symbol.Index() == index) {
			panic("a well-known name is listed twice")
		}
	}
	return interner
}

func (i *Interner) Len() int {
	return len(i.hashes)
}

func (i *Interner) IsEmpty() bool {
	return len(i.hashes) == 0
}

func (i *Interner) Text(symbol Sym) string {
	index := symbol.Index()
	return i.text.String()[i.ends[index]:i.ends[index+1]]
}

func (i *Interner) Find(text string) (Sym, bool) {
	hashed := hash([]byte(text))
	mask := len(i.slots) - 1
	slot := int(hashed) & mask
	for {
		entry := i.slots[slot]
		if entry == 0 {
			return 0, false
		}
		symbol := Sym(entry - 1)
		if i.hashes[symbol.Index()] == hashed && i.Text(symbol) == text {
			return symbol, true
		}
		slot = (slot + 1) & mask
	}
}

func (i *Interner) Intern(text string) Sym {
	hashed := hash([]byte(text))
	mask := len(i.slots) - 1
	slot := int(hashed) & mask
	for {
		entry := i.slots[slot]
		if entry == 0 {
			break
		}
		symbol := Sym(entry - 1)
		if i.hashes[symbol.Index()] == hashed && i.Text(symbol) == text {
			return symbol
		}
		slot = (slot + 1) & mask
	}
	symbol := Sym(uint32(len(i.hashes)))
	i.text.WriteString(text)
	i.ends = append(i.ends, uint32(i.text.Len()))
	i.hashes = append(i.hashes, hashed)
	i.slots[slot] = uint32(symbol) + 1
	if len(i.hashes)*2 > len(i.slots) {
		i.grow()
	}
	return symbol
}

func (i *Interner) grow() {
	size := len(i.slots) * 2
	mask := size - 1
	slots := make([]uint32, size)
	for index := range len(i.hashes) {
		slot := int(i.hashes[index]) & mask
		for slots[slot] != 0 {
			slot = (slot + 1) & mask
		}
		slots[slot] = uint32(index) + 1
	}
	i.slots = slots
}
