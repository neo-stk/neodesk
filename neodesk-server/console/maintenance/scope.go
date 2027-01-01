package maintenance

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// UnknownError names the parts of a scope that are no device, group,
// organization, tag or site.
type UnknownError struct {
	Names []string
}

func (e *UnknownError) Error() string {
	return "Unknown devices or groups: " + strings.Join(e.Names, ", ")
}

// Resolver turns a scope into device ids. The fleet tasks' targets (device
// ids, group names, org:, group:, tag:) go to Fleet, which is the API
// server's resolution of a task's targets; site:<id> goes to Site.
type Resolver struct {
	// Fleet names the devices of a target text, or fails with an
	// *UnknownError for names it doesn't know.
	Fleet func(ctx context.Context, text string) ([]string, error)
	// Site names the devices at a site; known is false for no such site.
	Site func(ctx context.Context, siteID string) (devices []string, known bool, err error)
}

// Resolve names the devices of a scope, each once, in the order the
// scope names them. "all" is no scope it resolves.
func (r Resolver) Resolve(ctx context.Context, scope string) ([]string, error) {
	var fleet, unknown []string
	var out []string
	seen := map[string]bool{}
	add := func(ids []string) {
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	for _, token := range db.SplitFleetTargets(scope) {
		kind, value, ok := strings.Cut(token, ":")
		switch {
		case ok && strings.EqualFold(kind, "site") && strings.TrimSpace(value) != "":
			if r.Site == nil {
				unknown = append(unknown, token)
				continue
			}
			ids, known, err := r.Site(ctx, strings.TrimSpace(value))
			if err != nil {
				return nil, err
			}
			if !known {
				unknown = append(unknown, token)
				continue
			}
			add(ids)
		case strings.EqualFold(token, ScopeAll):
			return nil, fmt.Errorf("%q can't be mixed with other devices", ScopeAll)
		default:
			fleet = append(fleet, token)
		}
	}
	if len(fleet) > 0 {
		if r.Fleet == nil {
			return nil, errors.New("no fleet target resolver")
		}
		ids, err := r.Fleet(ctx, strings.Join(fleet, "\n"))
		var unk *UnknownError
		if errors.As(err, &unk) {
			unknown = append(unknown, unk.Names...)
		} else if err != nil {
			return nil, err
		}
		add(ids)
	}
	if len(unknown) > 0 {
		return nil, &UnknownError{Names: unknown}
	}
	return out, nil
}

// NormalizeScope is the scope as it is stored: its parts one per line,
// "all" alone. It is "" for a scope without parts.
func NormalizeScope(text string) string {
	parts := db.SplitFleetTargets(text)
	if len(parts) == 1 && strings.EqualFold(parts[0], ScopeAll) {
		return ScopeAll
	}
	return strings.Join(parts, "\n")
}
