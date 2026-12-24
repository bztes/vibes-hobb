// Package config reads /etc/hopp.conf: one `key = value` per line,
// `#` starts a comment. Keys match the long command-line flags.
package config

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// Load returns key -> values (a key may repeat, e.g. `device`).
func Load(path string) (map[string][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string][]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%s:%d: expected key = value", path, n)
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		out[k] = append(out[k], v)
	}
	return out, sc.Err()
}
