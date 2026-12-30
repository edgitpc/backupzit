package m365native

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

func collectionSiteURL(web string) (*url.URL, error) {
	u, e := url.Parse(web)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" || u.RawQuery != "" || !strings.HasSuffix(strings.ToLower(u.Hostname()), ".sharepoint.com") || strings.ContainsAny(u.Path, "\r\n\x00\\") {
		return nil, errors.New("siteUrls must be global-cloud SharePoint HTTPS site addresses")
	}
	return u, nil
}
func (c *Client) resolveCollectionSite(ctx context.Context, web string) (string, error) {
	u, e := collectionSiteURL(web)
	if e != nil {
		return "", e
	}
	path := "/sites/" + url.PathEscape(u.Hostname())
	if u.Path != "" && u.Path != "/" {
		path += ":" + u.EscapedPath()
	}
	var x struct {
		ID  string `json:"id"`
		URL string `json:"webUrl"`
	}
	if e = c.graphJSON(ctx, "GET", path+"?$select=id,webUrl", nil, &x, true); e != nil {
		return "", e
	}
	got, e := collectionSiteURL(x.URL)
	if e != nil || !safeResourceID(x.ID) || !strings.EqualFold(got.Host, u.Host) || !strings.EqualFold(strings.TrimRight(got.Path, "/"), strings.TrimRight(u.Path, "/")) {
		return "", errors.New("SharePoint discovery returned a different site")
	}
	return x.ID, nil
}
