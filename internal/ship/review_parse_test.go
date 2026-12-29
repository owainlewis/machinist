package ship

import (
	"strings"
	"testing"
)

func TestParseSavedReviewValidation(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"accepted", `{"verdict":"accepted"}`, true},
		{"revision", `{"verdict":"revision_needed"}`, true},
		{"decision", `{"verdict":"human_decision_needed"}`, true},
		{"unknown", `{"verdict":"unknown"}`, false},
		{"missing", `{}`, false},
		{"invalid", `not json`, false},
		{"too large", `{"verdict":"revision_needed","summary":"` + strings.Repeat("x", maxReviewFileBytes) + `"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseReview([]byte(tc.body))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, err=%v", tc.valid, err)
			}
		})
	}
}
