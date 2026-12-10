package postgrest

import (
	"errors"
	"net/http"
	"testing"
)

func TestParsePreferencesStrictInvalidUsesPGRST122RegardlessOrder(t *testing.T) {
	cases := []struct {
		name    string
		header  http.Header
		details string
	}{
		{
			name:    "invalid after strict",
			header:  http.Header{"Prefer": []string{"handling=strict, anything"}},
			details: "Invalid preferences: anything",
		},
		{
			name:    "invalid before strict",
			header:  http.Header{"Prefer": []string{"anything, handling=strict"}},
			details: "Invalid preferences: anything",
		},
		{
			name:    "multiple headers",
			header:  http.Header{"Prefer": []string{"handling=strict", "something, else"}},
			details: "Invalid preferences: something, else",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParsePreferences(tc.header)
			var pe *Error
			if !errors.As(err, &pe) {
				t.Fatalf("error = %#v", err)
			}
			if pe.Status != http.StatusBadRequest || pe.Code != "PGRST122" || pe.Message != "Invalid preferences given with handling=strict" || pe.Details != tc.details {
				t.Fatalf("postgrest error = %#v", pe)
			}
		})
	}
}

func TestParsePreferencesLenientInvalidIsIgnored(t *testing.T) {
	prefs, err := ParsePreferences(http.Header{"Prefer": []string{"anything, handling=lenient"}})
	if err != nil {
		t.Fatal(err)
	}
	if prefs.HandlingStrict || prefs.Header() != "handling=lenient" {
		t.Fatalf("prefs = %#v header=%q", prefs, prefs.Header())
	}
}

func TestPreferenceAppliedCanonicalOrderAndFirstWins(t *testing.T) {
	prefs, err := ParsePreferences(http.Header{"Prefer": []string{
		"return=representation, return=minimal, count=exact",
		"resolution=ignore-duplicates, missing=default, handling=strict, timezone=America/Los_Angeles, max-affected=10",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !prefs.ReturnRepresentation || prefs.ReturnMinimal {
		t.Fatalf("return prefs = %#v", prefs)
	}
	want := "resolution=ignore-duplicates, missing=default, return=representation, count=exact, handling=strict, timezone=America/Los_Angeles, max-affected=10"
	if got := prefs.Header(); got != want {
		t.Fatalf("header = %q want %q", got, want)
	}
}

func TestCountNoneIsAcceptedButNotApplied(t *testing.T) {
	prefs, err := ParsePreferences(http.Header{"Prefer": []string{"handling=strict, count=none"}})
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Count != "" {
		t.Fatalf("count = %q", prefs.Count)
	}
	if got := prefs.Header(); got != "handling=strict" {
		t.Fatalf("header = %q", got)
	}
}

func TestCountNoneParticipatesInFirstWins(t *testing.T) {
	noneFirst, err := ParsePreferences(http.Header{"Prefer": []string{"count=none, count=exact, handling=strict"}})
	if err != nil {
		t.Fatal(err)
	}
	if noneFirst.Count != "" || noneFirst.Header() != "handling=strict" {
		t.Fatalf("none-first prefs = %#v header=%q", noneFirst, noneFirst.Header())
	}

	exactFirst, err := ParsePreferences(http.Header{"Prefer": []string{"count=exact, count=none, handling=strict"}})
	if err != nil {
		t.Fatal(err)
	}
	if exactFirst.Count != "exact" || exactFirst.Header() != "count=exact, handling=strict" {
		t.Fatalf("exact-first prefs = %#v header=%q", exactFirst, exactFirst.Header())
	}
}

func TestTimezonePreferencePreservesValueCase(t *testing.T) {
	prefs, err := ParsePreferences(http.Header{"Prefer": []string{"timezone=America/Los_Angeles"}})
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Timezone != "America/Los_Angeles" || prefs.Header() != "timezone=America/Los_Angeles" {
		t.Fatalf("prefs = %#v header=%q", prefs, prefs.Header())
	}
}

func TestMaxAffectedOnlyAppliesWithStrictHandling(t *testing.T) {
	lenient, err := ParsePreferences(http.Header{"Prefer": []string{"handling=lenient, max-affected=1"}})
	if err != nil {
		t.Fatal(err)
	}
	if lenient.EnforceMaxAffected() || lenient.Header() != "handling=lenient" {
		t.Fatalf("lenient prefs = %#v header=%q", lenient, lenient.Header())
	}

	strict, err := ParsePreferences(http.Header{"Prefer": []string{"handling=strict, max-affected=1"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strict.EnforceMaxAffected() || strict.Header() != "handling=strict, max-affected=1" {
		t.Fatalf("strict prefs = %#v header=%q", strict, strict.Header())
	}
}

func TestInvalidMaxAffectedUsesStrictPreferenceError(t *testing.T) {
	for _, raw := range []string{"max-affected", "max-affected=abc", "max-affected=-1"} {
		t.Run(raw, func(t *testing.T) {
			_, err := ParsePreferences(http.Header{"Prefer": []string{"handling=strict, " + raw}})
			var pe *Error
			if !errors.As(err, &pe) {
				t.Fatalf("error = %#v", err)
			}
			if pe.Code != "PGRST122" || pe.Details != "Invalid preferences: "+raw {
				t.Fatalf("postgrest error = %#v", pe)
			}
		})
	}
}

func TestInvalidMaxAffectedIsIgnoredWithLenientHandling(t *testing.T) {
	prefs, err := ParsePreferences(http.Header{"Prefer": []string{"handling=lenient, max-affected=abc"}})
	if err != nil {
		t.Fatal(err)
	}
	if prefs.MaxAffected != nil || prefs.Header() != "handling=lenient" {
		t.Fatalf("prefs = %#v header=%q", prefs, prefs.Header())
	}
}

func TestTransactionPreferencesAreRecognizedButNotApplied(t *testing.T) {
	prefs, err := ParsePreferences(http.Header{"Prefer": []string{"handling=strict, tx=rollback, tx=commit"}})
	if err != nil {
		t.Fatal(err)
	}
	if prefs.Transaction != "rollback" {
		t.Fatalf("transaction = %q", prefs.Transaction)
	}
	if got := prefs.Header(); got != "handling=strict" {
		t.Fatalf("header = %q", got)
	}

	_, err = ParsePreferences(http.Header{"Prefer": []string{"handling=strict, tx=maybe"}})
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("error = %#v", err)
	}
	if pe.Code != "PGRST122" || pe.Details != "Invalid preferences: tx=maybe" {
		t.Fatalf("postgrest error = %#v", pe)
	}
}
