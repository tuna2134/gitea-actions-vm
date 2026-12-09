package control

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	"gitea-actions-vm/internal/catalog"
	"gitea-actions-vm/internal/config"
	"gitea-actions-vm/internal/controllerpb"
)

// Client is the management API/CLI client for the controller gRPC service.
type Client struct {
	conn  *grpc.ClientConn
	rpc   controllerpb.ControllerClient
	token string
}

// Dial connects to the controller.
func Dial(cfg *config.Config) (*Client, error) {
	if cfg == nil || cfg.GRPCAddr == "" {
		return nil, fmt.Errorf("controller gRPC address is not configured")
	}
	opts := []grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}
	client := &Client{token: cfg.GRPCToken}
	if cfg.GRPCToken != "" {
		opts = append(opts, grpc.WithUnaryInterceptor(client.authInterceptor()))
	}
	conn, err := grpc.NewClient(cfg.GRPCAddr, opts...)
	if err != nil {
		return nil, err
	}
	client.conn = conn
	client.rpc = controllerpb.NewControllerClient(conn)
	return client, nil
}

// Close closes the gRPC connection.
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *Client) authInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.token)
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

func (c *Client) callTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.callTimeoutFor(ctx, 30*time.Second)
}

func (c *Client) callTimeoutFor(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

// Snapshot fetches the full controller state.
func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	callCtx, cancel := c.callTimeout(ctx)
	defer cancel()
	resp, err := c.rpc.GetSnapshot(callCtx, &controllerpb.Empty{})
	if err != nil {
		return Snapshot{}, err
	}
	return decodeSnapshot(resp)
}

// CreateInstance creates one VM.
func (c *Client) CreateInstance(ctx context.Context, profile string) (Snapshot, Instance, error) {
	callCtx, cancel := c.callTimeoutFor(ctx, 10*time.Minute)
	defer cancel()
	resp, err := c.rpc.CreateInstance(callCtx, &controllerpb.CreateInstanceRequest{Profile: profile})
	if err != nil {
		return Snapshot{}, Instance{}, err
	}
	snap, err := decodeSnapshot(&controllerpb.Snapshot{Json: resp.Snapshot})
	if err != nil {
		return Snapshot{}, Instance{}, err
	}
	var inst Instance
	if err := json.Unmarshal(resp.Instance, &inst); err != nil {
		return Snapshot{}, Instance{}, err
	}
	return snap, inst, nil
}

// DestroyInstance destroys one VM.
func (c *Client) DestroyInstance(ctx context.Context, name string) (Snapshot, error) {
	return c.nameMutationTimeout(ctx, 10*time.Minute, func(ctx context.Context) (*controllerpb.Snapshot, error) {
		return c.rpc.DestroyInstance(ctx, &controllerpb.NameRequest{Name: name})
	})
}

// Reconcile runs one reconcile pass.
func (c *Client) Reconcile(ctx context.Context) (Snapshot, error) {
	callCtx, cancel := c.callTimeoutFor(ctx, 10*time.Minute)
	defer cancel()
	resp, err := c.rpc.Reconcile(callCtx, &controllerpb.Empty{})
	if err != nil {
		return Snapshot{}, err
	}
	return decodeSnapshot(resp)
}

// UpsertImage adds or updates an image.
func (c *Client) UpsertImage(ctx context.Context, image catalog.Image) (Snapshot, error) {
	return c.jsonMutation(ctx, image, func(ctx context.Context, body []byte) (*controllerpb.Snapshot, error) {
		return c.rpc.UpsertImage(ctx, &controllerpb.JSONRequest{Json: body})
	})
}

// DeleteImage removes an image.
func (c *Client) DeleteImage(ctx context.Context, id string) (Snapshot, error) {
	return c.nameMutation(ctx, func(ctx context.Context) (*controllerpb.Snapshot, error) {
		return c.rpc.DeleteImage(ctx, &controllerpb.NameRequest{Name: id})
	})
}

// UpsertProfile adds or updates a profile.
func (c *Client) UpsertProfile(ctx context.Context, profile catalog.Profile) (Snapshot, error) {
	return c.jsonMutation(ctx, profile, func(ctx context.Context, body []byte) (*controllerpb.Snapshot, error) {
		return c.rpc.UpsertProfile(ctx, &controllerpb.JSONRequest{Json: body})
	})
}

// DeleteProfile removes a profile.
func (c *Client) DeleteProfile(ctx context.Context, name string) (Snapshot, error) {
	return c.nameMutation(ctx, func(ctx context.Context) (*controllerpb.Snapshot, error) {
		return c.rpc.DeleteProfile(ctx, &controllerpb.NameRequest{Name: name})
	})
}

// UpdateSettings changes mode/maxVms.
func (c *Client) UpdateSettings(ctx context.Context, settings Settings) (Snapshot, error) {
	return c.jsonMutation(ctx, settings, func(ctx context.Context, body []byte) (*controllerpb.Snapshot, error) {
		return c.rpc.UpdateSettings(ctx, &controllerpb.JSONRequest{Json: body})
	})
}

// UpdateGitea changes the Gitea integration settings.
func (c *Client) UpdateGitea(ctx context.Context, update GiteaUpdate) (Snapshot, error) {
	return c.jsonMutation(ctx, update, func(ctx context.Context, body []byte) (*controllerpb.Snapshot, error) {
		return c.rpc.UpdateGitea(ctx, &controllerpb.JSONRequest{Json: body})
	})
}

func (c *Client) nameMutation(ctx context.Context, fn func(context.Context) (*controllerpb.Snapshot, error)) (Snapshot, error) {
	return c.nameMutationTimeout(ctx, 30*time.Second, fn)
}

func (c *Client) nameMutationTimeout(ctx context.Context, timeout time.Duration, fn func(context.Context) (*controllerpb.Snapshot, error)) (Snapshot, error) {
	callCtx, cancel := c.callTimeoutFor(ctx, timeout)
	defer cancel()
	resp, err := fn(callCtx)
	if err != nil {
		return Snapshot{}, err
	}
	return decodeSnapshot(resp)
}

func (c *Client) jsonMutation(ctx context.Context, value any, fn func(context.Context, []byte) (*controllerpb.Snapshot, error)) (Snapshot, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return Snapshot{}, err
	}
	return c.nameMutation(ctx, func(ctx context.Context) (*controllerpb.Snapshot, error) {
		return fn(ctx, body)
	})
}

func decodeSnapshot(resp *controllerpb.Snapshot) (Snapshot, error) {
	if resp == nil {
		return Snapshot{}, fmt.Errorf("empty controller snapshot")
	}
	var snap Snapshot
	if err := json.Unmarshal(resp.Json, &snap); err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}
