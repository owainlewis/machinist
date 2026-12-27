package controlplane

import (
	"net/http/httptest"
	"testing"

	"github.com/owainlewis/machinist/internal/tickets"
)

func TestReviewFeedbackPrincipal(t *testing.T) {
	for _, tc := range []struct {
		name  string
		p     Principal
		allow bool
	}{
		{"viewer", Principal{Kind: "user", Role: tickets.UserRoleViewer}, false},
		{"member", Principal{Kind: "user", Role: tickets.UserRoleMember}, true},
		{"admin", Principal{Kind: "user", Role: tickets.UserRoleAdmin}, true},
		{"unknown user role", Principal{Kind: "user"}, false},
		{"read token", Principal{Kind: "token", TokenRole: tickets.RoleOperator, TokenScope: tickets.ScopeRead}, false},
		{"run token", Principal{Kind: "token", TokenRole: tickets.RoleOperator, TokenScope: tickets.ScopeRun}, true},
		{"full token", Principal{Kind: "token", TokenRole: tickets.RoleOperator, TokenScope: tickets.ScopeAll}, true},
		{"runner", Principal{Kind: "token", TokenRole: tickets.RoleRunner}, false},
		{"unknown identity", Principal{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/api/v1/tickets/example", nil)
			if got := canReadReviewFeedback(r.WithContext(withPrincipal(r.Context(), tc.p))); got != tc.allow {
				t.Fatalf("allow=%v want=%v", got, tc.allow)
			}
		})
	}
}
