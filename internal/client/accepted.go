package client

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// DeleteWithKey is for the routes that declare Idempotency-Key on DELETE.
func (c *Client) DeleteWithKey(ctx context.Context, service, path string) (*Response, error) {
	return c.DoWithHeaders(ctx, service, http.MethodDelete, path, nil, http.Header{"Idempotency-Key": {rand.Text()}})
}

// AcceptedOperation retains the initial response's identity and polling delay.
// Save the assigned resource before waiting. A withdrawal can target a grant
// UUID while its resource name identifies the zone used for authorization.
type AcceptedOperation struct {
	ID, Type, Status string
	Target           struct{ ID, Type, ResourceName string }
	Error            *struct{ Code string }
	delay            time.Duration
}

var operationID = regexp.MustCompile(`^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)

func (op AcceptedOperation) Slug() string {
	return op.Target.ResourceName[strings.LastIndex(op.Target.ResourceName, ":")+1:]
}

func (r *Response) Accepted() (AcceptedOperation, error) {
	if r.StatusCode != http.StatusAccepted {
		return AcceptedOperation{}, fmt.Errorf("expected an accepted operation, got HTTP %d", r.StatusCode)
	}
	return r.operation("")
}

func (r *Response) operation(expectedID string) (AcceptedOperation, error) {
	var op AcceptedOperation
	if err := r.Decode(&op); err != nil {
		return op, err
	}
	if expectedID != "" && op.ID != expectedID {
		return op, errors.New("operation ID or target changed while waiting")
	}
	if !operationID.MatchString(op.ID) || op.Target.ID == "" || op.Target.Type == "" || !strings.Contains(op.Target.ResourceName, ":") || op.Slug() == "" {
		return op, errors.New("API returned an incomplete operation identity")
	}
	op.delay = retryDelay(r.Header, time.Second)
	return op, nil
}

// GetOperation also supports resuming a write whose original 202 was lost.
// Only use the ID on the initiating service's organization-scoped endpoint.
func (c *Client) GetOperation(ctx context.Context, service, id string) (AcceptedOperation, error) {
	if !operationID.MatchString(id) {
		return AcceptedOperation{}, errors.New("invalid operation ID")
	}
	resp, err := c.Do(ctx, service, http.MethodGet, OrgPath(c.OrganizationID, "operations", id), nil)
	if err != nil {
		return AcceptedOperation{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return AcceptedOperation{}, fmt.Errorf("expected an operation, got HTTP %d", resp.StatusCode)
	}
	return resp.operation(id)
}

// WaitAccepted follows just this operation on the initiating service. A
// Location header cannot redirect the provider to a different origin or job.
func (c *Client) WaitAccepted(ctx context.Context, service string, initial AcceptedOperation) error {
	if !operationID.MatchString(initial.ID) {
		return errors.New("invalid operation ID")
	}
	op := initial
	for {
		switch op.Status {
		case "succeeded":
			return nil
		case "failed", "cancelled":
			failure := &OperationError{Status: op.Status}
			if op.Error != nil {
				failure.Code = op.Error.Code
			}
			return failure
		case "queued", "running":
		default:
			return fmt.Errorf("unknown operation status %q", op.Status)
		}
		if err := sleep(ctx, op.delay); err != nil {
			return err
		}
		next, err := c.GetOperation(ctx, service, initial.ID)
		if err != nil {
			return err
		}
		if next.Target != initial.Target || next.Type != initial.Type {
			return errors.New("operation type or target changed while waiting")
		}
		op = next
	}
}
