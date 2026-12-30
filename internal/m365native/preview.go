package m365native

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxManifest = 4 << 20
const maxPreviewBody = 128 << 10

// MailPreview is captured from the SAME native mailbox item and changeKey as
// its opaque payload. Body is plain text, never HTML. Missing properties remain
// distinguishable from false/empty values. No Outlook/native ID mapping is used.
type MailPreview struct {
	Subject        string     `json:"subject"`
	SenderName     string     `json:"senderName,omitempty"`
	SenderAddress  string     `json:"senderAddress,omitempty"`
	To             string     `json:"to,omitempty"` // display recipients, not authoritative SMTP addresses
	CC             string     `json:"cc,omitempty"`
	Received       *time.Time `json:"received,omitempty"`
	Sent           *time.Time `json:"sent,omitempty"`
	Read           *bool      `json:"read,omitempty"`
	HasAttachments *bool      `json:"hasAttachments,omitempty"`
	Body           string     `json:"body,omitempty"`
	BodyAvailable  bool       `json:"bodyAvailable"`
	BodyTruncated  bool       `json:"bodyTruncated"`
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
	if p == nil || len(p.Body) > maxPreviewBody || (!p.BodyAvailable && (p.Body != "" || p.BodyTruncated)) {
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
func (c *Client) mailPreview(ctx context.Context, mailbox, folder string, item Item) (*MailPreview, error) {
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
			return nil, errors.New("unexpected mailbox preview property response")
		}
		for _, v := range x.Properties {
			if !strings.EqualFold(v.ID, property) {
				return nil, errors.New("unexpected mailbox preview property")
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
	if len(out.Body) > maxPreviewBody {
		out.Body = out.Body[:maxPreviewBody]
		for !utf8.ValidString(out.Body) {
			out.Body = out.Body[:len(out.Body)-1]
		}
		out.BodyTruncated = true
	}
	if !validPreview(out) {
		return nil, errors.New("mailbox preview exceeds metadata bounds")
	}
	return out, nil
}
