package m365native

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestDiscoveryReportsEveryFailedScopeWithoutWrites(t *testing.T) {
	x := newFakeExchange(t)
	base := x.client.http.Transport
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/v1.0/") && r.Method != "GET" {
			t.Fatal("discovery attempted a write", r.Method, p)
		}
		missing := func() (*http.Response, error) {
			return collectionJSON(r, 404, map[string]any{"error": map[string]string{"code": "ResourceNotFound", "message": "SECRET upstream message must not leak"}}), nil
		}
		switch {
		case strings.Contains(p, "/missing@example.test/settings/exchange"):
			return missing()
		case strings.HasSuffix(p, "/source@example.test/drives"):
			return missing()
		case strings.HasSuffix(p, "/missing@example.test/drives"):
			return collectionJSON(r, 200, map[string]any{"value": []any{}}), nil
		case p == "/v1.0/sites/tenant.sharepoint.com:/sites/missing":
			return missing()
		case p == "/v1.0/sites/tenant.sharepoint.com:/sites/known":
			return collectionJSON(r, 200, map[string]string{"id": "known-site", "webUrl": "https://tenant.sharepoint.com/sites/known"}), nil
		case p == "/v1.0/sites/known-site/drives":
			return collectionJSON(r, 200, map[string]any{"value": []map[string]string{{"id": "drive-known", "name": "Documents"}}}), nil
		}
		return base.RoundTrip(r)
	})
	j := CollectionJob{Version: 1, Name: "discovery-test", ReconcileHours: 24, Users: []string{"source@example.test", "missing@example.test"}, Services: []string{"Mail", "OneDrive", "SharePoint"}, SiteURLs: []string{"https://tenant.sharepoint.com/sites/missing", "https://tenant.sharepoint.com/sites/known"}}
	report, e := x.client.InspectResources(context.Background(), j)
	if e != nil {
		t.Fatal(e)
	}
	if !report.ReadOnly || report.RepositoryWrites != 0 || report.Checked != 6 || len(report.Issues) != 3 || len(report.Empty) != 1 || report.Resources < 2 {
		t.Fatalf("incomplete diagnosis: %+v", report)
	}
	want := map[string]bool{"source@example.test/OneDrive": true, "missing@example.test/Mailbox": true, "https://tenant.sharepoint.com/sites/missing/SharePoint": true}
	for _, issue := range report.Issues {
		if !want[issue.Scope+"/"+issue.Service] || issue.HTTPStatus != 404 || issue.Code != "ResourceNotFound" || strings.Contains(issue.Error, "SECRET") {
			t.Fatal("wrong scope or unsafe error", issue)
		}
	}
	if report.Empty[0].Scope != "missing@example.test" || report.Empty[0].Service != "OneDrive" {
		t.Fatal(report.Empty)
	}
	j.Users = []string{"source@example.test"}
	j.NoOneDrive = []string{"SOURCE@example.test"}
	j.SiteURLs = nil
	j.Services = []string{"OneDrive"}
	report, e = x.client.InspectResources(context.Background(), j)
	if e != nil || report.Checked != 0 || len(report.ExcludedOneDrive) != 1 {
		t.Fatal("explicit exclusion ignored", report, e)
	}
	j.NoOneDrive = nil
	_, e = x.client.DiscoverResources(context.Background(), j)
	var api *APIError
	if !errors.As(e, &api) || !strings.Contains(e.Error(), "OneDrive for source@example.test") {
		t.Fatal("context lost upstream error identity", e)
	}
}
