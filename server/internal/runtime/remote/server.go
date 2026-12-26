package remote

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"calcside/internal/runtime"
	"calcside/internal/runtime/remote/gen"
	"calcside/internal/telemetry"
)

// NewHandler serves the runtime contract over authenticated HTTP, with
// routes generated from api/worker.openapi.yaml. It owns no placement
// or persistence knowledge — it authenticates the caller node and
// delegates to the Runtime it wraps (typically *instance.Manager),
// which re-checks owner and epoch itself.
//
// key is the shared API↔worker secret; an empty key rejects every
// request — a worker without it is unreachable, not open.
func NewHandler(rt runtime.Runtime, key []byte) http.Handler {
	r := gin.New()
	r.Use(gin.Recovery(), traceExtractMiddleware(), AuthMiddleware(key))
	gen.RegisterHandlers(r, gen.NewStrictHandlerWithOptions(strict{rt: rt},
		nil,
		gen.StrictGinServerOptions{
			RequestErrorHandlerFunc: func(ctx *gin.Context, err error) {
				// Binding diagnostics can echo request payloads; emit a
				// generic message for every worker request.
				writeErrStatus(ctx, http.StatusBadRequest, "bad_spec", "request body invalid")
			},
			HandlerErrorFunc: func(ctx *gin.Context, err error) {
				writeErr(ctx, err)
			},
		}))
	return r
}

// AuthMiddleware is the gin middleware enforcing the shared-key HMAC
// scheme on every route behind it. The body is read for the signature
// and then restored so binding still sees it. Exported so the API tier
// can protect the endpoints it serves back to workers with the same
// scheme.
func AuthMiddleware(key []byte) gin.HandlerFunc {
	return func(c *gin.Context) {
		if len(key) == 0 {
			writeErrStatus(c, http.StatusForbidden, "internal", "node auth not configured")
			c.Abort()
			return
		}
		// Prepare bundles may carry up to 8MiB of assets (~12MiB
		// base64); every other route stays at 4MiB. The +1 read detects
		// oversize before binding or signature work ever sees a
		// truncated body.
		limit := int64(4 << 20)
		if c.Request.URL.Path == "/runtime/v1/prepare" {
			limit = 16 << 20
		}
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, limit+1))
		if err != nil {
			writeErrStatus(c, http.StatusBadRequest, "internal", "read body")
			c.Abort()
			return
		}
		if int64(len(body)) > limit {
			writeErrStatus(c, http.StatusRequestEntityTooLarge, "internal", "request body too large")
			c.Abort()
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		if err := VerifyRequest(key, c.Request, body, time.Now()); err != nil {
			writeErrStatus(c, http.StatusUnauthorized, "internal", err.Error())
			c.Abort()
			return
		}
		c.Set("caller_node", c.Request.Header.Get(headerNode))
		c.Next()
	}
}

// strict adapts runtime.Runtime onto the generated strict interface.
// Generated body types are aliases of the contract types, so adaptation
// is a pass-through plus error-envelope mapping.
type strict struct {
	rt runtime.Runtime
}

var _ gen.StrictServerInterface = strict{}

func requestContext(ctx context.Context) context.Context {
	if c, ok := ctx.(*gin.Context); ok {
		return c.Request.Context()
	}
	return ctx
}

func envelope(err error) gen.ErrorEnvelope {
	var e gen.ErrorEnvelope
	e.Error.Kind = gen.ErrorEnvelopeErrorKind(kindOf(err))
	e.Error.Message = err.Error()
	return e
}

func traceExtractMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := otel.GetTextMapPropagator().Extract(c.Request.Context(), propagation.HeaderCarrier(c.Request.Header))
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

func (s strict) RuntimeCreate(ctx context.Context, req gen.RuntimeCreateRequestObject) (gen.RuntimeCreateResponseObject, error) {
	rctx, span := telemetry.Tracer().Start(requestContext(ctx), "calcside.worker.create",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("calcside.instance.id", req.Body.InstanceID)),
	)
	defer span.End()
	resp, err := s.rt.Create(rctx, req.Body)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return gen.RuntimeCreatedefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimeCreate200JSONResponse(*resp), nil
}

func (s strict) RuntimeExec(ctx context.Context, req gen.RuntimeExecRequestObject) (gen.RuntimeExecResponseObject, error) {
	rctx, span := telemetry.Tracer().Start(requestContext(ctx), "calcside.worker.exec",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(
			attribute.String("calcside.instance.id", req.Body.InstanceID),
			attribute.String("calcside.section.name", req.Body.SourceName),
			attribute.String("calcside.section.exec_id", req.Body.ExecID),
		),
	)
	defer span.End()
	resp, err := s.rt.Exec(rctx, req.Body)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return gen.RuntimeExecdefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	if resp != nil {
		span.SetAttributes(
			attribute.Int64("calcside.section.duration_ms", resp.Result.DurationMs),
			attribute.Int64("calcside.section.steps", int64(resp.Result.Steps)),
		)
		if resp.Result.Error != nil {
			span.SetStatus(codes.Error, resp.Result.Error.Message)
		}
	}
	return gen.RuntimeExec200JSONResponse(*resp), nil
}

func (s strict) RuntimeKeepalive(ctx context.Context, req gen.RuntimeKeepaliveRequestObject) (gen.RuntimeKeepaliveResponseObject, error) {
	resp, err := s.rt.Keepalive(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimeKeepalivedefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimeKeepalive200JSONResponse(*resp), nil
}

func (s strict) RuntimeDelete(ctx context.Context, req gen.RuntimeDeleteRequestObject) (gen.RuntimeDeleteResponseObject, error) {
	resp, err := s.rt.Delete(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimeDeletedefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimeDelete200JSONResponse(*resp), nil
}

func (s strict) RuntimeBrowse(ctx context.Context, req gen.RuntimeBrowseRequestObject) (gen.RuntimeBrowseResponseObject, error) {
	resp, err := s.rt.Browse(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimeBrowsedefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimeBrowse200JSONResponse(*resp), nil
}

func (s strict) RuntimeWrite(ctx context.Context, req gen.RuntimeWriteRequestObject) (gen.RuntimeWriteResponseObject, error) {
	resp, err := s.rt.Write(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimeWritedefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimeWrite200JSONResponse(*resp), nil
}

func (s strict) RuntimePrompt(ctx context.Context, req gen.RuntimePromptRequestObject) (gen.RuntimePromptResponseObject, error) {
	resp, err := s.rt.Prompt(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimePromptdefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimePrompt200JSONResponse(*resp), nil
}

func (s strict) RuntimePrepare(ctx context.Context, req gen.RuntimePrepareRequestObject) (gen.RuntimePrepareResponseObject, error) {
	resp, err := s.rt.Prepare(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimePreparedefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimePrepare200JSONResponse(*resp), nil
}

func (s strict) RuntimeInvoke(ctx context.Context, req gen.RuntimeInvokeRequestObject) (gen.RuntimeInvokeResponseObject, error) {
	if acceptsNDJSON(ctx) {
		return &invokeStreamResponse{rt: s.rt, ctx: requestContext(ctx), req: req.Body}, nil
	}
	resp, err := s.rt.Invoke(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimeInvokedefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimeInvoke200JSONResponse(*resp), nil
}

func (s strict) RuntimeInspect(ctx context.Context, req gen.RuntimeInspectRequestObject) (gen.RuntimeInspectResponseObject, error) {
	resp, err := s.rt.Inspect(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimeInspectdefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimeInspect200JSONResponse(*resp), nil
}

func writeErr(c *gin.Context, err error) {
	writeErrStatus(c, statusOf(err), kindOf(err), err.Error())
}

func writeErrStatus(c *gin.Context, status int, kind, msg string) {
	if status >= 500 {
		slog.Warn("runtime request failed", "err", msg)
	}
	c.JSON(status, envelopeFor(kind, msg))
}

func envelopeFor(kind, msg string) gen.ErrorEnvelope {
	var e gen.ErrorEnvelope
	e.Error.Kind = gen.ErrorEnvelopeErrorKind(kind)
	e.Error.Message = msg
	return e
}

func (s strict) RuntimeExport(ctx context.Context, req gen.RuntimeExportRequestObject) (gen.RuntimeExportResponseObject, error) {
	resp, err := s.rt.Export(requestContext(ctx), req.Body)
	if err != nil {
		return gen.RuntimeExportdefaultJSONResponse{Body: envelope(err), StatusCode: statusOf(err)}, nil
	}
	return gen.RuntimeExport200JSONResponse(*resp), nil
}
