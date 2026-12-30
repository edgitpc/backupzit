package m365native

import (
	"context"
	"errors"
	"github.com/max-zit/backupzit/internal/repo"
)

// RestoreProgress reports durable journal phases. "imported" means Microsoft
// acknowledged the import, not independent fidelity verification.
type RestoreProgress struct {
	ConsoleRun          int64  `json:"consoleRun,omitempty"`
	Phase               string `json:"phase"`
	VerifiedAttachments int    `json:"verifiedAttachments,omitempty"`
	SourceID            string `json:"sourceId,omitempty"`
	ImportedID          string `json:"importedId,omitempty"`
	FolderName          string `json:"folderName,omitempty"`
}

// RestoreRepositorySelection validates the complete pinned snapshot, then
// restores exactly the selected source IDs in their original capture order.
// A duplicate, absent ID, ambiguous point or tenant mismatch never starts a write.
func (c *Client) RestoreRepositorySelection(ctx context.Context, dir, keyFile, ref string, ids []string, destination, journal string, progress func(RestoreProgress)) (RestoreResult, error) {
	id, e := repo.ParseID(ref)
	if e != nil || id.String() != ref {
		return RestoreResult{}, errors.New("select a full reviewed snapshot ID")
	}
	sample, e := LoadRepositorySample(ctx, dir, keyFile, ref)
	if e != nil {
		return RestoreResult{}, e
	}
	b, payloads, e := selectRepositoryItems(sample, ids)
	if e != nil {
		return RestoreResult{}, e
	}
	return c.restoreBundleProgress(ctx, b, payloads, destination, journal, ref, progress)
}
func selectRepositoryItems(sample *RepositorySample, ids []string) (*Bundle, [][]byte, error) {
	if len(ids) == 0 || len(ids) > MaxSample {
		return nil, nil, errors.New("select 1 to 20 captured messages")
	}
	wanted := map[string]bool{}
	for _, id := range ids {
		if id == "" || wanted[id] {
			return nil, nil, errors.New("invalid or duplicate selected message")
		}
		wanted[id] = true
	}
	b := *sample.Manifest
	b.Items = nil
	var payloads [][]byte
	for i, it := range sample.Manifest.Items {
		if wanted[it.ID] {
			b.Items = append(b.Items, it)
			payloads = append(payloads, sample.payloads[i])
			delete(wanted, it.ID)
		}
	}
	if len(wanted) != 0 {
		return nil, nil, errors.New("a selected message is not present at this restore point")
	}
	return &b, payloads, nil
}
