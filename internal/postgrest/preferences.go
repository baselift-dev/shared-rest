package postgrest

import (
	"net/http"
	"strconv"
	"strings"
)

type Preferences struct {
	ReturnRepresentation bool
	ReturnMinimal        bool
	Return               string
	Count                string
	Resolution           string
	Missing              string
	Transaction          string
	TransactionApplied   bool
	Handling             string
	HandlingStrict       bool
	Timezone             string
	MaxAffected          *int64
	Applied              []string
}

func ParsePreferences(h http.Header) (Preferences, error) {
	var p Preferences
	var tokens []string
	for _, header := range h.Values("Prefer") {
		for _, raw := range strings.Split(header, ",") {
			item := strings.TrimSpace(raw)
			if item == "" {
				continue
			}
			tokens = append(tokens, item)
		}
	}
	var invalid []string
	countSeen := false
	for _, item := range tokens {
		key, value, hasValue := strings.Cut(item, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		rawValue := strings.TrimSpace(value)
		value = strings.ToLower(rawValue)
		switch key {
		case "return":
			if p.ReturnRepresentation || p.ReturnMinimal {
				continue
			}
			switch value {
			case "representation":
				p.ReturnRepresentation = true
				p.Return = "representation"
			case "minimal", "headers-only":
				p.ReturnMinimal = true
				p.Return = value
			default:
				invalid = append(invalid, item)
			}
		case "count":
			if countSeen {
				continue
			}
			switch value {
			case "exact", "planned", "estimated":
				p.Count = value
				countSeen = true
			case "none":
				countSeen = true
			default:
				invalid = append(invalid, item)
			}
		case "resolution":
			if p.Resolution != "" {
				continue
			}
			switch value {
			case "merge-duplicates", "ignore-duplicates":
				p.Resolution = value
			default:
				invalid = append(invalid, item)
			}
		case "missing":
			if p.Missing != "" {
				continue
			}
			switch value {
			case "default", "null":
				p.Missing = value
			default:
				invalid = append(invalid, item)
			}
		case "handling":
			if p.Handling != "" {
				continue
			}
			switch value {
			case "strict", "lenient":
				p.Handling = value
				p.HandlingStrict = value == "strict"
			default:
				invalid = append(invalid, item)
			}
		case "tx":
			if p.Transaction != "" {
				continue
			}
			switch value {
			case "commit", "rollback":
				p.Transaction = value
			default:
				invalid = append(invalid, item)
			}
		case "timezone":
			if p.Timezone != "" {
				continue
			}
			if hasValue && rawValue != "" {
				p.Timezone = rawValue
			} else {
				invalid = append(invalid, item)
			}
		case "max-affected":
			if p.MaxAffected != nil {
				continue
			}
			if !hasValue {
				invalid = append(invalid, item)
				continue
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err == nil && n >= 0 {
				p.MaxAffected = &n
			} else {
				invalid = append(invalid, item)
			}
		default:
			invalid = append(invalid, item)
		}
	}
	p.Applied = p.appliedPreferences()
	if p.HandlingStrict && len(invalid) > 0 {
		return p, InvalidPreferences(invalid)
	}
	return p, nil
}

func (p Preferences) Header() string {
	applied := p.appliedPreferences()
	if len(applied) == 0 {
		return ""
	}
	return strings.Join(applied, ", ")
}

func (p Preferences) EnforceMaxAffected() bool {
	return p.HandlingStrict && p.MaxAffected != nil
}

func (p Preferences) appliedPreferences() []string {
	var applied []string
	if p.Resolution != "" {
		applied = append(applied, "resolution="+p.Resolution)
	}
	if p.Missing != "" {
		applied = append(applied, "missing="+p.Missing)
	}
	if p.Return != "" {
		applied = append(applied, "return="+p.Return)
	}
	if p.Count != "" {
		applied = append(applied, "count="+p.Count)
	}
	if p.TransactionApplied {
		applied = append(applied, "tx="+p.Transaction)
	}
	if p.Handling != "" {
		applied = append(applied, "handling="+p.Handling)
	}
	if p.Timezone != "" {
		applied = append(applied, "timezone="+p.Timezone)
	}
	if p.EnforceMaxAffected() {
		applied = append(applied, "max-affected="+strconv.FormatInt(*p.MaxAffected, 10))
	}
	return applied
}
