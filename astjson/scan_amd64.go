//go:build amd64 && !purego

package astjson

import "golang.org/x/sys/cpu"

func scanStringVector(s string) (i int, found bool) {
	if !cpu.X86.HasAVX2 {
		return 0, false
	}
	i = scanStringAVX2(s)
	return i, i < len(s)&^31
}

// scanStringAVX2 returns the offset of the first quote, backslash or control
// byte in complete 32-byte blocks, or the end of those blocks. Requires AVX2.
//
//go:noescape
func scanStringAVX2(s string) int

func initRowScanner(columns []rowColumn) {
	if !cpu.X86.HasAVX2 {
		return
	}
	for i := range columns {
		c := &columns[i]
		if c.long != nil || (Type(c.kind) != TypeString && Type(c.kind) != TypeNumber) {
			return
		}
	}
	for i := range columns {
		columns[i].mask = uint16(uint32(1)<<columns[i].size - 1)
	}
}

// Bound each non-preemptible call. Only a short window can justify
// retrying the same row, and only if a fresh window gives it more data.
func scanRows(s string, columns []rowColumn) int {
	if columns[0].mask == 0 {
		return 0
	}
	const window = 1 << 16
	start := len(s)
	for {
		n, exhausted := matchRowsAVX2(s[:min(len(s), window)], columns)
		if !exhausted || n == 0 || len(s) <= window {
			return start - len(s) + n
		}
		s = s[n:]
	}
}

// matchRowsAVX2 returns the length of complete rows including the final
// comma or closing bracket. exhausted means a load would exceed s.
// Requires AVX2 and nonempty columns with valid masks.
//
//go:noescape
func matchRowsAVX2(s string, columns []rowColumn) (n int, exhausted bool)
