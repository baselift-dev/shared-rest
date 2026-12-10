package postgrest

import (
	"net/url"
)

func ContentLocation(relation string, q url.Values) string {
	location := "/" + url.PathEscape(relation)
	if encoded := q.Encode(); encoded != "" {
		location += "?" + encoded
	}
	return location
}
