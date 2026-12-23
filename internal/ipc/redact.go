package ipc

import "strings"

// redacted is a fixed-length mask. Fixed on purpose: the password length by
// itself narrows a brute-force search, so "***(7)" would be worse than nothing.
const redacted = "***"

// secretKeys are keys whose values never reach the logs under any
// circumstances.
//
// The core cuts sensitive keys in log.write on its own, but this is the last
// line of defense, not the first: relying on someone else's sanitization means
// depending on whether their list matches ours.
var secretKeys = map[string]bool{
	"password":    true,
	"secret":      true,
	"token":       true,
	"authtoken":   true,
	"credentials": true,
	"pubkeyauth":  true,
}

// Redact returns a copy of the map with the secrets masked, leaving the input
// untouched.
//
// The walk is recursive because the interesting secrets are not at the top
// level: in session.connect the password arrives inside fields, and a flat
// walk would pass right by it.
func Redact(params map[string]any) map[string]any {
	if params == nil {
		return nil
	}
	out := make(map[string]any, len(params))
	for k, v := range params {
		if secretKeys[strings.ToLower(k)] {
			out[k] = redacted
			continue
		}
		if nested, ok := v.(map[string]any); ok {
			out[k] = Redact(nested)
			continue
		}
		out[k] = v
	}
	return out
}
