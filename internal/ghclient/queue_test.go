package ghclient

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenQueue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gh")
	script := `#!/bin/sh
set -eu
test "$1" = api
test "$2" = graphql
case "$4" in
 *mutation*) exit 10 ;;
 *pullRequests*) echo "$FIRST" ;;
 *issues*)
 case "$*" in
  *after=cursor*) echo "$SECOND" ;;
  *) echo '{"data":{"repository":{"queue":{"totalCount":2,"pageInfo":{"hasNextPage":true,"endCursor":"cursor"},"nodes":[{"number":5,"title":"A","updatedAt":"2026-01-01T01:00:00Z"}]}}}}' ;;
 esac ;;
 *) exit 11 ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	c := &Client{executable: path, timeout: 5 * time.Second}
	t.Setenv("SECOND", `{"data":{"repository":{"queue":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"number":6,"title":"B","updatedAt":"2026-01-01T01:00:00Z"}]}}}}`)
	const first = `{"data":{"repository":{"queue":{"totalCount":1,"pageInfo":{"hasNextPage":false},"nodes":[{"number":4,"title":"Test PR","updatedAt":"2026-01-01T01:00:00Z","headRefOid":"abc","commits":{"nodes":[{"commit":{"oid":"abc","statusCheckRollup":{"state":"SUCCESS"}}}]}}]}}}}`
	for _, flag := range []string{"", `"isDraft":null,`, `"isDraft":true,`, `"isDraft":false,`} {
		t.Setenv("FIRST", strings.Replace(strings.Replace(first, "SUCCESS", "FAILURE", 1), `"headRefOid"`, flag+`"headRefOid"`, 1))
		items, err := c.OpenQueue(t.Context(), "owner/repo")
		if flag == "" || strings.Contains(flag, "null") {
			if !errors.Is(err, ErrIncompleteQueue) || items != nil {
				t.Fatalf("incomplete draft: %v, %v", items, err)
			}
		} else if err != nil || len(items) != 3 || items[0].Draft != strings.Contains(flag, "true") {
			t.Fatalf("draft flag: %v, %v", items, err)
		}
	}
	t.Setenv("FIRST", strings.Replace(first, `"headRefOid"`, `"isDraft":false,"headRefOid"`, 1))
	items, err := c.OpenQueue(t.Context(), "owner/repo")
	if err != nil || len(items) != 3 || items[0].Checks != "SUCCESS" || items[2].Kind != "issue" {
		t.Fatalf("items: %+v, %v", items, err)
	}
	for _, partial := range []string{`{}`, `{"errors":[{}]}`, `{"data":{"repository":{"queue":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`, `{"data":{"repository":{"queue":{"totalCount":2,"pageInfo":{"hasNextPage":false},"nodes":[{"number":5,"title":"A","updatedAt":"2026-01-01T01:00:00Z"}]}}}}`} {
		t.Setenv("SECOND", partial)
		if items, err := c.OpenQueue(t.Context(), "owner/repo"); err == nil || len(items) != 0 {
			t.Fatalf("partial read published: %+v, %v", items, err)
		}
	}
}
