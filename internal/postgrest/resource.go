package postgrest

import (
	"strings"

	"github.com/verdent/shared-rest/internal/compat"
)

type ResourceKind int

const (
	ResourceSchema ResourceKind = iota
	ResourceRelation
	ResourceRoutine
)

type Resource struct {
	Kind ResourceKind
	Name string
}

func ParseResource(path string) (Resource, error) {
	return ParseResourceForProfile(path, compat.V15)
}

func ParseResourceForProfile(path string, profile compat.Profile) (Resource, error) {
	path = strings.Trim(path, "/")
	if path == "" {
		return Resource{Kind: ResourceSchema}, nil
	}
	parts := strings.Split(path, "/")
	if len(parts) == 2 && parts[0] == "rpc" {
		if err := CheckIdent("routine", parts[1]); err != nil {
			return Resource{}, err
		}
		return Resource{Kind: ResourceRoutine, Name: parts[1]}, nil
	}
	if len(parts) != 1 {
		if profile.IsV12() {
			return Resource{}, &Error{Status: 404, RawBody: []byte("{}")}
		}
		return Resource{}, &Error{Status: 404, Code: "PGRST125", Message: "Invalid path specified in request URL"}
	}
	if err := CheckIdent("relation", parts[0]); err != nil {
		return Resource{}, err
	}
	return Resource{Kind: ResourceRelation, Name: parts[0]}, nil
}
