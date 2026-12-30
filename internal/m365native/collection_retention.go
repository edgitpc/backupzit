package m365native

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/max-zit/backupzit/internal/repo"
)

// Resource retention is elapsed-time retention: EVERY point within Days*24h is
// retained. It is not a daily-bucket policy. The newest point of every resource
// is also protected indefinitely, including resources gone from Microsoft.
type CollectionRetention struct {
	Days       int      `json:"days"`
	Apply      bool     `json:"applied"`
	Candidates []string `json:"candidates"`
	Removed    []string `json:"removed"`
}

func RetainCollections(ctx context.Context, dir, key, job string, days int, apply bool) (CollectionRetention, error) {
	out := CollectionRetention{Days: days, Apply: apply, Candidates: []string{}, Removed: []string{}}
	if job == "" || days < 1 || days > 36500 {
		return out, errors.New("job and retention days (1..36500) required")
	}
	r, e := openNativeRepository(ctx, dir, key)
	if e != nil {
		return out, e
	}
	defer r.Close()
	lock, e := r.Lock(ctx, apply, 0)
	if e != nil {
		return out, e
	}
	defer lock.Unlock()
	sns, e := r.ListSnapshots(ctx)
	if e != nil {
		return out, e
	}
	groups := map[string][]*repo.Snapshot{}
	// Read every catalog before deleting anything. Damage or a wrong job marker
	// cannot turn into a smaller apparent history and over-aggressive retention.
	for _, sn := range sns {
		if !slices.Contains(sn.Tags, collectionTag) {
			continue
		}
		p, e := loadCollection(ctx, r, sn.ID.String())
		if e != nil {
			return out, e
		}
		if p.Job == job {
			groups[p.Resource.Key] = append(groups[p.Resource.Key], sn)
		}
	}
	cutoff := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)
	for _, list := range groups {
		var newest *repo.Snapshot
		for _, sn := range list {
			if newest == nil || sn.Time.After(newest.Time) {
				newest = sn
			}
		}
		for _, sn := range list {
			if sn.ID != newest.ID && sn.Time.Before(cutoff) {
				out.Candidates = append(out.Candidates, sn.ID.String())
			}
		}
	}
	slices.Sort(out.Candidates)
	if apply {
		for _, id := range out.Candidates {
			parsed, _ := repo.ParseID(id)
			if e = r.RemoveSnapshot(ctx, parsed); e != nil {
				return out, e
			}
			out.Removed = append(out.Removed, id)
		}
	}
	return out, nil
}
