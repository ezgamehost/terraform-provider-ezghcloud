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
// Save the assigned resource before waiting. The operation's target ID is a UUID,
// while the last part of its resource name is the public resource ID.
type AcceptedOperation struct {
	ID, Status string
	Target     struct{ ID, Type, ResourceName string }
	Error      *struct{ Code string }
	delay      time.Duration
}

var operationID = regexp.MustCompile(`^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)

func (op AcceptedOperation) Slug() string {
	return op.Target.ResourceName[strings.LastIndex(op.Target.ResourceName, ":")+1:]
}

func (r *Response) Accepted() (AcceptedOperation, error) {
	var op AcceptedOperation
	if r.StatusCode != http.StatusAccepted {
		return op, fmt.Errorf("expected an accepted operation, got HTTP %d", r.StatusCode)
	}
	if err := r.Decode(&op); err != nil {
		return op, err
	}
	if !operationID.MatchString(op.ID) || op.Target.ID == "" || op.Target.Type == "" || !strings.Contains(op.Target.ResourceName, ":") || op.Slug() == "" {
		return op, errors.New("API returned an incomplete operation identity")
	}
	op.delay = retryDelay(r.Header, time.Second)
	return op, nil
}

// WaitAccepted follows just this operation on the initiating service. A
// Location header cannot redirect the provider to a different origin or job.
func (c *Client) WaitAccepted(ctx context.Context, service string, initial AcceptedOperation) error {
	if !operationID.MatchString(initial.ID) {
		return errors.New("invalid operation ID")
	}
	path := OrgPath(c.OrganizationID, "operations", initial.ID)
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
		resp, err := c.Do(ctx, service, http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		var next AcceptedOperation
		if err := resp.Decode(&next); err != nil {
			return err
		}
		if next.ID != initial.ID || next.Target != initial.Target {
			return errors.New("operation ID or target changed while waiting")
		}
		next.delay = retryDelay(resp.Header, time.Second)
		op = next
	}
}
