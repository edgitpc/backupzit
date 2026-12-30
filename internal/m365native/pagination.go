package m365native

import (
	"errors"
	"net/url"
	"strings"
)

// Native Graph endpoints may return both slash keys and OData quoted keys,
// with different (equivalent) percent escaping. Compare decoded resource IDs,
// not URL text, while leaving the actual continuation path/query untouched.
// API labels are case-insensitive; mailbox and folder IDs stay case-sensitive.
type collectionID struct{ mailbox, folder, kind string }

func nativeCollection(path string) (collectionID, error) {
	bad := errors.New("unsupported native mailbox collection path")
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) < 4 {
		return collectionID{}, bad
	}
	for i := range parts {
		p, e := url.PathUnescape(parts[i])
		if e != nil || strings.ContainsAny(p, "\r\n\x00\\") {
			return collectionID{}, bad
		}
		parts[i] = p
	}
	if !strings.EqualFold(parts[0], "admin") || !strings.EqualFold(parts[1], "exchange") {
		return collectionID{}, bad
	}
	mailbox, i, ok := nativeKey(parts, 2, "mailboxes")
	if !ok {
		return collectionID{}, bad
	}
	if i == len(parts)-1 && strings.EqualFold(parts[i], "folders") {
		return collectionID{mailbox: mailbox, kind: "folders"}, nil
	}
	folder, i, ok := nativeKey(parts, i, "folders")
	if !ok || i != len(parts)-1 || !strings.EqualFold(parts[i], "items") {
		return collectionID{}, bad
	}
	return collectionID{mailbox: mailbox, folder: folder, kind: "items"}, nil
}

// parts were split BEFORE unescaping, so an encoded slash in a folder ID
// remains part of that ID. Quoted OData keys escape an apostrophe by doubling it.
func nativeKey(parts []string, i int, name string) (string, int, bool) {
	if i >= len(parts) {
		return "", i, false
	}
	key, next := "", i+1
	if strings.EqualFold(parts[i], name) {
		if next >= len(parts) {
			return "", i, false
		}
		key = parts[next]
		next++
	} else if label, literal, ok := strings.Cut(parts[i], "('"); ok && strings.EqualFold(label, name) && strings.HasSuffix(literal, "')") {
		literal = strings.TrimSuffix(literal, "')")
		key = strings.ReplaceAll(literal, "''", "'")
		if strings.ReplaceAll(key, "'", "''") != literal {
			return "", i, false
		}
	} else {
		return "", i, false
	}
	return key, next, key != "" && key != "." && key != ".."
}

func effectivePort(u *url.URL) string {
	if u.Port() != "" {
		return u.Port()
	}
	if u.Scheme == "https" {
		return "443"
	}
	if u.Scheme == "http" {
		return "80"
	}
	return ""
}

// nextCollectionPath validates the origin, API version and EXACT mailbox and
// folder collection. It never follows a redirect or copies a bearer credential
// to the host in an unchecked nextLink. The caller still sends via c.graph.
func nextCollectionPath(graph, current, next string, want collectionID) (string, error) {
	refuse := func(reason string) (string, error) { return "", errors.New("refused Microsoft pagination: " + reason) }
	base, e := url.Parse(graph)
	if e != nil {
		return refuse("invalid configured Graph endpoint")
	}
	from, e := url.Parse(graph + current)
	if e != nil {
		return refuse("invalid current collection")
	}
	ref, e := url.Parse(next)
	if e != nil {
		return refuse("invalid continuation URL")
	}
	u := from.ResolveReference(ref)
	if u.User != nil || u.Fragment != "" || u.Scheme != base.Scheme || !strings.EqualFold(u.Hostname(), base.Hostname()) || effectivePort(u) != effectivePort(base) {
		return refuse("different origin or URL authority")
	}
	if !strings.HasPrefix(u.EscapedPath(), base.EscapedPath()+"/") {
		return refuse("different API root")
	}
	path := strings.TrimPrefix(u.EscapedPath(), base.EscapedPath())
	actual, e := nativeCollection(path)
	if e != nil {
		return refuse("unsupported mailbox collection URL form (structure=" + collectionShape(path) + ")")
	}
	if actual != want {
		return refuse("different mailbox, folder or collection")
	}
	if u.RawQuery != "" {
		path += "?" + u.RawQuery
	}
	return path, nil
}

// collectionShape reports only known API labels and punctuation, never resource
// IDs, opaque query values or arbitrary path content. A rejected nextLink stays
// rejected: diagnostics must not weaken the request gate.
func collectionShape(path string) string {
	known := func(name string) bool {
		switch strings.ToLower(name) {
		case "admin", "exchange", "mailboxes", "folders", "items", "v1.0", "beta":
			return true
		}
		return false
	}
	var out []string
	for i, raw := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if i >= 20 {
			out = append(out, "<more>")
			break
		}
		part, err := url.PathUnescape(raw)
		if err != nil {
			out = append(out, "<invalid-encoding>")
			continue
		}
		if part == "" {
			out = append(out, "<empty>")
			continue
		}
		if known(part) {
			out = append(out, part)
			continue
		}
		name, key, keyed := strings.Cut(part, "(")
		if !keyed || !known(name) {
			out = append(out, "<key>")
			continue
		}
		if !strings.HasSuffix(key, ")") {
			out = append(out, name+"(<unrecognized>)")
			continue
		}
		key = strings.TrimSuffix(key, ")")
		shape := "<key>"
		switch {
		case key == "":
			shape = ""
		case strings.HasPrefix(key, "'") && strings.HasSuffix(key, "'"):
			shape = "'<key>'"
		case strings.HasPrefix(key, "\"") && strings.HasSuffix(key, "\""):
			shape = "\"<key>\""
		}
		out = append(out, name+"("+shape+")")
	}
	return "/" + strings.Join(out, "/")
}
