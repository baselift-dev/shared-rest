package postgrest

import (
	"net/url"
	"testing"
)

func TestContentLocationCanonicalizesQueryParams(t *testing.T) {
	q := url.Values{}
	q.Set("b", "eq.1")
	q.Set("a", "eq.1")
	q.Set("d", "")
	if got := ContentLocation("no_pk", q); got != "/no_pk?a=eq.1&b=eq.1&d=" {
		t.Fatalf("content-location = %q", got)
	}
}

func TestContentLocationOmitsQuestionMarkWithoutParams(t *testing.T) {
	if got := ContentLocation("simple_pk", nil); got != "/simple_pk" {
		t.Fatalf("content-location = %q", got)
	}
}
