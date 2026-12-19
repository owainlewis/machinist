package ship

import (
	"errors"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/forge"
	"github.com/owainlewis/machinist/internal/forge/forgetest"
)

func TestOpenPROpensThenUpdates(t *testing.T) {
	fake := forgetest.New()
	options := OpenOptions{Forge: fake, Repository: "o/r", Branch: "machinist/t_1", Base: "release", Title: " Add caching ", Body: "Why."}
	pr, err := OpenPR(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 1 || pr.URL != "https://github.com/o/r/pull/1" || len(fake.PRs) != 1 {
		t.Fatalf("pr = %+v, prs = %d", pr, len(fake.PRs))
	}
	if opened := fake.PRs[0]; opened.Head != "machinist/t_1" || opened.Base != "release" || opened.Title != "Add caching" || opened.Body != "Why." {
		t.Fatalf("opened = %+v", opened)
	}

	options.Title, options.Body = "Add caching, again", "Better."
	if pr, err = OpenPR(t.Context(), options); err != nil || pr.Number != 1 {
		t.Fatalf("pr = %+v, err = %v", pr, err)
	}
	if len(fake.PRs) != 1 || fake.PRs[0].Title != "Add caching, again" || fake.PRs[0].Body != "Better." {
		t.Fatalf("prs = %+v", fake.PRs)
	}
}

func TestOpenPROpensANewOneWhenTheLastWasClosed(t *testing.T) {
	fake := forgetest.New()
	fake.AddPR(forgetest.PR{Number: 3, Head: "machinist/t_1", State: forge.PRClosed})
	pr, err := OpenPR(t.Context(), OpenOptions{Forge: fake, Repository: "o/r", Branch: "machinist/t_1", Title: "Again"})
	if err != nil || pr.Number == 3 || len(fake.PRs) != 2 {
		t.Fatalf("pr = %+v, err = %v, prs = %d", pr, err, len(fake.PRs))
	}
}

func TestOpenPRRefusesBadInput(t *testing.T) {
	for name, options := range map[string]OpenOptions{
		"no title":        {Branch: "b"},
		"blank title":     {Branch: "b", Title: "  "},
		"two-line title":  {Branch: "b", Title: "one\ntwo"},
		"very long title": {Branch: "b", Title: strings.Repeat("x", 256)},
		"no branch":       {Title: "t"},
	} {
		options.Forge, options.Repository = forgetest.New(), "o/r"
		if _, err := OpenPR(t.Context(), options); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestOpenPRSaysWhatTheForgeRefused(t *testing.T) {
	fake := forgetest.New()
	fake.Fail["OpenPR"] = errors.New("A pull request already exists for o:machinist/t_1")
	if _, err := OpenPR(t.Context(), OpenOptions{Forge: fake, Repository: "o/r", Branch: "machinist/t_1", Title: "T"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v", err)
	}
}

func TestLabelPRLabelsTheOpenPullRequest(t *testing.T) {
	fake := forgetest.New()
	pr := fake.AddPR(forgetest.PR{Head: "machinist/t_1"})
	label := forge.Label{Name: "RSI", Color: "0E8A16", Description: "Recursive self-improvement"}
	if err := LabelPR(t.Context(), fake, "o/r", "machinist/t_1", label); err != nil {
		t.Fatal(err)
	}
	if len(pr.Labels) != 1 || pr.Labels[0] != "RSI" || fake.RepoLabel["RSI"] != label {
		t.Fatalf("labels = %q, repository labels = %+v", pr.Labels, fake.RepoLabel)
	}
	if err := LabelPR(t.Context(), fake, "o/r", "machinist/none", label); err != nil || len(fake.Calls) != 3 {
		t.Fatalf("err = %v, calls = %q", err, fake.Calls)
	}
	for _, bad := range []forge.Label{{Color: "ffffff"}, {Name: "-h", Color: "ffffff"}, {Name: "a,b", Color: "ffffff"}, {Name: "x", Color: "#fff"}, {Name: "x", Color: "zzzzzz"}} {
		if err := LabelPR(t.Context(), fake, "o/r", "machinist/t_1", bad); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
}
