package worker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"calcside/internal/placement"
	"calcside/internal/runtime"
	"calcside/internal/runtime/remote"
)

// Picker chooses a node for a fresh deployment. The API's scheduler
// owns this decision; routing existing work stays in the router.
type Picker interface {
	Pick(ctx context.Context) (placement.NodeRef, error)
}

// Client is a runtime.Runtime that forwards each operation to the node
// owning the instance. The wire is remote.Direct — the same signed
// protocol the supervisor speaks to instance children — so this file
// holds only the contract's per-method semantics: routing lives in the
// router, retry rules live here.
//
// Retry semantics follow the contract: only Keepalive, Browse, Prompt,
// Inspect and Export re-resolve and retry once on a stale route;
// Create, Exec, Delete, Prepare and Invoke carry external side effects
// and fail through.
type Client struct {
	// Key is the shared API↔worker HMAC secret. Required.
	Key []byte
	// NodeID identifies this API node in request signatures.
	NodeID string
	// Picker chooses the node for a fresh deployment.
	Picker Picker
	// Nodes lists live workers; used to map a bound node_id to its
	// address and to resolve routes at runtime.
	Nodes func(ctx context.Context) ([]placement.NodeRef, error)
	// Resolve returns the authoritative binding for an instance —
	// typically the node_id/lease_epoch columns on its row. Used on
	// route-cache misses and to re-resolve after invalidation.
	Resolve func(ctx context.Context, instanceID string) (*placement.Binding, error)
	HTTP    *http.Client

	router *router
}

var _ runtime.Runtime = (*Client)(nil)

func NewClient(key []byte, nodeID string, picker Picker, nodes func(context.Context) ([]placement.NodeRef, error), resolve func(context.Context, string) (*placement.Binding, error)) *Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	c := &Client{
		Key: key, NodeID: nodeID, Picker: picker, Nodes: nodes, Resolve: resolve,
		HTTP: &http.Client{
			Transport: transport,
			Timeout:   5*time.Minute + 30*time.Second,
		},
	}
	c.router = &router{
		picker:  picker,
		nodes:   func(ctx context.Context) ([]placement.NodeRef, error) { return c.Nodes(ctx) },
		resolve: func(ctx context.Context, id string) (*placement.Binding, error) { return c.Resolve(ctx, id) },
		http:    func() *http.Client { return c.HTTP },
		sign:    func() ([]byte, string) { return c.Key, c.NodeID },
		routes:  map[string]routeEnt{},
		directs: map[string]*remote.Direct{},
	}
	return c
}

func (c *Client) Create(ctx context.Context, req *runtime.CreateRequest) (*runtime.CreateResponse, error) {
	node, d, err := c.router.pick(ctx)
	if err != nil {
		return nil, err
	}
	// A fresh binding starts at epoch 1; a rebind (e.g. lost-instance
	// restoration) supplies a higher epoch and it is honored.
	if req.Epoch == 0 {
		req.Epoch = 1
	}
	out, err := d.Create(ctx, req)
	if err != nil {
		return nil, sanitizeTransportErr(ctx, err)
	}
	out.NodeID, out.Epoch = node.NodeID, req.Epoch
	c.router.bind(req.InstanceID, node.NodeID, node.Addr)
	return out, nil
}

func (c *Client) Exec(ctx context.Context, req *runtime.ExecRequest) (*runtime.ExecResponse, error) {
	d, err := c.router.routed(ctx, req.InstanceID)
	if err != nil {
		return nil, sanitizeTransportErr(ctx, err)
	}
	out, err := d.Exec(ctx, req)
	if err != nil {
		c.dropIfDead(req.InstanceID, err)
		return nil, sanitizeTransportErr(ctx, err)
	}
	return out, nil
}

func (c *Client) Keepalive(ctx context.Context, req *runtime.KeepaliveRequest) (*runtime.KeepaliveResponse, error) {
	return retryOnStaleRoute(c, ctx, req.InstanceID, func() (*runtime.KeepaliveResponse, error) {
		d, err := c.router.routed(ctx, req.InstanceID)
		if err != nil {
			return nil, err
		}
		return d.Keepalive(ctx, req)
	})
}

func (c *Client) Delete(ctx context.Context, req *runtime.DeleteRequest) (*runtime.DeleteResponse, error) {
	d, err := c.router.routed(ctx, req.InstanceID)
	if err != nil {
		return nil, sanitizeTransportErr(ctx, err)
	}
	out, err := d.Delete(ctx, req)
	// Owner/epoch rejections leave the instance alive; anything the
	// node accepted (or no longer knows, or a dead worker route) drops the route.
	if err == nil || isDeadRouteError(err) {
		c.router.drop(req.InstanceID)
	}
	return out, sanitizeTransportErr(ctx, err)
}

func (c *Client) Browse(ctx context.Context, req *runtime.BrowseRequest) (*runtime.BrowseResponse, error) {
	return retryOnStaleRoute(c, ctx, req.InstanceID, func() (*runtime.BrowseResponse, error) {
		d, err := c.router.routed(ctx, req.InstanceID)
		if err != nil {
			return nil, err
		}
		return d.Browse(ctx, req)
	})
}

// Write forwards an upload to the owning node. It mutates instance
// state, so it never retries transparently — a lost answer leaves an
// uncertain outcome, same as exec.
func (c *Client) Write(ctx context.Context, req *runtime.WriteRequest) (*runtime.WriteResponse, error) {
	d, err := c.router.routed(ctx, req.InstanceID)
	if err != nil {
		return nil, sanitizeTransportErr(ctx, err)
	}
	out, err := d.Write(ctx, req)
	if err != nil {
		c.dropIfDead(req.InstanceID, err)
		return nil, sanitizeTransportErr(ctx, err)
	}
	return out, nil
}

func (c *Client) Prompt(ctx context.Context, req *runtime.PromptRequest) (*runtime.PromptResponse, error) {
	return retryOnStaleRoute(c, ctx, req.InstanceID, func() (*runtime.PromptResponse, error) {
		d, err := c.router.routed(ctx, req.InstanceID)
		if err != nil {
			return nil, err
		}
		return d.Prompt(ctx, req)
	})
}

func (c *Client) Inspect(ctx context.Context, req *runtime.InspectRequest) (*runtime.InspectResponse, error) {
	return retryOnStaleRoute(c, ctx, req.InstanceID, func() (*runtime.InspectResponse, error) {
		d, err := c.router.routed(ctx, req.InstanceID)
		if err != nil {
			return nil, err
		}
		return d.Inspect(ctx, req)
	})
}

func (c *Client) Export(ctx context.Context, req *runtime.ExportRequest) (*runtime.ExportResponse, error) {
	return retryOnStaleRoute(c, ctx, req.InstanceID, func() (*runtime.ExportResponse, error) {
		d, err := c.router.routed(ctx, req.InstanceID)
		if err != nil {
			return nil, err
		}
		return d.Export(ctx, req)
	})
}

// retryOnStaleRoute runs fn once; a stale binding, vanished instance, or
// dead worker transport invalidates the cached route and earns one fresh
// resolution. Only side-effect-free methods use it.
func retryOnStaleRoute[Resp any](c *Client, ctx context.Context, instanceID string, fn func() (*Resp, error)) (*Resp, error) {
	resp, err := fn()
	if err != nil && isDeadRouteError(err) {
		c.router.drop(instanceID)
		resp, err = fn()
	}
	return resp, sanitizeTransportErr(ctx, err)
}

// isDeadRouteError reports whether err proves the cached worker route is
// dead or stale: stale epoch, vanished instance, refused/reset connection,
// dial failure, or unexpected EOF from a crashed worker.
func isDeadRouteError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, runtime.ErrStaleEpoch) || errors.Is(err, runtime.ErrNotFound) {
		return true
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if urlErr.Timeout() {
			return false
		}
		if errors.Is(urlErr.Err, io.EOF) || errors.Is(urlErr.Err, io.ErrUnexpectedEOF) {
			return true
		}
		msg := strings.ToLower(urlErr.Err.Error())
		if strings.Contains(msg, "connection refused") || strings.Contains(msg, "connection reset") || strings.Contains(msg, "no such host") {
			return true
		}
	}
	return false
}

// sanitizeTransportErr strips internal worker host:port and dial details from
// raw transport failures and classifies dead routes as runtime.ErrNotFound so
// notebook lost/restore recovery triggers cleanly.
func sanitizeTransportErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	var rerr *runtime.Error
	if errors.As(err, &rerr) {
		return err
	}
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return err
	}
	if isDeadRouteError(err) {
		return runtime.Errf(runtime.ErrNotFound, "execution node unavailable")
	}
	return runtime.Errf(runtime.ErrNotRunning, "execution node request failed")
}

// dropIfDead invalidates the cached route when the binding or worker route
// died (stale epoch, unknown instance, or connection refusal/reset/EOF).
func (c *Client) dropIfDead(instanceID string, err error) {
	if isDeadRouteError(err) {
		c.router.drop(instanceID)
	}
}
