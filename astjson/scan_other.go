//go:build !amd64 || purego

package astjson

func scanStringVector(s string) (i int, found bool) {
	return 0, false
}

func initRowScanner([]rowColumn)       {}
func scanRows(string, []rowColumn) int { return 0 }
