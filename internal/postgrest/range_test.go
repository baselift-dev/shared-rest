package postgrest

import (
	"errors"
	"net/http"
	"net/url"
	"testing"
)

func TestParseRangeHeaderOverridesQueryLimit(t *testing.T) {
	q := url.Values{}
	q.Set("limit", "3")
	h := http.Header{"Range": []string{"items=0-1"}}
	rng, err := ParseRange(q, h, http.MethodGet)
	if err != nil {
		t.Fatal(err)
	}
	if rng.Limit == nil || *rng.Limit != 2 || rng.Offset != 0 {
		t.Fatalf("range = %#v", rng)
	}
}

func TestParseStandardRangeUnitHeader(t *testing.T) {
	rng, err := ParseRange(url.Values{}, http.Header{
		"Range-Unit": []string{"items"},
		"Range":      []string{"2-4"},
	}, http.MethodGet)
	if err != nil {
		t.Fatal(err)
	}
	if rng.Limit == nil || *rng.Limit != 3 || rng.Offset != 2 || !rng.Requested {
		t.Fatalf("range = %#v", rng)
	}
}

func TestParseRangeNegativeOffsetIsNoop(t *testing.T) {
	q := url.Values{"offset": []string{"-4"}}
	rng, err := ParseRange(q, http.Header{}, http.MethodGet)
	if err != nil {
		t.Fatal(err)
	}
	if rng.Offset != 0 || !rng.Requested {
		t.Fatalf("range = %#v", rng)
	}
}

func TestParseRangeInvalidRangesUsePGRST103(t *testing.T) {
	cases := []struct {
		name    string
		q       url.Values
		h       http.Header
		details string
	}{
		{
			name:    "negative limit",
			q:       url.Values{"limit": []string{"-1"}},
			details: "Limit should be greater than or equal to zero.",
		},
		{
			name:    "lower greater than upper",
			h:       http.Header{"Range": []string{"items=1-0"}},
			details: "The lower boundary must be lower than or equal to the upper boundary in the Range header.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRange(tc.q, tc.h, http.MethodGet)
			var pe *Error
			if !errors.As(err, &pe) {
				t.Fatalf("error = %#v", err)
			}
			if pe.Status != http.StatusRequestedRangeNotSatisfiable || pe.Code != "PGRST103" || pe.Details != tc.details {
				t.Fatalf("postgrest error = %#v", pe)
			}
		})
	}
}

func TestRangeResponseStatusAndContentRange(t *testing.T) {
	total0 := int64(0)
	total15 := int64(15)
	cases := []struct {
		name       string
		rng        RangeSpec
		returned   int64
		total      *int64
		wantStatus int
		wantRange  string
		wantCode   string
	}{
		{
			name:       "empty without count",
			rng:        RangeSpec{},
			returned:   0,
			wantStatus: http.StatusOK,
			wantRange:  "*/*",
		},
		{
			name:       "empty with exact count",
			rng:        RangeSpec{},
			returned:   0,
			total:      &total0,
			wantStatus: http.StatusOK,
			wantRange:  "*/0",
		},
		{
			name:       "partial unknown total remains ok",
			rng:        RangeSpec{Limit: intPtr(3), Requested: true},
			returned:   3,
			wantStatus: http.StatusOK,
			wantRange:  "0-2/*",
		},
		{
			name:       "partial known total",
			rng:        RangeSpec{Limit: intPtr(3), Offset: 2, Requested: true},
			returned:   3,
			total:      &total15,
			wantStatus: http.StatusPartialContent,
			wantRange:  "2-4/15",
		},
		{
			name:       "complete known total",
			rng:        RangeSpec{},
			returned:   15,
			total:      &total15,
			wantStatus: http.StatusOK,
			wantRange:  "0-14/15",
		},
		{
			name:       "offset outside empty collection",
			rng:        RangeSpec{Offset: 1, Requested: true},
			returned:   0,
			total:      &total0,
			wantStatus: http.StatusRequestedRangeNotSatisfiable,
			wantRange:  "*/0",
			wantCode:   "PGRST103",
		},
		{
			name:       "offset past total",
			rng:        RangeSpec{Offset: 100, Requested: true},
			returned:   0,
			total:      &total15,
			wantStatus: http.StatusRequestedRangeNotSatisfiable,
			wantRange:  "*/15",
			wantCode:   "PGRST103",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rng.ContentRange(tc.returned, tc.total); got != tc.wantRange {
				t.Fatalf("content range = %q want %q", got, tc.wantRange)
			}
			status, err := tc.rng.ResponseStatus(tc.returned, tc.total)
			if status != tc.wantStatus {
				t.Fatalf("status = %d want %d", status, tc.wantStatus)
			}
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var pe *Error
			if !errors.As(err, &pe) || pe.Code != tc.wantCode {
				t.Fatalf("error = %#v", err)
			}
		})
	}
}

func intPtr(v int) *int {
	return &v
}

func TestUnknownFilterOperatorIsBadRequest(t *testing.T) {
	cases := []string{"noop.0", "ftsx.hello"}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			_, err := filterClause(`"col"`, raw, &Args{})
			var pe *Error
			if !errors.As(err, &pe) {
				t.Fatalf("error = %#v", err)
			}
			if pe.Status != http.StatusBadRequest || pe.Code != "PGRST100" || pe.Dedicated {
				t.Fatalf("postgrest error = %#v", pe)
			}
		})
	}
}
