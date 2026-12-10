package compat

import (
	"fmt"
	"strings"
)

type Profile string

const (
	V15 Profile = "v15"
	V12 Profile = "v12"
)

func Parse(raw string) (Profile, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "15", "v15", "v15-pre-release", "15-pre-release":
		return V15, nil
	case "12", "v12", "12.2", "v12.2", "12.2.3", "v12.2.3":
		return V12, nil
	default:
		return "", fmt.Errorf("unsupported PostgREST compatibility profile %q (supported: v15, v12)", raw)
	}
}

func Effective(profile Profile) Profile {
	parsed, err := Parse(string(profile))
	if err != nil {
		return V15
	}
	return parsed
}

func (p Profile) IsV12() bool {
	return Effective(p) == V12
}
