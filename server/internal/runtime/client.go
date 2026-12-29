// Package runtime is the control plane's client to the Python Agent Runtime.
//
// It wraps the generated gRPC stub and turns the guarded execution stream
// into a callback, so the HTTP layer can
// consume events and persist them without knowing about gRPC details.
package runtime

import (
	"context"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	agentruntimev1 "github.com/5120212727/green-agent-cloud/server/gen/agentruntime/v1"
)

// Client is a thin wrapper over the AgentRuntime gRPC client.
type Client struct {
	conn   *grpc.ClientConn
	client agentruntimev1.AgentRuntimeClient
}

// NewClient dials the Runtime's gRPC endpoint. Callers must Close the client.
func NewClient(ctx context.Context, addr string) (*Client, error) {
	conn, err := grpc.NewClient(
		addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	if err != nil {
		return nil, fmt.Errorf("dial runtime: %w", err)
	}
	return &Client{
		conn:   conn,
		client: agentruntimev1.NewAgentRuntimeClient(conn),
	}, nil
}

// Close releases the underlying connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// ExecuteRun reads synchronously in the run goroutine. Propagate both Recv
// errors and storage failures, cancelling the RPC if the consumer exits.
func (c *Client) ExecuteRun(ctx context.Context, req *agentruntimev1.RunRequest, admit func() error, decide func(context.Context, string) (string, error), consume func(*agentruntimev1.RunEvent) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.client.ExecuteGuarded(ctx)
	if err != nil {
		return err
	}
	if err = stream.Send(req); err != nil {
		return err
	}
	headers, err := stream.Header()
	if err != nil {
		return err
	}
	if ids := headers.Get("registered"); len(ids) != 1 || ids[0] != req.RunId {
		if _, err := stream.Recv(); err != nil {
			return err
		}
		return fmt.Errorf("missing runtime registration")
	}
	if ack := headers.Get("tool-ack"); len(ack) != 1 || ack[0] != "v1" {
		return fmt.Errorf("runtime lacks tool admission support")
	}
	if bridge := headers.Get("approval-bridge"); len(bridge) != 1 || bridge[0] != "v1" {
		return fmt.Errorf("runtime lacks approval bridge support")
	}
	if err = admit(); err != nil {
		return err
	}
	if err = stream.Send(&agentruntimev1.RunRequest{RunId: req.RunId}); err != nil {
		return err
	}
	defer stream.CloseSend()
	for {
		ev, err := stream.Recv()
		if err != nil {
			return err
		}
		if err := consume(ev); err != nil {
			return err
		}
		if ev.EventType == "approval.required" {
			decision, err := decide(stream.Context(), ev.EventId)
			if err != nil {
				return err
			}
			if err := admit(); err != nil {
				return err
			}
			if err := stream.Send(&agentruntimev1.RunRequest{RunId: req.RunId, ApprovalEventId: ev.EventId, ApprovalDecision: decision}); err != nil {
				return err
			}
		}
		if ev.EventType == "tool.called" {
			// A tool cannot run until the ledger is durable and cancellation rechecked.
			if err := admit(); err != nil {
				return err
			}
			if err := stream.Send(&agentruntimev1.RunRequest{RunId: req.RunId, ToolEventId: ev.EventId}); err != nil {
				return err
			}
		}
		switch ev.EventType {
		case "run.completed", "run.failed", "run.cancelled", "run.timeout":
			return nil
		}
	}
}

// CancelRun asks the Runtime to cancel an in-flight run. It returns whether
// the runtime accepted the cancellation request.
func (c *Client) CancelRun(ctx context.Context, runID, reason string) (bool, error) {
	resp, err := c.client.CancelRun(ctx, &agentruntimev1.CancelRunRequest{
		RunId:  runID,
		Reason: reason,
	})
	if err != nil {
		return false, fmt.Errorf("cancel run: %w", err)
	}
	return resp.GetAccepted(), nil
}
