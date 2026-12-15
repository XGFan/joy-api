package apikit

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"strings"
)

type Keys struct{ entries []client }

type client struct {
	name   string
	digest [sha256.Size]byte
}

func ParseClientKeys(s string) (Keys, error) {
	var keys Keys
	if strings.TrimSpace(s) == "" {
		return keys, nil
	}
	seen := map[string]bool{}
	digests := map[[sha256.Size]byte]bool{}
	for i, pair := range strings.Split(s, ",") {
		name, key, ok := strings.Cut(pair, ":")
		name = strings.TrimSpace(name)
		key = strings.TrimSpace(key)
		if !ok || name == "" || key == "" || seen[name] {
			return Keys{}, fmt.Errorf("invalid or duplicate client at position %d", i+1)
		}
		digest := sha256.Sum256([]byte(key))
		if digests[digest] {
			return Keys{}, fmt.Errorf("duplicate key at position %d", i+1)
		}
		seen[name] = true
		digests[digest] = true
		keys.entries = append(keys.entries, client{name, digest})
	}
	return keys, nil
}

func (k Keys) Lookup(token string) (string, bool) {
	hash := sha256.Sum256([]byte(token))
	index := -1
	for i, c := range k.entries {
		match := subtle.ConstantTimeCompare(hash[:], c.digest[:])
		index = subtle.ConstantTimeSelect(match, i, index)
	}
	if index < 0 {
		return "", false
	}
	return k.entries[index].name, true
}
