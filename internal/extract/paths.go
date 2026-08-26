package extract

import (
	"strings"

	"github.com/venkatofl/scribe/internal/ir"
)

// JoinPath composes mount prefixes and a route path into one normalized path.
func JoinPath(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || p == "/" {
			continue
		}
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		b.WriteString(strings.TrimSuffix(p, "/"))
	}
	if b.Len() == 0 {
		return "/"
	}
	return b.String()
}

// OperationID derives a stable camelCase identifier from a method and path.
func OperationID(method, path string) string {
	clean := strings.NewReplacer("/", " ", "{", "", "}", "", "-", " ", ".", " ", ":", " ").Replace(path)
	id := strings.ToLower(method)
	for _, f := range strings.Fields(clean) {
		id += strings.ToUpper(f[:1]) + f[1:]
	}
	return id
}

// HasParam reports whether params already contains one named name.
func HasParam(params []ir.Param, name string) bool {
	for _, p := range params {
		if p.Name == name {
			return true
		}
	}
	return false
}

var statusTexts = map[int]string{
	200: "OK", 201: "Created", 202: "Accepted", 204: "No Content",
	301: "Moved Permanently", 302: "Found", 304: "Not Modified",
	400: "Bad Request", 401: "Unauthorized", 403: "Forbidden", 404: "Not Found",
	409: "Conflict", 422: "Unprocessable Entity", 429: "Too Many Requests",
	500: "Internal Server Error", 502: "Bad Gateway", 503: "Service Unavailable",
}

// StatusText returns the reason phrase for an HTTP status code.
func StatusText(code int) string {
	if t, ok := statusTexts[code]; ok {
		return t
	}
	return "Response"
}
