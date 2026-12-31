package m365native

import (
	"context"
	"errors"
	"slices"
	"strings"
)

type DiscoveryIssue struct {
	Scope      string `json:"scope"`
	Service    string `json:"service"`
	Error      string `json:"error"`
	HTTPStatus int    `json:"httpStatus,omitempty"`
	Code       string `json:"code,omitempty"`
}
type DiscoveryEmpty struct {
	Scope   string `json:"scope"`
	Service string `json:"service"`
}
type DiscoveryReport struct {
	ReadOnly         bool             `json:"readOnly"`
	RepositoryWrites int              `json:"repositoryWrites"`
	Checked          int              `json:"checked"`
	Resources        int              `json:"resources"`
	Issues           []DiscoveryIssue `json:"issues"`
	Empty            []DiscoveryEmpty `json:"empty"`
	ExcludedOneDrive []string         `json:"excludedOneDrive"`
}

// InspectResources diagnoses every selected discovery scope. It neither opens a
// repository nor captures content, provisions drives, changes access or treats
// a 404 (which may conceal a permissions problem) as a successful backup.
func (c *Client) InspectResources(ctx context.Context, j CollectionJob) (DiscoveryReport, error) {
	report := DiscoveryReport{ReadOnly: true, Issues: []DiscoveryIssue{}, Empty: []DiscoveryEmpty{}, ExcludedOneDrive: []string{}}
	if e := j.Validate(); e != nil {
		return report, e
	}
	check := func(scope, service string, part CollectionJob) {
		report.Checked++
		resources, e := c.DiscoverResources(ctx, part)
		if e != nil {
			issue := DiscoveryIssue{Scope: scope, Service: service, Error: e.Error()}
			var api *APIError
			if errors.As(e, &api) {
				issue.HTTPStatus = api.Status
				issue.Code = api.Code
			}
			report.Issues = append(report.Issues, issue)
			return
		}
		report.Resources += len(resources)
		if len(resources) == 0 {
			report.Empty = append(report.Empty, DiscoveryEmpty{Scope: scope, Service: service})
		}
	}
	mailboxServices := []string{}
	for _, service := range j.Services {
		if service == "Mail" || service == "Calendar" || service == "Contacts" {
			mailboxServices = append(mailboxServices, service)
		}
	}
	for _, user := range j.Users {
		if e := ctx.Err(); e != nil {
			return report, e
		}
		if len(mailboxServices) > 0 {
			check(user, "Mailbox", CollectionJob{Version: 1, Name: j.Name, Users: []string{user}, Services: mailboxServices, ReconcileHours: j.ReconcileHours})
		}
		if slices.Contains(j.Services, "OneDrive") {
			if slices.ContainsFunc(j.NoOneDrive, func(s string) bool { return strings.EqualFold(s, user) }) {
				report.ExcludedOneDrive = append(report.ExcludedOneDrive, user)
			} else {
				check(user, "OneDrive", CollectionJob{Version: 1, Name: j.Name, Users: []string{user}, Services: []string{"OneDrive"}, ReconcileHours: j.ReconcileHours})
			}
		}
	}
	if slices.Contains(j.Services, "SharePoint") {
		for _, site := range j.SiteURLs {
			if e := ctx.Err(); e != nil {
				return report, e
			}
			check(site, "SharePoint", CollectionJob{Version: 1, Name: j.Name, SiteURLs: []string{site}, Services: []string{"SharePoint"}, ReconcileHours: j.ReconcileHours})
		}
		for _, site := range j.SiteIDs {
			if e := ctx.Err(); e != nil {
				return report, e
			}
			check(site, "SharePoint", CollectionJob{Version: 1, Name: j.Name, SiteIDs: []string{site}, Services: []string{"SharePoint"}, ReconcileHours: j.ReconcileHours})
		}
	}
	return report, ctx.Err()
}
