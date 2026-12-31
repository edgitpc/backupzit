package m365workspace

import (
	"context"
	"io"
	"mime"
	"net/http"

	"github.com/max-zit/backupzit/internal/m365native"
)

// DataSource supplies an already-authorized console job's archive. The console
// wraps EVERY request in its normal session/RBAC middleware. These callbacks
// never receive certificate/private-key material or Microsoft access tokens.
type CatalogPage struct {
	Points []PointSummary `json:"points"`
	Next   string         `json:"next,omitempty"`
}

type DataSource struct {
	CatalogPage func(context.Context) (CatalogPage, error)
	Catalog     func(context.Context) ([]PointSummary, error)
	Load        func(context.Context, string) (*m365native.RepositorySample, error)
	Preview     func(context.Context, string, string) (*ItemPreview, error)
	Download    func(context.Context, string, string, int, io.Writer) (string, error)
	Plan        func(context.Context, string, []string, string) (int, error)
}
type ItemPreview struct {
	Preview      *m365native.MailPreview         `json:"preview"`
	Attachments  []m365native.CapturedAttachment `json:"attachments"`
	Downloadable bool                            `json:"downloadable"`
}

// ConsoleActor must return an identity established by the host console's
// authenticated middleware; it is not an HTTP header or a supplied username.
type ConsoleActor func(*http.Request) string

func (w *Workspace) providerDownload(out http.ResponseWriter, r *http.Request, ref, id string, index int) {
	// The provider must verify a pinned archived file before writing. Its name is
	// supplied from a separate metadata lookup to avoid buffering the whole file.
	v, e := w.opts.Data.Preview(r.Context(), ref, id)
	if e != nil {
		http.Error(out, "File unavailable", 422)
		return
	}
	name := ""
	if index >= 0 {
		if index < len(v.Attachments) && v.Attachments[index].Data != nil {
			name = v.Attachments[index].Name
		}
	} else if v.Downloadable && v.Preview != nil {
		name = v.Preview.Subject
	}
	if name == "" {
		http.Error(out, "File unavailable", 422)
		return
	}
	out.Header().Set("Content-Type", "application/octet-stream")
	out.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	if _, e = w.opts.Data.Download(r.Context(), ref, id, index, out); e != nil {
		panic(http.ErrAbortHandler)
	}
}
