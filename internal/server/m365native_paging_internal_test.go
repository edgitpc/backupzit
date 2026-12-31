package server

import (
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestNativeCatalogPaginationCursorPreservesTimeAndBounds(t *testing.T) {
	stamp := "2026-12-31T02:03:10.123456Z"
	query := url.Values{"before": {stamp}, "offset": {"100"}}.Encode()
	ctx, err := nativeCatalogRequest(httptest.NewRequest("GET", "/?"+query, nil))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := ctx.Value(nativeCatalogBeforeKey{}).(time.Time)
	if before.Format(time.RFC3339Nano) != stamp || ctx.Value(nativeCatalogOffsetKey{}) != 100 {
		t.Fatal("catalog cursor lost its exact cutoff or offset")
	}
	for _, q := range []string{"offset=100", "before=invalid", "before=" + stamp + "&offset=-100", "before=" + stamp + "&offset=1", "before=" + stamp + "&offset=1000100", "before=" + stamp + "&offset=bad"} {
		if _, err := nativeCatalogRequest(httptest.NewRequest("GET", "/?"+q, nil)); err == nil {
			t.Fatalf("accepted invalid page %s", q)
		}
	}
}
