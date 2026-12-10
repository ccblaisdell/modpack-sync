package modinfo

import "strings"

// parseModsTOML reads the first [[mods]] table of a mods.toml or neoforge.mods.toml
// and returns its displayName, version and modId. It is not a TOML parser: it
// understands only single-line quoted or bare values, skips comments and ignores
// every other table and key. Anything it cannot read comes back empty.
func parseModsTOML(s string) (displayName, version, modID string) {
	inMods := false
	for _, raw := range strings.Split(s, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if inMods {
				break // the first [[mods]] table has ended
			}
			inMods = line == "[[mods]]"
			continue
		}
		if !inMods {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "displayName":
			displayName = tomlString(v)
		case "version":
			version = tomlString(v)
		case "modId":
			modID = tomlString(v)
		}
	}
	return displayName, version, modID
}

// tomlString returns the value of one single-line TOML value: a basic ("...") or
// literal ('...') string, or a bare word with any trailing comment removed.
func tomlString(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	switch v[0] {
	case '"':
		var b strings.Builder
		for i := 1; i < len(v); i++ {
			c := v[i]
			switch {
			case c == '\\' && i+1 < len(v):
				i++
				b.WriteByte(v[i]) // escapes are kept as the escaped character
			case c == '"':
				return b.String()
			default:
				b.WriteByte(c)
			}
		}
		return b.String() // unterminated: keep what there is
	case '\'':
		rest := v[1:]
		if end := strings.IndexByte(rest, '\''); end >= 0 {
			return rest[:end]
		}
		return rest
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}
