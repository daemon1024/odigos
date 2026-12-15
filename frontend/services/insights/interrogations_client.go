package insights

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
)

// InterrogationChangeActions are the per-change actions the API accepts, each a
// POST /api/v1/interrogation-changes/{id}/{action}.
var InterrogationChangeActions = map[string]bool{"keep": true, "revert": true, "remove": true}

// ListInterrogations returns a page of interrogations, newest first, without
// answer and rounds (GET /api/v1/interrogations). `before` is the id of the last
// one of the previous page.
func (c *Client) ListInterrogations(ctx context.Context, limit *int, before *string) ([]Interrogation, error) {
	endpoint := c.apiEndpoint("interrogations")
	query := endpoint.Query()
	if limit != nil {
		query.Set("limit", strconv.Itoa(*limit))
	}
	addOptionalString(query, "before", before)
	endpoint.RawQuery = query.Encode()
	return doList[Interrogation](ctx, c, http.MethodGet, endpoint, nil)
}

// GetInterrogation returns one run with its answer and rounds
// (GET /api/v1/interrogations/{id}).
func (c *Client) GetInterrogation(ctx context.Context, id string) (*Interrogation, error) {
	var result Interrogation
	if err := c.do(ctx, http.MethodGet, c.apiEndpoint("interrogations", id), nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ListInterrogationRunChanges returns every change of one run in any state,
// oldest first (GET /api/v1/interrogations/{id}/changes).
func (c *Client) ListInterrogationRunChanges(ctx context.Context, id string) ([]InterrogationChange, error) {
	return doList[InterrogationChange](ctx, c, http.MethodGet, c.apiEndpoint("interrogations", id, "changes"), nil)
}

// GetInterrogationSummary returns the list page's counters
// (GET /api/v1/interrogations/summary).
func (c *Client) GetInterrogationSummary(ctx context.Context) (*InterrogationSummary, error) {
	var result InterrogationSummary
	if err := c.do(ctx, http.MethodGet, c.apiEndpoint("interrogations", "summary"), nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// GetInterrogationOptions returns the start form's options, defaults and limits
// (GET /api/v1/interrogations/options). It answers 200 even when interrogations
// are disabled, with `enabled` false.
func (c *Client) GetInterrogationOptions(ctx context.Context) (*InterrogationOptions, error) {
	var result InterrogationOptions
	if err := c.do(ctx, http.MethodGet, c.apiEndpoint("interrogations", "options"), nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// StartInterrogation records a run and returns it queued
// (POST /api/v1/interrogations).
func (c *Client) StartInterrogation(ctx context.Context, request InterrogationStartRequest) (*Interrogation, error) {
	var result Interrogation
	if err := c.do(ctx, http.MethodPost, c.apiEndpoint("interrogations"), request, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// StopInterrogation stops a run (POST /api/v1/interrogations/{id}/stop). The
// API answers 202 while the run winds down and 200 once it has ended; both carry
// the run.
func (c *Client) StopInterrogation(ctx context.Context, id string, body InterrogationStopBody) (*Interrogation, error) {
	var result Interrogation
	if err := c.do(ctx, http.MethodPost, c.apiEndpoint("interrogations", id, "stop"), body, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ExtendInterrogation moves a run's deadline later
// (POST /api/v1/interrogations/{id}/extend).
func (c *Client) ExtendInterrogation(ctx context.Context, id string, body InterrogationExtendBody) (*Interrogation, error) {
	var result Interrogation
	if err := c.do(ctx, http.MethodPost, c.apiEndpoint("interrogations", id, "extend"), body, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ListInterrogationChanges returns the changes in the cluster now across runs
// (GET /api/v1/interrogation-changes).
func (c *Client) ListInterrogationChanges(ctx context.Context, limit *int) ([]InterrogationChange, error) {
	endpoint := c.apiEndpoint("interrogation-changes")
	if limit != nil {
		query := endpoint.Query()
		query.Set("limit", strconv.Itoa(*limit))
		endpoint.RawQuery = query.Encode()
	}
	return doList[InterrogationChange](ctx, c, http.MethodGet, endpoint, nil)
}

// GetInterrogationChangesSummary returns the totals of the live changes
// (GET /api/v1/interrogation-changes/summary).
func (c *Client) GetInterrogationChangesSummary(ctx context.Context) (*InterrogationChangesSummary, error) {
	var result InterrogationChangesSummary
	if err := c.do(ctx, http.MethodGet, c.apiEndpoint("interrogation-changes", "summary"), nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// InterrogationChangeAction runs one action on a change
// (POST /api/v1/interrogation-changes/{id}/{action}) and returns the change.
func (c *Client) InterrogationChangeAction(ctx context.Context, changeID, action string, body InterrogationChangeActionBody) (*InterrogationChange, error) {
	if !InterrogationChangeActions[action] {
		return nil, fmt.Errorf("%w: unknown change action %q", ErrBadRequest, action)
	}
	var result InterrogationChange
	if err := c.do(ctx, http.MethodPost, c.apiEndpoint("interrogation-changes", changeID, action), body, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// RevertAllInterrogationChanges ends every live temporary change, on one source
// when the body names it (POST /api/v1/interrogation-changes/revert-all).
func (c *Client) RevertAllInterrogationChanges(ctx context.Context, body InterrogationRevertAllBody) (int, error) {
	var result InterrogationRevertAllResult
	if err := c.do(ctx, http.MethodPost, c.apiEndpoint("interrogation-changes", "revert-all"), body, &result); err != nil {
		return 0, err
	}
	return result.Count, nil
}
