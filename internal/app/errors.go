package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/16bitsrl/fattureincloud-cli/internal/config"
)

// Exit codes. They are part of the public contract: documented in `fic help
// exit-codes`, the README and the skill, and never renumbered.
const (
	ExitOK          = 0   // done
	ExitFailed      = 1   // failed: API refused, network, not found, confirmation declined
	ExitUsage       = 2   // wrong command or flags, or input needed without a terminal
	ExitAuth        = 3   // not signed in, sign-in expired or a permission is missing
	ExitUnknown     = 4   // the API may or may not have done it: check before retrying
	ExitPartial     = 5   // a batch where some items failed (report on stdout)
	ExitInterrupted = 130 // Ctrl-C
	ExitTerminated  = 143 // SIGTERM
)

// Error kinds used in JSON error envelopes. Stable, snake_case.
const (
	KindUsage           = "usage"
	KindInputRequired   = "input_required"
	KindUnauthenticated = "unauthenticated"
	KindForbidden       = "forbidden"
	KindMissingScope    = "missing_scope"
	KindNotFound        = "not_found"
	KindRateLimited     = "rate_limited"
	KindAPI             = "api_error"
	KindNetwork         = "network"
	KindUnknownOutcome  = "unknown_outcome"
	KindDeclined        = "declined"
	KindConfig          = "config"
	KindInterrupted     = "interrupted"
	KindInternal        = "internal"
	KindFailed          = "failed"
)

// Error is the one error type every command returns. Report maps it to
// output and an exit code.
type Error struct {
	Kind    string         // stable slug, see Kind* constants
	Message string         // one sentence for the user
	Hint    string         // the exact fix, usually "Run: fic ..."
	Code    int            // exit code; 0 means derive from Kind
	Status  int            // HTTP status when the error came from the API
	Details map[string]any // extra machine-readable fields (validation errors, scopes, ...)
	Err     error          // cause, shown only with --verbose
	// Reported marks a failure already described by the result printed on
	// stdout (a batch report): under --json nothing goes to stderr.
	Reported bool
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Kind
}

func (e *Error) Unwrap() error { return e.Err }

// ExitCode returns the exit code for the error.
func (e *Error) ExitCode() int {
	if e.Code != 0 {
		return e.Code
	}
	switch e.Kind {
	case KindUsage, KindInputRequired:
		return ExitUsage
	case KindUnauthenticated, KindForbidden, KindMissingScope:
		return ExitAuth
	case KindUnknownOutcome:
		return ExitUnknown
	case KindInterrupted:
		return ExitInterrupted
	default:
		return ExitFailed
	}
}

// Errorf builds a failure (exit 1) of the given kind.
func Errorf(kind, hint, format string, args ...any) *Error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...), Hint: hint}
}

// UsageError is a wrong command, flag or argument (exit 2).
func UsageError(hint, format string, args ...any) *Error {
	return &Error{Kind: KindUsage, Message: fmt.Sprintf(format, args...), Hint: hint}
}

// InputRequired is returned when a prompt would be needed but the session is
// not interactive (exit 2). The hint must be the complete command to run.
func InputRequired(hint, format string, args ...any) *Error {
	return &Error{Kind: KindInputRequired, Message: fmt.Sprintf(format, args...), Hint: hint}
}

// SignInChanged is the error when the sign-in was replaced while a command
// ran or saved it (another login, or fic 1.x, which ignores the lock). Each
// call returns a new error: the API client sets its Status.
func SignInChanged() *Error {
	return &Error{
		Kind:    KindUnauthenticated,
		Message: "The sign-in changed while this command was running, so the request was not repeated.",
		Hint:    "Check who is signed in with: fic auth status, then run the command again.",
		Err:     config.ErrSignInChanged,
	}
}

// NotSignedIn is the error for commands that need credentials.
func NotSignedIn() *Error {
	return &Error{Kind: KindUnauthenticated, Message: "Not signed in.", Hint: "Run: fic auth login"}
}

// NotSignedInFor is NotSignedIn for a stored sign-in sess: when one is
// recorded but cannot be used, it says why.
func NotSignedInFor(sess *config.Session) *Error {
	if sess != nil && sess.Unusable != "" {
		return &Error{Kind: KindUnauthenticated, Message: sess.Unusable, Hint: sess.UnusableHint}
	}
	return NotSignedIn()
}

// AsError converts any error into an *Error.
func AsError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, context.Canceled) {
		return &Error{Kind: KindInterrupted, Message: "Interrupted.", Err: err}
	}
	return &Error{Kind: KindInternal, Message: "Unexpected error.", Hint: "Run again with --verbose for details.", Err: err}
}
