package agentsview

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
)

// describedError is a short, user-facing description of an AgentsView client
// error (R3-M-20). It keeps the original error for errors.Is / errors.As.
type describedError struct {
	msg   string
	cause error
}

func (e *describedError) Error() string { return e.msg }
func (e *describedError) Unwrap() error { return e.cause }

const maxDescribedLen = 160

// Describe turns an AgentsView client error into a short message for logs, the
// tree (agentsview_error) and diagnostics: no request URL (it lists session IDs)
// and never the token, which only ever travels in a request header. nil stays
// nil.
func Describe(err error) error {
	if err == nil {
		return nil
	}
	var d *describedError
	if errors.As(err, &d) {
		return err
	}
	msg := describe(err)
	if len(msg) > maxDescribedLen {
		msg = msg[:maxDescribedLen] + "…"
	}
	return &describedError{msg: msg, cause: err}
}

func describe(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Sprintf("authentication failed (HTTP %d): check the AgentsView token (auth_token in agentsview_config_path, or AGENTMUX_AV_TOKEN)", apiErr.StatusCode)
		}
		if m := strings.TrimSpace(apiErr.Message); m != "" && !strings.ContainsAny(m, "<\n") {
			return fmt.Sprintf("HTTP %d: %s", apiErr.StatusCode, m)
		}
		return fmt.Sprintf("HTTP %d", apiErr.StatusCode)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed out"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timed out"
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return "connection refused (is AgentsView running at agentsview_url?)"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		return "unreachable: " + urlErr.Err.Error()
	}
	return err.Error()
}

// Ping makes one uncached request to AgentsView (the continuations list) and
// reports whether it answered and accepted the token. For diagnostics only: it
// does not touch the caches the poller relies on.
func (c *HTTPClient) Ping(ctx context.Context) error {
	body, status, err := c.doRequest(ctx, http.MethodGet, c.baseURL+"/api/v1/session-continuations", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return parseAPIError(status, body)
	}
	return nil
}
