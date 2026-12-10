package postgrest

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type RangeSpec struct {
	Limit     *int
	Offset    int
	Requested bool
}

func ParseRange(q url.Values, h http.Header, method string) (RangeSpec, error) {
	var r RangeSpec
	if limit := strings.TrimSpace(q.Get("limit")); limit != "" {
		n, err := strconv.Atoi(limit)
		if err != nil {
			return r, BadRequestf("bad limit %q", limit)
		}
		if n < 0 {
			return r, RangeNotSatisfiablef("Limit should be greater than or equal to zero.")
		}
		r.Limit = &n
		r.Requested = true
	}
	if offset := strings.TrimSpace(q.Get("offset")); offset != "" {
		n, err := strconv.Atoi(offset)
		if err != nil {
			return r, BadRequestf("bad offset %q", offset)
		}
		if n > 0 {
			r.Offset = n
		}
		r.Requested = true
	}
	if method != http.MethodGet {
		return r, nil
	}
	raw := strings.TrimSpace(h.Get("Range"))
	if raw == "" {
		return r, nil
	}
	value := raw
	if unit, rawValue, ok := strings.Cut(raw, "="); ok {
		if unit != "items" {
			return r, BadRequestf("unsupported Range header %q", raw)
		}
		value = rawValue
	} else if unit := strings.TrimSpace(h.Get("Range-Unit")); unit != "" && unit != "items" {
		return r, BadRequestf("unsupported Range header %q", raw)
	}
	startRaw, endRaw, ok := strings.Cut(value, "-")
	if !ok {
		return r, BadRequestf("bad Range header %q", raw)
	}
	start, err := strconv.Atoi(startRaw)
	if err != nil || start < 0 {
		return r, BadRequestf("bad Range start %q", startRaw)
	}
	r.Offset = start
	r.Requested = true
	if endRaw != "" {
		end, err := strconv.Atoi(endRaw)
		if err != nil {
			return r, BadRequestf("bad Range end %q", endRaw)
		}
		if end < start {
			return r, RangeNotSatisfiablef("The lower boundary must be lower than or equal to the upper boundary in the Range header.")
		}
		limit := end - start + 1
		r.Limit = &limit
	} else {
		r.Limit = nil
	}
	return r, nil
}

func (r RangeSpec) Apply(sql string) string {
	if r.Limit != nil {
		sql += fmt.Sprintf(" limit %d", *r.Limit)
	}
	if r.Offset > 0 {
		sql += fmt.Sprintf(" offset %d", r.Offset)
	}
	return sql
}

func (r RangeSpec) ContentRange(returned int64, total *int64) string {
	return r.responseRange(returned, total)
}

func (r RangeSpec) ResponseStatus(returned int64, total *int64) (int, error) {
	if total == nil {
		return http.StatusOK, nil
	}
	start := int64(r.Offset)
	end := start + returned - 1
	if start > *total {
		return http.StatusRequestedRangeNotSatisfiable, RangeNotSatisfiablef("An offset of %d was requested, but there are only %d rows.", start, *total)
	}
	if 1+end-start < *total {
		return http.StatusPartialContent, nil
	}
	return http.StatusOK, nil
}

func (r RangeSpec) responseRange(returned int64, total *int64) string {
	start := int64(r.Offset)
	end := start + returned - 1
	rangeString := "*"
	if returned > 0 && (total == nil || *total != 0) {
		rangeString = fmt.Sprintf("%d-%d", start, end)
	}
	suffix := "*"
	if total != nil {
		suffix = strconv.FormatInt(*total, 10)
	}
	return rangeString + "/" + suffix
}
