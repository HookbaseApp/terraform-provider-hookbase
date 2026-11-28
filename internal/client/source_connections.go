package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// SourceConnection is a source's connection to its provider (Connected Sources): the webhook
// Hookbase registered at Stripe, GitHub or Paddle with the stored API key, which the API never
// returns.
type SourceConnection struct {
	ID                  string        `json:"id"`
	Provider            string        `json:"provider"`
	Environment         string        `json:"environment"`
	Status              string        `json:"status"`
	CredentialHint      string        `json:"credentialHint"`
	CredentialExpiresAt *string       `json:"credentialExpiresAt"`
	AccountLabel        *string       `json:"accountLabel"`
	RemoteID            *string       `json:"remoteId"`
	Events              []string      `json:"events"`
	GithubTarget        *GithubTarget `json:"githubTarget"`
	ReconcileEnabled    bool          `json:"reconcileEnabled"`
	LastError           *string       `json:"lastError"`
	CreatedAt           string        `json:"createdAt"`
	UpdatedAt           string        `json:"updatedAt"`
}

// GithubTarget is where a GitHub connection's webhook is: Kind "repo" with Owner and Repo, or
// "org" with Org.
type GithubTarget struct {
	Kind  string `json:"kind"`
	Owner string `json:"owner,omitempty"`
	Repo  string `json:"repo,omitempty"`
	Org   string `json:"org,omitempty"`
}

// ConnectSourceRequest is the PUT body. Credential is the provider API key; it is sent once and
// never returned.
type ConnectSourceRequest struct {
	Provider           string   `json:"provider"`
	Credential         string   `json:"credential"`
	Events             []string `json:"events,omitempty"`
	GithubRepository   *string  `json:"githubRepository,omitempty"`
	GithubOrganization *string  `json:"githubOrganization,omitempty"`
}

// String keeps the key out of any log or error that formats the request.
func (r ConnectSourceRequest) String() string {
	return fmt.Sprintf("ConnectSourceRequest{Provider:%s Credential:[redacted] Events:%v}", r.Provider, r.Events)
}

// GoString covers %#v.
func (r ConnectSourceRequest) GoString() string { return r.String() }

// UpdateSourceConnectionRequest is the PATCH body: a replacement key, recovery on or off, or both.
type UpdateSourceConnectionRequest struct {
	Credential       *string `json:"credential,omitempty"`
	ReconcileEnabled *bool   `json:"reconcileEnabled,omitempty"`
}

func (r UpdateSourceConnectionRequest) String() string {
	reconcile := "<unset>"
	if r.ReconcileEnabled != nil {
		reconcile = fmt.Sprint(*r.ReconcileEnabled)
	}
	credential := "<unset>"
	if r.Credential != nil {
		credential = "[redacted]"
	}
	return fmt.Sprintf("UpdateSourceConnectionRequest{Credential:%s ReconcileEnabled:%s}", credential, reconcile)
}

func (r UpdateSourceConnectionRequest) GoString() string { return r.String() }

// DisconnectSourceResult says what became of the provider's webhook.
type DisconnectSourceResult struct {
	RemoteRemoved bool    `json:"remoteRemoved"`
	Retrying      bool    `json:"retrying"`
	Message       *string `json:"message"`
}

func connectionPath(sourceID string) string {
	return "/sources/" + url.PathEscape(sourceID) + "/connection"
}

// GetSourceConnection returns the source's connection, or nil when it isn't connected.
func (c *Client) GetSourceConnection(ctx context.Context, sourceID string) (*SourceConnection, error) {
	var result struct {
		Connection *SourceConnection `json:"connection"`
	}
	if err := c.Get(ctx, connectionPath(sourceID), &result); err != nil {
		return nil, err
	}
	return result.Connection, nil
}

// ConnectSource registers a webhook at the provider with the key and connects the source. It is
// sent once (see requestOptions.once): after a timeout or a 503 CONNECT_OUTCOME_UNKNOWN, read the
// connection with GetSourceConnection to learn whether it was made.
func (c *Client) ConnectSource(ctx context.Context, sourceID string, req ConnectSourceRequest) (*SourceConnection, []string, error) {
	var result struct {
		Connection *SourceConnection `json:"connection"`
		Warnings   []string          `json:"warnings"`
	}
	if err := c.doRequestWith(ctx, http.MethodPut, c.orgURL(connectionPath(sourceID)), req, &result, requestOptions{once: true}); err != nil {
		return nil, nil, err
	}
	if result.Connection == nil {
		return nil, nil, fmt.Errorf("connect answered without a connection")
	}
	return result.Connection, result.Warnings, nil
}

// UpdateSourceConnection replaces the key and/or turns recovery on or off. A request that carries
// a key is sent once, like ConnectSource: the API checks the key with the provider.
func (c *Client) UpdateSourceConnection(ctx context.Context, sourceID string, req UpdateSourceConnectionRequest) (*SourceConnection, error) {
	var result struct {
		Connection *SourceConnection `json:"connection"`
	}
	opts := requestOptions{once: req.Credential != nil}
	if err := c.doRequestWith(ctx, http.MethodPatch, c.orgURL(connectionPath(sourceID)), req, &result, opts); err != nil {
		return nil, err
	}
	if result.Connection == nil {
		return nil, fmt.Errorf("update answered without a connection")
	}
	return result.Connection, nil
}

// DisconnectSource removes the provider's webhook and the connection. A provider failure doesn't
// fail it: the result says whether the webhook is gone or Hookbase keeps trying.
func (c *Client) DisconnectSource(ctx context.Context, sourceID string) (*DisconnectSourceResult, error) {
	var result DisconnectSourceResult
	if err := c.doRequest(ctx, http.MethodDelete, c.orgURL(connectionPath(sourceID)), nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}
