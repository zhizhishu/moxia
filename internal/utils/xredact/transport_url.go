package xredact

import "strings"

// TransportURL receives the actual URL from net/http, not arbitrary prose.
// In a real query, an encoded '#' or '&' belongs to the value; only a literal
// delimiter ends it. Preserve unrelated fields, their order and escape spelling.
func TransportURL(raw string) string {
	base, query, ok := strings.Cut(raw, "?")
	if !ok {
		return raw
	}
	query, fragment, fragmentPresent := strings.Cut(query, "#")
	fields := strings.Split(query, "&")
	for i, field := range fields {
		name, value, ok := strings.Cut(field, "=")
		if ok && value != "" && isCredentialQueryParam(name) {
			fields[i] = name + "=***"
		}
	}
	out := base + "?" + strings.Join(fields, "&")
	if fragmentPresent {
		out += "#" + fragment
	}
	return out
}
