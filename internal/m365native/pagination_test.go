package m365native

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

func collectionForTest(t *testing.T, path string) collectionID {
	t.Helper()
	u, e := url.Parse(path)
	if e != nil {
		t.Fatal(e)
	}
	id, e := nativeCollection(u.EscapedPath())
	if e != nil {
		t.Fatal(e)
	}
	return id
}

func TestNativePaginationEquivalentEncodings(t *testing.T) {
	const graph = "https://graph.microsoft.com/v1.0"
	const current = "/admin/exchange/mailboxes/MBX:one@tenant/folders"
	want := collectionForTest(t, current)
	for _, next := range []string{
		graph + current + "?%24skiptoken=a%2Bb%2Fc%3D",
		graph + "/admin/exchange/mailboxes/MBX%3Aone%40tenant/folders?%24skip=10",
		graph + "/admin/exchange/mailboxes/MBX%3aone%40tenant/folders?$skip=10",
		graph + "/admin/exchange/mailboxes('MBX%3Aone%40tenant')/folders?$skip=10",
		graph + "/admin/exchange/mailboxes%28%27MBX%3Aone%40tenant%27%29/folders?$skip=10",
		"https://GRAPH.microsoft.com:443/v1.0/admin/exchange/mailboxes('MBX:one@tenant')/folders?$skip=10",
		"/v1.0/admin/exchange/mailboxes('MBX:one@tenant')/folders?$skip=10",
		"?%24skiptoken=opaque%2B%2F%3D",
	} {
		t.Run(next, func(t *testing.T) {
			path, e := nextCollectionPath(graph, current, next, want)
			if e != nil {
				t.Fatal(e)
			}
			got, _ := url.Parse(graph + path)
			original, _ := url.Parse(next)
			if got.RawQuery != original.RawQuery {
				t.Fatal("opaque query was changed")
			}
			if collectionForTest(t, path) != want {
				t.Fatal("resource identity changed")
			}
		})
	}
}

func TestNativePaginationBindsFolderAndMailbox(t *testing.T) {
	const graph = "https://graph.microsoft.com/v1.0"
	folder := "abc/def+with'quote="
	current := "/admin/exchange/mailboxes/MBX:one@tenant/folders/" + url.PathEscape(folder) + "/items"
	want := collectionForTest(t, current)
	quoted := url.PathEscape("folders('" + strings.ReplaceAll(folder, "'", "''") + "')")
	next := graph + "/admin/exchange/mailboxes('MBX:one@tenant')/" + quoted + "/items?$skip=1"
	if _, e := nextCollectionPath(graph, current, next, want); e != nil {
		t.Fatal(e)
	}
	bad := []string{
		"https://evil.example/v1.0" + current,
		"https://graph.microsoft.com.evil.example/v1.0" + current,
		"https://user@graph.microsoft.com/v1.0" + current,
		"https://graph.microsoft.com:444/v1.0" + current,
		"http://graph.microsoft.com/v1.0" + current,
		"https://graph.microsoft.com/beta" + current,
		graph + current + "#fragment",
		graph + strings.Replace(current, "MBX:one@tenant", "MBX:other@tenant", 1),
		graph + strings.Replace(current, "MBX:one@tenant", "MBX:one@tenant-suffix", 1),
		graph + strings.Replace(current, "MBX:one@tenant", "MBX%253Aone%40tenant", 1),
		graph + "/admin/exchange/mailboxes/MBX:one@tenant/folders/another/items",
		graph + "/admin/exchange/mailboxes/MBX:one@tenant/folders",
		graph + "/admin/exchange/mailboxes/MBX:one@tenant/foldersExtra",
		graph + "/admin/exchange/mailboxes/MBX:one@tenant/exportItems",
		graph + "/admin/exchange/mailboxes/MBX:one@tenant/folders/%2e%2e/items",
		graph + "/admin/exchange/mailboxes('MBX:one@tenant')/folders('unescaped'quote')/items",
	}
	for _, next := range bad {
		if _, e := nextCollectionPath(graph, current, next, want); e == nil {
			t.Errorf("accepted different/invalid collection %q", next)
		}
	}
}

func TestNativeFolderPagingODataAndEncoding(t *testing.T) {
	for _, key := range []string{"MBX%3Asource%40tenant", "('MBX%3Asource%40tenant')"} {
		t.Run(key, func(t *testing.T) {
			x := newFakeExchange(t)
			path := "/admin/exchange/mailboxes/" + key + "/folders"
			if strings.HasPrefix(key, "(") {
				path = "/admin/exchange/mailboxes" + key + "/folders"
			}
			x.next = x.server.URL + "/v1.0" + path + "?%24skip=1"
			folders, e := x.client.Folders(context.Background(), sourceBox)
			if e != nil || len(folders) != 2 {
				t.Fatalf("paging: %v %v", folders, e)
			}
		})
	}
}

func TestNativePaginationDiagnosticRedactsValues(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/admin/exchange/mailboxes('SECRET-mailbox')/folders/", "/admin/exchange/mailboxes('<key>')/folders/<empty>"},
		{"/admin/exchange/Mailboxes(SECRET-mailbox)/Folders()", "/admin/exchange/Mailboxes(<key>)/Folders()"},
		{"/admin/exchange/mailboxes/SECRET-mailbox/folders('SECRET-folder')/items", "/admin/exchange/mailboxes/<key>/folders('<key>')/items"},
		{"/admin/exchange/mailboxes(%22SECRET-mailbox%22)/folders", "/admin/exchange/mailboxes(\"<key>\")/folders"},
		{"/admin/exchange/mailboxes('SECRET-mailbox')?authtoken=SECRET-token", "/admin/exchange/mailboxes(<unrecognized>)"},
	} {
		if got := collectionShape(tc.path); got != tc.want || strings.Contains(got, "SECRET") {
			t.Errorf("diagnostic %q, want %q", got, tc.want)
		}
	}
	const current = "/admin/exchange/mailboxes/MBX:one@tenant/folders"
	want := collectionForTest(t, current)
	_, err := nextCollectionPath("https://graph.microsoft.com/v1.0", current, "https://graph.microsoft.com/v1.0/admin/exchange/mailboxes(SECRET-mailbox)/folders/?$skiptoken=SECRET-token", want)
	if err == nil || !strings.Contains(err.Error(), "structure=") || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "skiptoken") {
		t.Fatalf("unsafe/missing diagnostic: %v", err)
	}
}

func TestNativePaginationMixedCaseLabels(t *testing.T) {
	const graph = "https://graph.microsoft.com/v1.0"
	const mailbox = "MBX:CaseSensitive@tenant"
	for _, tc := range []struct{ current, next string }{
		{"/admin/exchange/mailboxes/" + mailbox + "/folders", "/admin/Exchange/Mailboxes/" + mailbox + "/folders"},
		{"/admin/exchange/mailboxes/" + mailbox + "/folders", "/ADMIN/Exchange/Mailboxes('" + mailbox + "')/Folders"},
		{"/admin/exchange/mailboxes/" + mailbox + "/folders/CaseSensitiveFolder/items", "/admin/Exchange/Mailboxes('" + mailbox + "')/Folders('CaseSensitiveFolder')/Items"},
	} {
		want := collectionForTest(t, tc.current)
		next := graph + tc.next + "?%24skiptoken=opaque%2B%2F"
		got, err := nextCollectionPath(graph, tc.current, next, want)
		if err != nil {
			t.Fatalf("mixed-case API labels rejected: %v", err)
		}
		if got != tc.next+"?%24skiptoken=opaque%2B%2F" {
			t.Fatalf("continuation URL was rewritten: %s", got)
		}
		changedMailbox := strings.Replace(next, "CaseSensitive@tenant", "casesensitive@tenant", 1)
		if _, err := nextCollectionPath(graph, tc.current, changedMailbox, want); err == nil {
			t.Fatal("mailbox ID became case-insensitive")
		}
		if strings.Contains(tc.next, "CaseSensitiveFolder") {
			changedFolder := strings.Replace(next, "CaseSensitiveFolder", "casesensitivefolder", 1)
			if _, err := nextCollectionPath(graph, tc.current, changedFolder, want); err == nil {
				t.Fatal("folder ID became case-insensitive")
			}
		}
	}
}

func TestNativeFolderPagingTenantLabelCasing(t *testing.T) {
	x := newFakeExchange(t)
	x.next = x.server.URL + "/v1.0/admin/Exchange/Mailboxes/" + sourceBox + "/folders?%24skip=1"
	folders, err := x.client.Folders(context.Background(), sourceBox)
	if err != nil || len(folders) != 2 {
		t.Fatalf("tenant continuation URL: %v %v", folders, err)
	}
}
