package client

import (
	"context"
	"encoding/json"
	"fmt"
)

type Filter struct {
	ID             string          `json:"id"`
	OrganizationID string          `json:"organizationId"`
	Name           string          `json:"name"`
	Slug           string          `json:"slug"`
	Description    *string         `json:"description"`
	Conditions     json.RawMessage `json:"conditions"`
	Logic          string          `json:"logic"`
	// IsActive is nil when the API leaves it out or sends null, which both mean on: see Active.
	IsActive  *bool  `json:"isActive"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// Active reports whether the filter is on. A filter without isActive, or with null, is on: the
// API counts NULL as active, and an API from before isActive was writable never sent it off.
func (f *Filter) Active() bool {
	return f.IsActive == nil || *f.IsActive
}

type CreateFilterRequest struct {
	Name        string          `json:"name"`
	Slug        string          `json:"slug,omitempty"`
	Description *string         `json:"description,omitempty"`
	Conditions  json.RawMessage `json:"conditions"`
	Logic       *string         `json:"logic,omitempty"`
}

type UpdateFilterRequest struct {
	Name        *string         `json:"name,omitempty"`
	Description *string         `json:"description,omitempty"`
	Conditions  json.RawMessage `json:"conditions,omitempty"`
	Logic       *string         `json:"logic,omitempty"`
	// IsActive turns the filter on or off. The API refuses a non-boolean, and POST takes no
	// isActive: false (a filter is created on), so turning one off is always a PATCH.
	IsActive *bool `json:"isActive,omitempty"`
}

type filterResponse struct {
	Filter Filter `json:"filter"`
}

func (c *Client) CreateFilter(ctx context.Context, req CreateFilterRequest) (*Filter, error) {
	var resp filterResponse
	if err := c.Post(ctx, "/filters", req, &resp); err != nil {
		return nil, err
	}
	return &resp.Filter, nil
}

func (c *Client) GetFilter(ctx context.Context, id string) (*Filter, error) {
	var resp filterResponse
	if err := c.Get(ctx, fmt.Sprintf("/filters/%s", id), &resp); err != nil {
		return nil, err
	}
	return &resp.Filter, nil
}

// UpdateFilter sends the PATCH. The API answers {success: true} with no filter, so callers read it
// back with GetFilter.
func (c *Client) UpdateFilter(ctx context.Context, id string, req UpdateFilterRequest) error {
	return c.Patch(ctx, fmt.Sprintf("/filters/%s", id), req, nil)
}

func (c *Client) DeleteFilter(ctx context.Context, id string) error {
	return c.Delete(ctx, fmt.Sprintf("/filters/%s", id))
}
