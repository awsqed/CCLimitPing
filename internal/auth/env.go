package auth

import (
	"runtime"
	"sort"
	"strings"
)

// OverrideEnv returns a fresh environment slice based on base with the keys in
// set replaced (or added) and the keys in unset removed. Keys match
// case-insensitively on Windows, where the environment is case-insensitive.
// The caller's slice is never modified.
func OverrideEnv(base []string, set map[string]string, unset ...string) []string {
	dropped := make(map[string]bool, len(set)+len(unset))
	for k := range set {
		dropped[normalizeEnvKey(k)] = true
	}
	for _, k := range unset {
		dropped[normalizeEnvKey(k)] = true
	}

	out := make([]string, 0, len(base)+len(set))
	for _, kv := range base {
		key, _, _ := strings.Cut(kv, "=")
		if dropped[normalizeEnvKey(key)] {
			continue
		}
		out = append(out, kv)
	}

	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+set[k])
	}
	return out
}

func normalizeEnvKey(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}
