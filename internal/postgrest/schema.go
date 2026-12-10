package postgrest

import (
	"net/http"
	"strings"
)

func SchemaFromHeaders(h http.Header, method string, allowed []string) (string, error) {
	return normalizeSchema(h.Get(ProfileRequestHeader(method)), allowed)
}

func ProfileRequestHeader(method string) string {
	switch method {
	case http.MethodPost, http.MethodPatch, http.MethodPut, http.MethodDelete:
		return "Content-Profile"
	default:
		return "Accept-Profile"
	}
}

func ProfileNegotiated(h http.Header, method string) bool {
	return strings.TrimSpace(h.Get(ProfileRequestHeader(method))) != ""
}
