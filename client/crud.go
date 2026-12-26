package client

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

// Claim CRUD parity (mnemos v0.67): single-claim Get, lifecycle transitions,
// novelty classification, and the decision browse surface over HTTP.

// GetClaim fetches a single claim's full detail, or nil on 404.
// GET /v1/claims/{id}.
func (c *Client) GetClaim(ctx context.Context, claimID string) (*ClaimDetail, error) {
	var out ClaimDetail
	if err := c.do(ctx, http.MethodGet, "/v1/beliefs/"+url.PathEscape(claimID), nil, &out); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &out, nil
}

// SetClaimLifecycle transitions a claim's lifecycle (candidate | promoted |
// superseded). POST /v1/claims/{id}/lifecycle.
func (c *Client) SetClaimLifecycle(ctx context.Context, claimID, lifecycle string) error {
	body := map[string]string{"lifecycle": lifecycle}
	return c.do(ctx, http.MethodPost, "/v1/beliefs/"+url.PathEscape(claimID)+"/lifecycle", body, nil)
}

// Classify reports whether a candidate statement fits established knowledge or
// is novel (deduplication / assimilation). GET /v1/classify?text=.
func (c *Client) Classify(ctx context.Context, text string) (*Assimilation, error) {
	q := url.Values{}
	q.Set("text", text)
	var out Assimilation
	if err := c.do(ctx, http.MethodGet, withQuery("/v1/classify", q), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListDecisions returns recorded decisions (browse). GET /v1/decisions.
func (c *Client) ListDecisions(ctx context.Context, limit int) ([]Decision, error) {
	return c.listDecisions(ctx, url.Values{}, limit)
}

// ListOverdueDecisions returns the decisions whose expected outcome should be
// known by now and is not. GET /v1/decisions?overdue=true.
func (c *Client) ListOverdueDecisions(ctx context.Context, limit int) ([]Decision, error) {
	return c.listDecisions(ctx, url.Values{"overdue": {"true"}}, limit)
}

func (c *Client) listDecisions(ctx context.Context, q url.Values, limit int) ([]Decision, error) {
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out struct {
		Decisions []Decision `json:"decisions"`
	}
	if err := c.do(ctx, http.MethodGet, withQuery("/v1/decisions", q), nil, &out); err != nil {
		return nil, err
	}
	return out.Decisions, nil
}

// GetDecision fetches a single decision, or nil on 404. GET /v1/decisions/{id}.
func (c *Client) GetDecision(ctx context.Context, id string) (*Decision, error) {
	var out Decision
	if err := c.do(ctx, http.MethodGet, "/v1/decisions/"+url.PathEscape(id), nil, &out); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &out, nil
}

// GetDecisionHistory returns every state a decision has had, oldest first, or
// nil on 404. GET /v1/decisions/{id}/history.
func (c *Client) GetDecisionHistory(ctx context.Context, id string) ([]DecisionVersion, error) {
	var out struct {
		Versions []DecisionVersion `json:"versions"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/decisions/"+url.PathEscape(id)+"/history", nil, &out); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	return out.Versions, nil
}

// ListDecisionsByReference returns the decisions linked to ref: "kind=ref", or
// "owner/repo#number" for a task or a pull request. A link nobody has confirmed
// counts only when suggested is true. GET /v1/decisions?ref=.
func (c *Client) ListDecisionsByReference(ctx context.Context, ref string, suggested bool, limit int) ([]Decision, error) {
	q := url.Values{"ref": {ref}}
	if suggested {
		q.Set("suggested", "true")
	}
	return c.listDecisions(ctx, q, limit)
}

// LinkDecision links a decision to references, each as "kind=ref", and returns
// it. POST /v1/decisions/{id}/references (claims:write).
func (c *Client) LinkDecision(ctx context.Context, id string, refs ...string) (*Decision, error) {
	var out Decision
	body := map[string][]string{"references": refs}
	if err := c.do(ctx, http.MethodPost, "/v1/decisions/"+url.PathEscape(id)+"/references", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UnlinkDecision takes a reference away and returns the decision. The history
// keeps that it was there. DELETE /v1/decisions/{id}/references (claims:write).
func (c *Client) UnlinkDecision(ctx context.Context, id, ref string) (*Decision, error) {
	var out Decision
	if err := c.do(ctx, http.MethodDelete, withQuery("/v1/decisions/"+url.PathEscape(id)+"/references", url.Values{"ref": {ref}}), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetDecisionReferenceHistory returns every change to a decision's references,
// oldest first, or nil on 404. GET /v1/decisions/{id}/history.
func (c *Client) GetDecisionReferenceHistory(ctx context.Context, id string) ([]DecisionReferenceChange, error) {
	var out struct {
		References []DecisionReferenceChange `json:"references"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/decisions/"+url.PathEscape(id)+"/history", nil, &out); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	return out.References, nil
}
