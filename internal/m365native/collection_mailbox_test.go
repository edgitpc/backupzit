package m365native

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestCollectionNativeServicesRestoreOpaqueDataAndTypedFolders(t *testing.T) {
	for _, kind := range []struct{ service, folder, item string }{{"Mail", "IPF.Note", "IPM.Note"}, {"Calendar", "IPF.Appointment", "IPM.Appointment"}, {"Contacts", "IPF.Contact", "IPM.Contact"}} {
		t.Run(kind.service, func(t *testing.T) {
			x, dir, key, j, res := collectionFixture(t)
			j.Services = []string{kind.service}
			res.Service = kind.service
			res.FolderType = kind.folder
			res.Key = resourceKey(testTenant, j.Name, res.Account, res.Service, res.ID)
			base := x.client.http.Transport
			creates := 0
			x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
				p := r.URL.Path
				if strings.HasSuffix(p, "/items/delta") {
					return collectionJSON(r, 200, map[string]any{"value": []Item{{ID: "item1", ChangeKey: "ck1", Type: kind.item}}, "@odata.deltaLink": x.client.graph + collectionDeltaPath(res) + "?$deltaToken=one"}), nil
				}
				if strings.Contains(p, "/users/source@example.test/events/") {
					return collectionJSON(r, 200, map[string]any{"id": "item1", "changeKey": "ck1", "subject": "Recurring meeting", "start": map[string]string{"dateTime": "2026-12-30T10:00:00", "timeZone": "Europe/Athens"}, "body": map[string]string{"contentType": "html", "content": "<p>Calendar body</p>"}}), nil
				}
				if strings.Contains(p, "/users/source@example.test/contacts/") {
					return collectionJSON(r, 200, map[string]any{"id": "item1", "changeKey": "ck1", "displayName": "Test contact", "emailAddresses": []map[string]string{{"address": "test@example.test"}}}), nil
				}
				if r.Method == "POST" && strings.Contains(p, targetBox) && strings.HasSuffix(p, "/folders") {
					creates++
					var v struct {
						Name string `json:"displayName"`
						Type string `json:"type"`
					}
					json.NewDecoder(r.Body).Decode(&v)
					if v.Type != kind.folder {
						t.Error("wrong native destination folder class", v.Type)
					}
					return collectionJSON(r, 201, Folder{ID: "created-folder", Name: v.Name, Type: v.Type}), nil
				}
				if r.Method == "GET" && strings.Contains(p, targetBox) && strings.HasSuffix(p, "/items/new-1") {
					return collectionJSON(r, 200, Item{ID: "new-1", ChangeKey: "new-key", Type: kind.item}), nil
				}
				return base.RoundTrip(r)
			})
			ctx := context.Background()
			point, e := x.client.CollectResource(ctx, dir, key, j, res)
			if e != nil {
				t.Fatal(e)
			}
			preview, e := LoadCollectionPreview(ctx, dir, key, point.Snapshot, "item1")
			if e != nil || preview == nil {
				t.Fatal(e)
			}
			if kind.service != "Mail" && len(preview.Details) == 0 {
				t.Fatal("structured preview absent")
			}
			_, n, e := PlanCollectionRestore(ctx, dir, key, point.Snapshot, []string{"item1"})
			if e != nil || n != 1 || creates != 0 || x.imports != 0 {
				t.Fatal("offline plan mutated tenant", e)
			}
			result, e := x.client.RestoreCollection(ctx, dir, key, point.Snapshot, []string{"item1"}, "target@example.test", filepath.Join(t.TempDir(), "journal.jsonl"), nil)
			if e != nil || result.Acknowledged != 1 || creates != 1 || x.imports != 1 {
				t.Fatal(result, e)
			}
			if kind.service == "Mail" && result.VerifiedAttachments != 1 {
				t.Fatal("archived attachment hashes not verified", result)
			}
			if string(x.imported[0]) != string(x.payloads["item1"]) {
				t.Fatal("opaque item was converted or changed")
			}
		})
	}
}
func TestCollectionArchivedAttachmentVerificationDetectsMismatch(t *testing.T) {
	x, dir, key, j, res := collectionFixture(t)
	base := x.client.http.Transport
	x.client.http.Transport = collectionTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/items/delta") {
			return collectionJSON(r, 200, map[string]any{"value": []Item{{ID: "item1", ChangeKey: "ck1", Type: "IPM.Note"}}, "@odata.deltaLink": x.client.graph + collectionDeltaPath(res) + "?$deltaToken=one"}), nil
		}
		return base.RoundTrip(r)
	})
	point, e := x.client.CollectResource(context.Background(), dir, key, j, res)
	if e != nil {
		t.Fatal(e)
	}
	p, e := LoadCollectionPoint(context.Background(), dir, key, point.Snapshot)
	if e != nil {
		t.Fatal(e)
	}
	x.verificationFailure = "changed-bytes"
	if _, e = x.client.verifyArchivedAttachments(context.Background(), "target@example.test", "new-1", p.Items[0].Attachments); e == nil {
		t.Fatal("changed attachment passed")
	}
}
