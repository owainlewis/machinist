package forge

import (
	"context"
	"errors"
	"strings"
)

// ErrorKind says what a failed forge call means for whoever retries it.
type ErrorKind string

const (
	// ErrorNotFound is a repository, issue or pull request that does not
	// exist, or that the login cannot see. Retrying will not help.
	ErrorNotFound ErrorKind = "not_found"
	// ErrorRefused is any other request the forge refused, such as a
	// validation failure or a locked issue. Retrying will not help.
	ErrorRefused ErrorKind = "refused"
	// ErrorRateLimit is a rate limit. Retry later, and send nothing else to
	// the forge meanwhile.
	ErrorRateLimit ErrorKind = "rate_limit"
	// ErrorTransient is a failure that may pass: a timeout, a server error,
	// a network failure or a token that could not be had just now.
	ErrorTransient ErrorKind = "transient"
	// ErrorFailed is any other failure.
	ErrorFailed ErrorKind = "failed"
)

// Classified is a forge client's error that knows its kind.
type Classified interface {
	error
	ForgeErrorKind() ErrorKind
}

// Classify returns err's kind. Context cancellation and deadlines are
// transient. An error no forge client classified is ErrorFailed, unless
// its text plainly reports a rate limit or a network failure.
func Classify(err error) ErrorKind {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return ErrorTransient
	}
	var classified Classified
	if errors.As(err, &classified) {
		return classified.ForgeErrorKind()
	}
	message := strings.ToLower(err.Error())
	switch {
	case HasRateLimitMessage(message):
		return ErrorRateLimit
	case HasTransportFailureMessage(message):
		return ErrorTransient
	}
	return ErrorFailed
}

// IsNotFound reports whether the forge said the thing does not exist.
func IsNotFound(err error) bool { return Classify(err) == ErrorNotFound }

// IsRateLimit reports whether err is a forge rate limit.
func IsRateLimit(err error) bool { return Classify(err) == ErrorRateLimit }

// IsTransient reports whether err may pass on retry rather than being the
// forge's refusal.
func IsTransient(err error) bool {
	kind := Classify(err)
	return kind == ErrorTransient || kind == ErrorRateLimit
}

// IsPermanent reports whether the forge refused the request in a way that
// retrying will not change.
func IsPermanent(err error) bool {
	kind := Classify(err)
	return kind == ErrorNotFound || kind == ErrorRefused
}

// HasRateLimitMessage reports whether lowercase text reports a rate limit.
func HasRateLimitMessage(message string) bool {
	return strings.Contains(message, "rate limit") ||
		strings.Contains(message, "secondary rate") ||
		strings.Contains(message, "abuse detection") ||
		strings.Contains(message, "too many requests") ||
		strings.Contains(message, "http 429")
}

// HasTransportFailureMessage reports whether lowercase text reports a
// network failure.
func HasTransportFailureMessage(message string) bool {
	for _, needle := range []string{
		"connection reset",
		"connection refused",
		"i/o timeout",
		"tls handshake timeout",
		"no such host",
		"network is unreachable",
		"unexpected eof",
		"server closed idle connection",
		"temporary failure in name resolution",
	} {
		if strings.Contains(message, needle) {
			return true
		}
	}
	return false
}

// Answerer is a forge client's error that carries the forge's own words.
type Answerer interface {
	error
	ForgeAnswer() string
}

// Answer is what the forge said about a failed request, for the person to
// read, without the client's framing. It is err's text when no client gave
// one.
func Answer(err error) string {
	var answerer Answerer
	if errors.As(err, &answerer) {
		if answer := answerer.ForgeAnswer(); answer != "" {
			return answer
		}
	}
	return err.Error()
}
