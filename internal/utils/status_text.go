package utils

import "regexp"

// MentionsStatus reports whether errMsg holds the HTTP status code as a number
// of its own. Error texts also carry URLs and request IDs, and neither port
// 40111 nor bucket docs-1254031234 is a status.
func MentionsStatus(errMsg, code string) bool {
	return regexp.MustCompile(`\b` + code + `\b`).MatchString(errMsg)
}
