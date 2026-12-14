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
