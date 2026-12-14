package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	BaseURL        string
	OrganizationID string
	APIKey         string
	HTTPClient     *http.Client
}

type APIError struct {
	Error      string      `json:"error"`
	Code       string      `json:"code,omitempty"`
	RetryAfter int         `json:"retryAfter,omitempty"`
	Details    interface{} `json:"details,omitempty"`
}

// StatusError is an error status the API answered. Its message is the API's error text, followed
// by the reasons in a validation error's details (see validationReasons), or the raw body when
// there is no error text. Code is the API's machine-readable code when it sent one (e.g.
// SOURCE_CONNECTED, CONNECT_OUTCOME_UNKNOWN), and RetryAfter the seconds a 429 asked to wait.
type StatusError struct {
	StatusCode int
	Message    string
	Code       string
	RetryAfter int
}

// validationReasons returns the messages in the details of an API validation error, as
// "field: message" joined with "; ", or "" when there are none. A request body that fails the
// API's schema is answered with error "Invalid input" and the reasons only in details (zod's
// flattened {formErrors, fieldErrors}): for example why a filterExpression or an event type's
// schema was refused. Details of another shape add nothing.
func validationReasons(body []byte) string {
	var v struct {
		Details struct {
			FormErrors  []string            `json:"formErrors"`
			FieldErrors map[string][]string `json:"fieldErrors"`
		} `json:"details"`
	}
	// A type mismatch only leaves the mismatched part empty, so the error is not needed.
	_ = json.Unmarshal(body, &v)
	reasons := slices.Clone(v.Details.FormErrors)
	for _, field := range slices.Sorted(maps.Keys(v.Details.FieldErrors)) {
		for _, m := range v.Details.FieldErrors[field] {
			reasons = append(reasons, field+": "+m)
		}
	}
	return strings.Join(reasons, "; ")
}

// HasCode reports whether err is an API error with the given code.
func HasCode(err error, code string) bool {
	var se *StatusError
	return errors.As(err, &se) && se.Code == code
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("API error (%d): %s", e.StatusCode, e.Message)
}

// IsNotFound reports whether err is the API's 404: the object does not exist (any more).
func IsNotFound(err error) bool {
	var se *StatusError
	return errors.As(err, &se) && se.StatusCode == http.StatusNotFound
}

func New(apiURL, organizationID, apiKey string) *Client {
	return &Client{
		BaseURL:        apiURL,
		OrganizationID: organizationID,
		APIKey:         apiKey,
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				DisableKeepAlives: true,
			},
		},
	}
}

func (c *Client) orgURL(path string) string {
	if c.OrganizationID != "" {
		return fmt.Sprintf("%s/api/organizations/%s%s", c.BaseURL, c.OrganizationID, path)
	}
	return fmt.Sprintf("%s/api%s", c.BaseURL, path)
}

// Retries. A POST is sent again only when the server cannot have acted on it (see resendable).
// A 429 gets more tries than other failures, and waits as long as the API's Retry-After
// says: the API's global limiter counts requests per IP in fixed one-minute windows (120 a
// minute), so a refresh of many resources, which Terraform runs in parallel, can exhaust a window
// and only the next one helps. Parallel requests that all waited for the same window can hit the
// limit again as it opens, hence the extra tries.
const (
	maxAttempts          = 3
	maxRateLimitAttempts = 6
	maxRetryAfter        = 60 * time.Second
)

// wait sleeps for d or until ctx is done. A variable so tests can record the waits.
var wait = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// resendable reports whether a request can be sent again after the server may have acted on it.
// GET, PATCH and DELETE can: a second one leaves the same result. A POST creates, and a second one
// creates a duplicate (routes, webhook endpoints, and webhook applications without an external ID
// have no unique key) or fails on a taken slug or name, with the first object left out of state
// either way. A POST is sent again only when the server cannot have acted on it: a 429, which the
// API's limiter answers before any handler runs, or a connection that never opened (neverSent).
func resendable(method string) bool {
	return method != http.MethodPost
}

// neverSent reports whether a request failed before a connection to the server was opened (a DNS
// or dial failure), so the server never saw it.
func neverSent(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

// backoff is the wait before retry number attempt+1 when the API gives no Retry-After.
func backoff(attempt int) time.Duration {
	return time.Duration(attempt+1) * time.Second
}

// retryAfter is the wait a 429 or 503 asks for in its Retry-After header (seconds or an HTTP
// date), capped at maxRetryAfter, or fallback when there is none.
func retryAfter(h http.Header, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return fallback
	}
	d := fallback
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		// Clamped before converting: a huge value would overflow the Duration.
		if secs > int(maxRetryAfter/time.Second) {
			return maxRetryAfter
		}
		d = time.Duration(secs) * time.Second
	} else if at, err := http.ParseTime(v); err == nil {
		d = time.Until(at)
	}
	switch {
	case d < 0:
		return 0
	case d > maxRetryAfter:
		return maxRetryAfter
	}
	return d
}

// requestOptions changes how doRequest retries one request.
type requestOptions struct {
	// once: send the request once. A failure that may have come after the server acted (a
	// timeout, a dropped connection, a 5xx) is returned rather than retried, as for a POST, and a
	// 429 is returned rather than waited out. For connecting a source to its provider: a second
	// attempt can register a second webhook at the provider, and spends the API's connect limit
	// (10 an hour), whose Retry-After can be most of an hour.
	once bool
}

func (c *Client) doRequest(ctx context.Context, method, url string, body interface{}, result interface{}) error {
	return c.doRequestWith(ctx, method, url, body, result, requestOptions{})
}

func (c *Client) doRequestWith(ctx context.Context, method, url string, body interface{}, result interface{}, opts requestOptions) error {
	resend := resendable(method) && !opts.once
	var jsonBody []byte
	if body != nil {
		var err error
		if jsonBody, err = json.Marshal(body); err != nil {
			return fmt.Errorf("marshaling request body: %w", err)
		}
	}

	var respBody []byte
	for attempt := 0; ; attempt++ {
		var bodyReader io.Reader
		if body != nil {
			bodyReader = bytes.NewReader(jsonBody)
		}
		req, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
		if err != nil {
			return fmt.Errorf("creating request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "terraform-provider-hookbase/1.0")

		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			// A timeout or a dropped connection can come after the server acted, so only a
			// request that can be sent again is, unless it never left.
			if (resend || neverSent(err)) && attempt+1 < maxAttempts && ctx.Err() == nil {
				if werr := wait(ctx, backoff(attempt)); werr == nil {
					continue
				}
			}
			return fmt.Errorf("executing request: %w", err)
		}

		respBody, err = io.ReadAll(resp.Body)
		// Close's error is not actionable here: the body has already been read, and the
		// ReadAll error below is the one that tells us whether the response is usable.
		_ = resp.Body.Close()
		if err != nil {
			if resend && attempt+1 < maxAttempts {
				if werr := wait(ctx, backoff(attempt)); werr == nil {
					continue
				}
			}
			return fmt.Errorf("reading response: %w", err)
		}

		var retryIn time.Duration
		retry := false
		switch {
		case resp.StatusCode == http.StatusTooManyRequests:
			retry = !opts.once && attempt+1 < maxRateLimitAttempts
			retryIn = retryAfter(resp.Header, backoff(attempt))
		case resp.StatusCode == http.StatusServiceUnavailable:
			retry = resend && attempt+1 < maxAttempts
			retryIn = retryAfter(resp.Header, backoff(attempt))
		case resp.StatusCode >= 500:
			retry = resend && attempt+1 < maxAttempts
			retryIn = backoff(attempt)
		}
		if retry {
			if err := wait(ctx, retryIn); err != nil {
				return fmt.Errorf("waiting to retry after API error (%d): %w", resp.StatusCode, err)
			}
			continue
		}

		if resp.StatusCode >= 400 {
			msg := string(respBody)
			var apiErr APIError
			if json.Unmarshal(respBody, &apiErr) == nil && apiErr.Error != "" {
				msg = apiErr.Error
				if reasons := validationReasons(respBody); reasons != "" {
					msg += ": " + reasons
				}
			}
			return &StatusError{StatusCode: resp.StatusCode, Message: msg, Code: apiErr.Code, RetryAfter: apiErr.RetryAfter}
		}

		break
	}

	if result != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, result); err != nil {
			return fmt.Errorf("unmarshaling response: %w", err)
		}
	}

	return nil
}

func (c *Client) Get(ctx context.Context, path string, result interface{}) error {
	return c.doRequest(ctx, http.MethodGet, c.orgURL(path), nil, result)
}

func (c *Client) Post(ctx context.Context, path string, body interface{}, result interface{}) error {
	return c.doRequest(ctx, http.MethodPost, c.orgURL(path), body, result)
}

func (c *Client) Patch(ctx context.Context, path string, body interface{}, result interface{}) error {
	return c.doRequest(ctx, http.MethodPatch, c.orgURL(path), body, result)
}

func (c *Client) Delete(ctx context.Context, path string) error {
	return c.doRequest(ctx, http.MethodDelete, c.orgURL(path), nil, nil)
}
