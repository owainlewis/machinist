package ghclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// QueueItem contains only the facts needed to decide whether to investigate.
// Issue bodies and comments are never included in a scan.
type QueueItem struct {
	Kind      string    `json:"kind"`
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	UpdatedAt time.Time `json:"updatedAt"`
	Head      string    `json:"headRefOid,omitempty"`
	Draft     bool      `json:"isDraft,omitempty"`
	Checks    string    `json:"checks,omitempty"`
}

const queueQuery = `query($owner:String!, $name:String!, $after:String) {
 repository(owner:$owner,name:$name) {
 queue: %s(first:50,states:OPEN,after:$after,orderBy:{field:CREATED_AT,direction:ASC}) {
 totalCount pageInfo {hasNextPage endCursor}
 nodes {number title updatedAt %s}
 }
 }
}`

type queuePage struct {
	Count *int `json:"totalCount"`
	Info  struct {
		More   *bool  `json:"hasNextPage"`
		Cursor string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []struct {
		QueueItem
		IsDraft *bool `json:"isDraft"`
		Commits struct {
			Nodes []struct {
				Commit struct {
					OID    string `json:"oid"`
					Rollup *struct {
						State string `json:"state"`
					} `json:"statusCheckRollup"`
				} `json:"commit"`
			} `json:"nodes"`
		} `json:"commits"`
	} `json:"nodes"`
}

var ErrIncompleteQueue = errors.New("incomplete or changing GitHub queue")

// OpenQueue reads both complete connections. A missing or drifting page
// invalidates the entire observation. The last good snapshot stays authoritative.
func (c *Client) OpenQueue(ctx context.Context, repo string) ([]QueueItem, error) {
	if err := validRepository(repo); err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(repo, "/")
	var all []QueueItem
	seen := map[int]bool{}
	for _, kind := range []string{"pullRequests", "issues"} {
		fields := ""
		if kind == "pullRequests" {
			fields = "headRefOid isDraft commits(last:1){nodes{commit{oid statusCheckRollup{state}}}}"
		}
		query := fmt.Sprintf(queueQuery, kind, fields)
		cursor := ""
		total, start := -1, len(all)
		cursors := map[string]bool{}
		for {
			args := []string{"api", "graphql", "-f", "query=" + query, "-f", "owner=" + owner, "-f", "name=" + name}
			if cursor != "" {
				args = append(args, "-f", "after="+cursor)
			}
			b, err := c.run(ctx, repo, "observe open "+kind, nil, args...)
			if err != nil {
				return nil, err
			}
			var response struct {
				Data struct {
					Repository struct {
						Queue queuePage `json:"queue"`
					} `json:"repository"`
				} `json:"data"`
				Errors []struct {
					Type string `json:"type"`
				} `json:"errors"`
			}
			if err := decode("observe queue", b, &response); err != nil {
				return nil, err
			}
			page := response.Data.Repository.Queue
			if len(response.Errors) > 0 || page.Count == nil || page.Info.More == nil || page.Nodes == nil {
				return nil, ErrIncompleteQueue
			}
			if total < 0 {
				total = *page.Count
			}
			if total != *page.Count || total > 50000 {
				return nil, ErrIncompleteQueue
			}
			for _, node := range page.Nodes {
				item := node.QueueItem
				if item.Number <= 0 || seen[item.Number] || item.UpdatedAt.IsZero() || item.Title == "" {
					return nil, ErrIncompleteQueue
				}
				seen[item.Number] = true
				item.Kind = "issue"
				if kind == "pullRequests" {
					item.Kind = "pr"
					if node.IsDraft == nil || item.Head == "" || len(node.Commits.Nodes) != 1 || node.Commits.Nodes[0].Commit.OID != item.Head {
						return nil, ErrIncompleteQueue
					}
					item.Draft = *node.IsDraft
					if rollup := node.Commits.Nodes[0].Commit.Rollup; rollup != nil {
						item.Checks = rollup.State
					}
				}
				all = append(all, item)
			}
			if !*page.Info.More {
				if len(all)-start != total {
					return nil, ErrIncompleteQueue
				}
				break
			}
			cursor = page.Info.Cursor
			if cursor == "" || cursors[cursor] || len(page.Nodes) == 0 || len(all)-start >= total {
				return nil, ErrIncompleteQueue
			}
			cursors[cursor] = true
		}
	}
	return all, nil
}
