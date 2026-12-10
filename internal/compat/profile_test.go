package compat

import "testing"

func TestParseProfile(t *testing.T) {
	tests := []struct {
		raw  string
		want Profile
	}{
		{raw: "", want: V15},
		{raw: "v15", want: V15},
		{raw: "15-pre-release", want: V15},
		{raw: "v12", want: V12},
		{raw: "12.2.3", want: V12},
	}
	for _, tc := range tests {
		got, err := Parse(tc.raw)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("Parse(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	if _, err := Parse("v14"); err == nil {
		t.Fatal("expected unsupported profile error")
	}
}
