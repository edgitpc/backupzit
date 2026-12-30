package m365workspace

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/max-zit/backupzit/internal/m365native"
	"io"
	"net/http"
	"net/url"
	"strconv"
)

// A preview ticket authorizes exactly one immutable item, not the portal API.
// A sandboxed frame has an opaque origin and cannot rely on session cookies.
// Even if message content discloses its own frame URL, the ticket cannot be
// changed to read another message or used for any restore/control operation.
func (w *Workspace) previewTicket(snapshot string, index int) string {
	mac := hmac.New(sha256.New, []byte(w.session))
	_, _ = fmt.Fprintf(mac, "native-html-preview\x00%s\x00%d", snapshot, index)
	return hex.EncodeToString(mac.Sum(nil))
}
func (w *Workspace) previewURL(snapshot string, index int) string {
	q := url.Values{"snapshot": {snapshot}, "item": {strconv.Itoa(index)}, "ticket": {w.previewTicket(snapshot, index)}}
	return w.opts.Prefix + "/api/preview?" + q.Encode()
}
func (w *Workspace) htmlPreview(out http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	snapshot := q.Get("snapshot")
	index, e := strconv.Atoi(q.Get("item"))
	got, decodeErr := hex.DecodeString(q.Get("ticket"))
	want, _ := hex.DecodeString(w.previewTicket(snapshot, index))
	if e != nil || decodeErr != nil || !fullID(snapshot) || index < 0 || index >= 100000 || !hmac.Equal(got, want) {
		http.Error(out, "Invalid item preview ticket", http.StatusForbidden)
		return
	}
	sample, e := w.load(r.Context(), snapshot)
	if e != nil || index >= len(sample.Manifest.Items) {
		http.Error(out, "Preview unavailable or restore point damaged", http.StatusUnprocessableEntity)
		return
	}
	preview := sample.Manifest.Items[index].Preview
	if w.opts.Data != nil {
		var v *ItemPreview
		v, e = w.opts.Data.Preview(r.Context(), snapshot, sample.Manifest.Items[index].ID)
		if e == nil {
			preview = v.Preview
		}
	} else if w.opts.Collections {
		preview, e = m365native.LoadCollectionPreview(r.Context(), w.opts.Repository, w.opts.KeyFile, snapshot, sample.Manifest.Items[index].ID)
		if e != nil {
			http.Error(out, "Preview integrity failure", 422)
			return
		}
	}
	if preview == nil || !preview.HTMLAvailable {
		http.Error(out, "HTML was not captured for this message", http.StatusNotFound)
		return
	}
	// The HTTP sandbox also applies if this URL is opened outside its iframe.
	// No allow-scripts, allow-same-origin, forms, popups or top-navigation grants.
	// Remote images/styles/fonts are explicitly allowed, per operator preference.
	out.Header().Set("Content-Type", "text/html; charset=utf-8")
	out.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; script-src 'none'; style-src 'unsafe-inline' https: http:; img-src https: http: data:; font-src https: http: data:; connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'")
	out.Header().Set("X-Frame-Options", "SAMEORIGIN")
	out.Header().Set("Referrer-Policy", "no-referrer")
	out.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), clipboard-read=(), clipboard-write=()")
	_, _ = io.WriteString(out, preview.HTML)
}
