package forge

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type clientError struct {
	kind   ErrorKind
	answer string
}

func (e *clientError) Error() string             { return "client: " + e.answer }
func (e *clientError) ForgeErrorKind() ErrorKind { return e.kind }
func (e *clientError) ForgeAnswer() string       { return e.answer }

func TestClassify(t *testing.T) {
	for name, tc := range map[string]struct {
		err                                       error
		want                                      ErrorKind
		notFound, rateLimit, transient, permanent bool
	}{
		"nil":                   {err: nil, want: ""},
		"not found":             {err: &clientError{kind: ErrorNotFound}, want: ErrorNotFound, notFound: true, permanent: true},
		"refused":               {err: &clientError{kind: ErrorRefused}, want: ErrorRefused, permanent: true},
		"rate limit":            {err: &clientError{kind: ErrorRateLimit}, want: ErrorRateLimit, rateLimit: true, transient: true},
		"transient":             {err: &clientError{kind: ErrorTransient}, want: ErrorTransient, transient: true},
		"failed":                {err: &clientError{kind: ErrorFailed}, want: ErrorFailed},
		"wrapped":               {err: fmt.Errorf("job t_1: %w", &clientError{kind: ErrorNotFound}), want: ErrorNotFound, notFound: true, permanent: true},
		"joined":                {err: errors.Join(errors.New("other"), &clientError{kind: ErrorRefused}), want: ErrorRefused, permanent: true},
		"deadline":              {err: context.DeadlineExceeded, want: ErrorTransient, transient: true},
		"cancelled classified":  {err: fmt.Errorf("%w: %w", context.Canceled, &clientError{kind: ErrorRefused}), want: ErrorTransient, transient: true},
		"plain rate limit text": {err: errors.New("API rate limit exceeded (HTTP 429)"), want: ErrorRateLimit, rateLimit: true, transient: true},
		"plain network failure": {err: errors.New("dial tcp: connection refused"), want: ErrorTransient, transient: true},
		// Only a forge client reads HTTP statuses; plain text that names
		// one is not trusted to classify.
		"plain not found text":    {err: errors.New("Not Found (HTTP 404)"), want: ErrorFailed},
		"plain server error text": {err: errors.New("Bad Gateway (HTTP 503)"), want: ErrorFailed},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Classify(tc.err); got != tc.want {
				t.Fatalf("Classify = %q, want %q", got, tc.want)
			}
			if got := IsNotFound(tc.err); got != tc.notFound {
				t.Errorf("IsNotFound = %v", got)
			}
			if got := IsRateLimit(tc.err); got != tc.rateLimit {
				t.Errorf("IsRateLimit = %v", got)
			}
			if got := IsTransient(tc.err); got != tc.transient {
				t.Errorf("IsTransient = %v", got)
			}
			if got := IsPermanent(tc.err); got != tc.permanent {
				t.Errorf("IsPermanent = %v", got)
			}
		})
	}
}

func TestAnswer(t *testing.T) {
	if got := Answer(fmt.Errorf("merge: %w", &clientError{kind: ErrorRefused, answer: "Required review is missing"})); got != "Required review is missing" {
		t.Fatalf("Answer = %q", got)
	}
	if got := Answer(&clientError{kind: ErrorRefused}); got != "client: " {
		t.Fatalf("Answer without the forge's words = %q, want the error's text", got)
	}
	if got := Answer(errors.New("plain")); got != "plain" {
		t.Fatalf("Answer of a plain error = %q", got)
	}
}
