// The texts of every error and warning. `errors` and `warnings` hold the plain ones,
// `composite` those that are built from more than a few names.
package messages

// Pair stands for a Rattle tuple `(A, B)`: `First` is `.0` and `Second` is `.1`.
type Pair[A, B any] struct {
	First  A
	Second B
}

// choose stands for a Rattle `if cond { yes } else { no }` expression inside a concatenation.
func choose(cond bool, yes, no string) string {
	if cond {
		return yes
	}
	return no
}
