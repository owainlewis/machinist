package forgetest

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/forge"
)

// Contract checks what every forge must do with a pull request, from
// opening it to merging it. The forge must hold repository with no pull
// request from branch, and must open one from any branch name.
func Contract(t *testing.T, repositories forge.Forge, repository, branch string) {
	t.Helper()
	ctx := t.Context()
	if found, err := repositories.FindPR(ctx, repository, branch); err != nil || found != nil {
		t.Fatalf("FindPR before opening = %+v, %v; want none", found, err)
	}
	number, err := repositories.OpenPR(ctx, repository, forge.NewPR{Head: branch, Title: "Add caching", Body: "Why."})
	if err != nil || number <= 0 {
		t.Fatalf("OpenPR = %d, %v", number, err)
	}
	found, err := repositories.FindPR(ctx, repository, branch)
	if err != nil || found == nil || found.Number != number || found.State != forge.PROpen {
		t.Fatalf("FindPR = %+v, %v; want open #%d", found, err, number)
	}
	pr, err := repositories.PullRequest(ctx, repository, number)
	if err != nil || pr.Number != number || pr.State != forge.PROpen || pr.Head == "" || !strings.HasSuffix(pr.URL, "/"+strconv.Itoa(number)) {
		t.Fatalf("PullRequest = %+v, %v", pr, err)
	}
	if err := repositories.EditPR(ctx, repository, number, "Add caching, again", "Better."); err != nil {
		t.Fatalf("EditPR: %v", err)
	}

	for _, body := range []string{"first", "second"} {
		if err := repositories.PostComment(ctx, repository, number, body); err != nil {
			t.Fatalf("PostComment: %v", err)
		}
	}
	comments, err := repositories.Comments(ctx, repository, number)
	if err != nil || len(comments) != 2 || comments[0] != (forge.Comment{Body: "first"}) || comments[1] != (forge.Comment{Body: "second"}) {
		t.Fatalf("Comments = %+v, %v", comments, err)
	}

	gate := forge.Label{Name: "merge-gate:auto-merge", Color: "0e8a16", Description: "Approved"}
	other := forge.Label{Name: "bug", Color: "d73a4a"}
	for _, label := range []forge.Label{gate, gate, other} {
		if err := repositories.AddLabel(ctx, repository, number, label); err != nil {
			t.Fatalf("AddLabel(%s): %v", label.Name, err)
		}
	}
	// Labels come in no set order: Gitea sorts them by name.
	if labels, err := repositories.Labels(ctx, repository, number); err != nil || !slices.Equal(sorted(labels), []string{other.Name, gate.Name}) {
		t.Fatalf("Labels = %q, %v", labels, err)
	}
	for range 2 {
		if err := repositories.RemoveLabel(ctx, repository, number, gate.Name); err != nil {
			t.Fatalf("RemoveLabel: %v", err)
		}
	}
	if labels, err := repositories.Labels(ctx, repository, number); err != nil || !slices.Equal(labels, []string{other.Name}) {
		t.Fatalf("Labels after removing = %q, %v", labels, err)
	}

	if _, err := repositories.Merge(ctx, repository, number, "0000000000000000000000000000000000000000"); err == nil || !forge.IsPermanent(err) {
		t.Fatalf("Merge with a stale head = %v; want a refusal", err)
	}
	if found, err := repositories.FindPR(ctx, repository, branch); err != nil || found == nil || found.State != forge.PROpen {
		t.Fatalf("FindPR after a refused merge = %+v, %v", found, err)
	}
	if _, err := repositories.Merge(ctx, repository, number, pr.Head); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if found, err = repositories.FindPR(ctx, repository, branch); err != nil || found == nil || found.Number != number || found.State != forge.PRMerged {
		t.Fatalf("FindPR after merging = %+v, %v", found, err)
	}
	if pr, err = repositories.PullRequest(ctx, repository, number); err != nil || pr.State != forge.PRMerged {
		t.Fatalf("PullRequest after merging = %+v, %v", pr, err)
	}
}

func sorted(names []string) []string {
	names = slices.Clone(names)
	slices.Sort(names)
	return names
}
