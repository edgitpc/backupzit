package m365native

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxManifest = 32 << 20
const maxPreviewHTML = 256 << 10
const maxPreviewBody = 128 << 10

// MailPreview is captured from the SAME native mailbox item and changeKey as
// its opaque payload. Body is plain text; HTML is a separately captured, untrusted
// representation and must never be inserted into the portal DOM. Missing fields remain
// distinguishable from false/empty values. A Graph body fallback is accepted
// only after exact response item-ID and change-key checks against the native item.
type MailPreview struct {
	Details        map[string]string `json:"details,omitempty"`
	Subject        string            `json:"subject"`
	SenderName     string            `json:"senderName,omitempty"`
	SenderAddress  string            `json:"senderAddress,omitempty"`
	To             string            `json:"to,omitempty"` // display recipients, not authoritative SMTP addresses
	CC             string            `json:"cc,omitempty"`
	Received       *time.Time        `json:"received,omitempty"`
	Sent           *time.Time        `json:"sent,omitempty"`
	Read           *bool             `json:"read,omitempty"`
	HasAttachments *bool             `json:"hasAttachments,omitempty"`
	Body           string            `json:"body,omitempty"`
	BodyAvailable  bool              `json:"bodyAvailable"`
	BodyTruncated  bool              `json:"bodyTruncated"`
	HTML           string            `json:"html,omitempty"`
	HTMLAvailable  bool              `json:"htmlAvailable,omitempty"`
	HTMLTruncated  bool              `json:"htmlTruncated,omitempty"`
}

var previewProperties = []string{
	"String 0x0037",     // PidTagSubject
	"String 0x0C1A",     // PidTagSenderName
	"String 0x5D01",     // PidTagSenderSmtpAddress
	"String 0x0E04",     // PidTagDisplayTo
	"String 0x0E03",     // PidTagDisplayCc
	"SystemTime 0x0E06", // PidTagMessageDeliveryTime
	"SystemTime 0x0039", // PidTagClientSubmitTime
	"Integer 0x0E07",    // PidTagMessageFlags: read=1, has attachments=16
	"String 0x1000",     // PidTagBody (plain text)
}

func validUPN(s string) bool {
	return len(s) < 512 && strings.Contains(s, "@") && !strings.ContainsAny(s, "/\\\r\n\x00 ")
}
func validPreview(p *MailPreview) bool {
	if p != nil {
		if len(p.Details) > 30 {
			return false
		}
		for k, v := range p.Details {
			if len(k) > 256 || len(v) > 32768 || !utf8.ValidString(k) || !utf8.ValidString(v) {
				return false
			}
		}
	}
	if p == nil || len(p.HTML) > maxPreviewHTML || !utf8.ValidString(p.HTML) || (!p.HTMLAvailable && (p.HTML != "" || p.HTMLTruncated)) || len(p.Body) > maxPreviewBody || (!p.BodyAvailable && (p.Body != "" || p.BodyTruncated)) {
		return false
	}
	for _, s := range []string{p.Subject, p.SenderName, p.SenderAddress, p.To, p.CC} {
		if len(s) > 8192 || !utf8.ValidString(s) {
			return false
		}
	}
	return utf8.ValidString(p.Body)
}

// CaptureReadableSample captures a small native mail sample plus an offline
// browsing catalog. Every property read must return the listed item's exact
// changeKey; Export enforces the same key again before the manifest commits.
func (c *Client) CaptureReadableSample(ctx context.Context, user, folder, dir string, limit int) (*Bundle, error) {
	if !validUPN(user) {
		return nil, errors.New("enter a source user principal name")
	}
	mailbox, e := c.PrimaryMailbox(ctx, user)
	if e != nil {
		return nil, e
	}
	folders, e := c.Folders(ctx, mailbox)
	if e != nil {
		return nil, e
	}
	for _, f := range folders {
		if f.ID == folder && f.Type == "IPF.Note" {
			return c.captureSample(ctx, mailbox, folder, dir, limit, user, f.Name)
		}
	}
	return nil, errors.New("select a native mail folder belonging to the source mailbox")
}
func (c *Client) mailPreview(ctx context.Context, mailbox, folder, user string, item Item) (*MailPreview, error) {
	p, e := mailboxPath(mailbox)
	if e != nil {
		return nil, e
	}
	values := map[string]string{}
	for _, property := range previewProperties {
		var x struct {
			ID         string `json:"id"`
			ChangeKey  string `json:"changeKey"`
			Properties []struct {
				ID    string `json:"id"`
				Value string `json:"value"`
			} `json:"singleValueExtendedProperties"`
		}
		q := url.Values{"$expand": {"singleValueExtendedProperties($filter=id eq '" + property + "')"}}
		path := p + "/folders/" + url.PathEscape(folder) + "/items/" + url.PathEscape(item.ID) + "?" + q.Encode()
		if e = c.graphJSON(ctx, "GET", path, nil, &x, true); e != nil {
			return nil, e
		}
		if x.ID != item.ID || x.ChangeKey == "" || x.ChangeKey != item.ChangeKey {
			return nil, errors.New("message changed while reading its preview; capture again from a stable folder")
		}
		if len(x.Properties) > 1 {
			return nil, fmt.Errorf("unexpected mailbox preview property response (requested=%s, count=%d)", property, len(x.Properties))
		}
		for _, v := range x.Properties {
			if !samePreviewProperty(v.ID, property) {
				return nil, fmt.Errorf("unexpected mailbox preview property (requested=%s, returned=%s)", property, previewPropertyShape(v.ID))
			}
			values[property] = v.Value
		}
	}
	out := &MailPreview{Subject: values[previewProperties[0]], SenderName: values[previewProperties[1]], SenderAddress: values[previewProperties[2]], To: values[previewProperties[3]], CC: values[previewProperties[4]]}
	for property, dest := range map[string]**time.Time{previewProperties[5]: &out.Received, previewProperties[6]: &out.Sent} {
		if s, ok := values[property]; ok {
			v, e := time.Parse(time.RFC3339Nano, s)
			if e != nil {
				return nil, errors.New("invalid mailbox preview timestamp")
			}
			*dest = &v
		}
	}
	if s, ok := values[previewProperties[7]]; ok {
		flags, e := strconv.ParseUint(s, 10, 32)
		if e != nil {
			return nil, errors.New("invalid mailbox message flags")
		}
		read, attach := flags&1 != 0, flags&16 != 0
		out.Read = &read
		out.HasAttachments = &attach
	}
	out.Body, out.BodyAvailable = values[previewProperties[8]]
	if !out.BodyAvailable {
		out.Body, e = c.messageBody(ctx, user, item)
		if e != nil {
			return nil, e
		}
		out.BodyAvailable = true
	}
	if len(out.Body) > maxPreviewBody {
		out.Body = out.Body[:maxPreviewBody]
		for !utf8.ValidString(out.Body) {
			out.Body = out.Body[:len(out.Body)-1]
		}
		out.BodyTruncated = true
	}
	htmlBody, e := c.messageBodyFormat(ctx, user, item, "html")
	if e != nil {
		return nil, e
	}
	out.HTMLAvailable = true
	out.HTML = htmlBody
	if len(out.HTML) > maxPreviewHTML {
		out.HTML = out.HTML[:maxPreviewHTML]
		for !utf8.ValidString(out.HTML) {
			out.HTML = out.HTML[:len(out.HTML)-1]
		}
		out.HTMLTruncated = true
	}
	if !validPreview(out) {
		return nil, errors.New("mailbox preview exceeds metadata bounds")
	}
	return out, nil
}

// Property tags are numeric identifiers, not padded display strings. Compare
// the explicit type and numeric property ID; never accept an unrelated tag,
// a full 32-bit property-tag/type combination, or a named-property namespace.
var previewPropertyRE = regexp.MustCompile(`(?i)^(String|Integer|SystemTime) 0x([0-9a-f]{1,8})$`)

func parsePreviewProperty(s string) (string, uint64, bool) {
	parts := previewPropertyRE.FindStringSubmatch(s)
	if parts == nil {
		return "", 0, false
	}
	n, e := strconv.ParseUint(parts[2], 16, 32)
	return strings.ToLower(parts[1]), n, e == nil && n >= 1 && n <= 0x7fff
}
func samePreviewProperty(a, b string) bool {
	ak, an, aok := parsePreviewProperty(a)
	bk, bn, bok := parsePreviewProperty(b)
	return aok && bok && ak == bk && an == bn
}

// Diagnostics expose only a bounded type/hex property identifier. No returned
// values, arbitrary IDs, message content, request URLs or tokens are printed.
func previewPropertyShape(s string) string {
	parts := previewPropertyRE.FindStringSubmatch(s)
	if parts == nil {
		return "unrecognized-format"
	}
	return parts[1] + " 0x" + parts[2]
}

// messageBody reads the supported message body field rather than depending on
// PR_BODY being exposed through native extended properties. Native IDs are not
// assumed interchangeable with Outlook IDs: each successful response must prove
// the exact requested ID AND native changeKey. An invalid ID, omitted body,
// unsupported type, permission error or mismatch fails this capture. There is
// deliberately no subject/date search or guessed ID conversion fallback.
// https://learn.microsoft.com/en-us/graph/api/message-get?view=graph-rest-1.0
func (c *Client) messageBody(ctx context.Context, user string, item Item) (string, error) {
	return c.messageBodyFormat(ctx, user, item, "text")
}
func (c *Client) messageBodyFormat(ctx context.Context, user string, item Item, format string) (string, error) {
	if format != "text" && format != "html" {
		return "", errors.New("unsupported preview body representation")
	}
	if !validUPN(user) || item.ID == "" || item.ChangeKey == "" {
		return "", errors.New("missing source identity for message body capture")
	}
	var x struct {
		ID        string `json:"id"`
		ChangeKey string `json:"changeKey"`
		Body      *struct {
			ContentType string  `json:"contentType"`
			Content     *string `json:"content"`
		} `json:"body"`
	}
	query := url.Values{"$select": {"id,changeKey,body"}}
	path := "/users/" + url.PathEscape(user) + "/messages/" + url.PathEscape(item.ID) + "?" + query.Encode()
	headers := http.Header{"Prefer": {`outlook.body-content-type="` + format + `"`}}
	if e := c.graphJSONHeaders(ctx, http.MethodGet, path, nil, &x, true, headers); e != nil {
		return "", fmt.Errorf("read matching message body: %w", e)
	}
	if x.ID != item.ID || x.ChangeKey == "" || x.ChangeKey != item.ChangeKey {
		return "", errors.New("message body identity or version differs from the native capture; no complete capture was saved")
	}
	if x.Body == nil || x.Body.Content == nil {
		return "", errors.New("Microsoft omitted the message body; no complete readable capture was saved")
	}
	if !strings.EqualFold(x.Body.ContentType, format) {
		return "", fmt.Errorf("Microsoft did not return the requested %s message body; no complete readable capture was saved", format)
	}
	if !utf8.ValidString(*x.Body.Content) {
		return "", errors.New("Microsoft returned an invalid message body encoding")
	}
	return *x.Body.Content, nil
}
