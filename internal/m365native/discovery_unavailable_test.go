package m365native

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestOneDriveDiscoveryOnlySkipsInitialResourceNotFound(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		status                      int
		code                        string
		laterPage, sharepoint, skip bool
	}{
		{name: "unavailable", status: 404, code: "ResourceNotFound", skip: true},
		{name: "unauthorized", status: 401, code: "InvalidAuthenticationToken"},
		{name: "forbidden", status: 403, code: "accessDenied"},
		{name: "different404", status: 404, code: "itemNotFound"},
		{name: "continuation404", status: 404, code: "ResourceNotFound", laterPage: true},
		{name: "sharepoint404", status: 404, code: "ResourceNotFound", sharepoint: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newFakeExchange(t)
			base := x.client.http.Transport
			j := CollectionJob{Version: 1, Name: "discovery", Users: []string{"source@example.test"}, Services: []string{"OneDrive"}, ReconcileHours: 24}
			if tc.sharepoint {
				j.Users = nil
				j.Services = []string{"SharePoint"}
				j.SiteIDs = []string{"site1"}
			}
			x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/drives") {
					if tc.laterPage && r.URL.Query().Get("$skiptoken") == "" {
						return collectionJSON(r, 200, map[string]any{"value": []map[string]string{{"id": "drive1"}}, "@odata.nextLink": x.client.graph + strings.TrimPrefix(r.URL.Path, "/v1.0") + "?$skiptoken=next"}), nil
					}
					return collectionJSON(r, tc.status, map[string]any{"error": map[string]string{"code": tc.code, "message": "SECRET"}}), nil
				}
				return base.RoundTrip(r)
			})
			var warnings []DiscoveryIssue
			resources, e := x.client.discoverResources(context.Background(), j, func(w DiscoveryIssue) { warnings = append(warnings, w) })
			if tc.skip {
				if e != nil || len(resources) != 0 || len(warnings) != 1 || warnings[0].Scope != j.Users[0] || warnings[0].HTTPStatus != 404 || strings.Contains(warnings[0].Error, "SECRET") {
					t.Fatal(resources, warnings, e)
				}
			} else {
				var api *APIError
				if !errors.As(e, &api) || api.Status != tc.status || len(warnings) != 0 {
					t.Fatal("failure hidden", warnings, e)
				}
			}
		})
	}
}

func TestManagedUnavailableDriveRetainsPriorPointAndRetries(t *testing.T) {
	x := newFakeExchange(t)
	r := managedTestRepo(t)
	ctx := context.Background()
	j := CollectionJob{Version: 1, Name: ManagedJobName(43), Users: []string{"source@example.test", "next@example.test"}, Services: []string{"Mail", "OneDrive"}, ReconcileHours: 24}
	base := x.client.http.Transport
	round := 0
	driveChecks := 0
	x.client.http.Transport = collectionTransport(func(req *http.Request) (*http.Response, error) {
		p := req.URL.Path
		if strings.HasSuffix(p, "/drives") {
			if strings.Contains(p, "source@example.test") {
				driveChecks++
				if round == 1 {
					return collectionJSON(req, 404, map[string]any{"error": map[string]string{"code": "ResourceNotFound"}}), nil
				}
				return collectionJSON(req, 200, map[string]any{"value": []map[string]string{{"id": "drive1", "name": "Documents"}}}), nil
			}
			return collectionJSON(req, 200, map[string]any{"value": []any{}}), nil
		}
		if strings.HasSuffix(p, "/items/delta") || strings.HasSuffix(p, "/root/delta") {
			return collectionJSON(req, 200, map[string]any{"value": []any{}, "@odata.deltaLink": x.client.graph + strings.TrimPrefix(p, "/v1.0") + "?$deltatoken=next"}), nil
		}
		return base.RoundTrip(req)
	})
	var prior ManagedResource
	for round = 0; round < 3; round++ {
		result, e := x.client.CollectManaged(ctx, r, j, nil, "test")
		if e != nil || result.Snapshot == nil {
			t.Fatal(result, e)
		}
		set, e := ReadManagedSet(ctx, r, result.Snapshot.ID.String())
		if e != nil || len(set.Resources) != 3 {
			t.Fatal(set, e)
		}
		found := false
		for _, res := range set.Resources {
			if res.Resource.Service == "OneDrive" {
				found = true
				if round == 1 {
					if res.Current || res.Tree != prior.Tree || !res.Captured.Equal(prior.Captured) {
						t.Fatal("prior drive lost or relabelled fresh", res)
					}
				} else if !res.Current {
					t.Fatal("available drive not captured", res)
				}
				prior = res
			} else if !res.Current {
				t.Fatal("mail was not captured", res)
			}
		}
		if !found {
			t.Fatal("drive disappeared")
		}
		if round == 1 {
			if result.Report.Status != "warning" || len(result.Report.Warnings) != 1 || len(result.Report.Resources) != 2 {
				t.Fatal(result.Report)
			}
		} else if result.Report.Status != "success" || len(result.Report.Warnings) != 0 {
			t.Fatal(result.Report)
		}
	}
	if driveChecks != 3 {
		t.Fatal("discovery not retried", driveChecks)
	}
}

func TestCollectionUnavailableDriveContinuesOtherResources(t *testing.T) {
	x, dir, key, j, _ := collectionFixture(t)
	j.Services = []string{"Mail", "OneDrive"}
	base := x.client.http.Transport
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/drives") {
			return collectionJSON(r, 404, map[string]any{"error": map[string]string{"code": "ResourceNotFound"}}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/items/delta") {
			return collectionJSON(r, 200, map[string]any{"value": []any{}, "@odata.deltaLink": x.client.graph + strings.TrimPrefix(r.URL.Path, "/v1.0") + "?$deltatoken=next"}), nil
		}
		return base.RoundTrip(r)
	})
	report, e := x.client.CollectJob(context.Background(), dir, key, j)
	if e != nil || report.Status != "warning" || len(report.Warnings) != 1 || len(report.Resources) != 1 || report.Resources[0].Snapshot == "" {
		t.Fatal(fmt.Sprint(report), e)
	}
	j.Services = []string{"OneDrive"}
	report, e = x.client.CollectJob(context.Background(), dir, key, j)
	if e == nil || report.Status != "failed" {
		t.Fatal("empty backup reported success", report, e)
	}
}
