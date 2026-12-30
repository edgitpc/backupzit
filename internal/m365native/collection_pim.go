package m365native

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode/utf8"
)

// Workload-specific views are optional READ-ONLY previews. They are accepted
// only when the returned identity and version equal the exported native item.
// Restoration always uses the unmodified opaque export, never this projection.
func (c *Client) structuredPreview(ctx context.Context, res Resource, it Item, out *MailPreview) (*MailPreview, error) {
	kind := "events"
	if res.Service == "Contacts" {
		kind = "contacts"
	}
	var raw map[string]json.RawMessage
	e := c.graphJSON(ctx, "GET", "/users/"+url.PathEscape(res.Account)+"/"+kind+"/"+url.PathEscape(it.ID), nil, &raw, true)
	unavailable := func() (*MailPreview, error) {
		out.Details = map[string]string{"Preview": "Structured preview unavailable; native payload is captured"}
		return out, nil
	}
	if e != nil {
		var api *APIError
		if errors.As(e, &api) && (api.Status == 403 || api.Status == 404) {
			return unavailable()
		}
		return nil, e
	}
	text := func(key string) string { var s string; _ = json.Unmarshal(raw[key], &s); return s }
	if text("id") != it.ID || text("changeKey") != it.ChangeKey {
		return unavailable()
	}
	out.Details = map[string]string{}
	if kind == "events" {
		if subject := text("subject"); subject != "" {
			out.Subject = subject
		}
		for _, field := range []string{"start", "end", "location", "organizer", "attendees", "recurrence", "isAllDay", "isCancelled"} {
			if v, ok := raw[field]; ok {
				if len(v) > 32768 {
					return nil, errors.New("event preview metadata exceeds bound")
				}
				out.Details[field] = string(v)
			}
		}
		var body struct {
			Type    string `json:"contentType"`
			Content string `json:"content"`
		}
		if json.Unmarshal(raw["body"], &body) == nil {
			if strings.EqualFold(body.Type, "html") {
				out.HTML = body.Content
				out.HTMLAvailable = true
			} else {
				out.Body = body.Content
				out.BodyAvailable = true
			}
		}
	} else {
		if name := text("displayName"); name != "" {
			out.Subject = name
		}
		for _, field := range []string{"givenName", "surname", "companyName", "jobTitle", "emailAddresses", "businessPhones", "homePhones", "mobilePhone", "businessAddress", "homeAddress", "birthday"} {
			if v, ok := raw[field]; ok {
				if len(v) > 32768 {
					return nil, errors.New("contact preview metadata exceeds bound")
				}
				var plain string
				if json.Unmarshal(v, &plain) == nil {
					out.Details[field] = plain
				} else {
					out.Details[field] = string(v)
				}
			}
		}
		out.Body = text("personalNotes")
		out.BodyAvailable = true
	}
	truncate := func(s string, n int) (string, bool) {
		if len(s) <= n {
			return s, false
		}
		s = s[:n]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
		return s, true
	}
	out.Body, out.BodyTruncated = truncate(out.Body, maxPreviewBody)
	out.HTML, out.HTMLTruncated = truncate(out.HTML, maxPreviewHTML)
	if !validPreview(out) {
		return nil, errors.New("invalid structured item preview")
	}
	return out, nil
}
