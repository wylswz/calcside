package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"calcside/cmd/calcside/internal/auth"
	triggersvc "calcside/cmd/calcside/internal/service/trigger"
	"calcside/internal/types"
)

func (d Deps) publicOriginFor(r *http.Request) string {
	if origin := strings.TrimRight(d.ConsoleOrigin, "/"); origin != "" {
		return origin
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func (d Deps) registerTriggerRoutes(r *gin.Engine) {
	// Authenticated trigger management routes.
	r.GET("/api/v1/applications/:id/triggers", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Trigger == nil {
			rawJSON{http.StatusOK, map[string]any{"triggers": []any{}}}.write(c.Writer)
			return
		}
		rows, err := d.Trigger.List(c.Request.Context(), actorOf(p), c.Param("id"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		origin := d.publicOriginFor(c.Request)
		out := make([]map[string]any, 0, len(rows))
		for _, tr := range rows {
			item := map[string]any{"trigger": tr}
			if tr.Mode == triggersvc.ModeWebhook {
				item["webhook_url"] = origin + "/api/v1/triggers/webhooks/" + tr.ID
			}
			out = append(out, item)
		}
		rawJSON{http.StatusOK, map[string]any{"triggers": out}}.write(c.Writer)
	})

	r.POST("/api/v1/applications/:id/triggers", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Trigger == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "triggers unavailable")
			return
		}
		var body struct {
			Name         string          `json:"name"`
			Provider     string          `json:"provider"`
			Mode         string          `json:"mode"`
			Handler      string          `json:"handler"`
			ConnectionID string          `json:"connection_id"`
			Config       json.RawMessage `json:"config"`
			Enabled      *bool           `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(c.Request.Body, 256<<10)).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		res, err := d.Trigger.Create(c.Request.Context(), actorOf(p), c.Param("id"), d.publicOriginFor(c.Request), triggersvc.CreateRequest{
			Name:         body.Name,
			Provider:     body.Provider,
			Mode:         body.Mode,
			Handler:      body.Handler,
			ConnectionID: body.ConnectionID,
			Config:       body.Config,
			Enabled:      body.Enabled,
		})
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusCreated, res}.write(c.Writer)
	})

	r.PUT("/api/v1/triggers/:id", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Trigger == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "triggers unavailable")
			return
		}
		var body struct {
			Name         *string         `json:"name"`
			Handler      *string         `json:"handler"`
			ConnectionID *string         `json:"connection_id"`
			Config       json.RawMessage `json:"config"`
			Enabled      *bool           `json:"enabled"`
		}
		if err := json.NewDecoder(io.LimitReader(c.Request.Body, 256<<10)).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		tr, err := d.Trigger.Update(c.Request.Context(), actorOf(p), c.Param("id"), triggersvc.UpdateRequest{
			Name:         body.Name,
			Handler:      body.Handler,
			ConnectionID: body.ConnectionID,
			Config:       body.Config,
			Enabled:      body.Enabled,
		})
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{"trigger": tr}}.write(c.Writer)
	})

	r.DELETE("/api/v1/triggers/:id", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Trigger == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "triggers unavailable")
			return
		}
		if err := d.Trigger.Delete(c.Request.Context(), actorOf(p), c.Param("id")); err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{"ok": true}}.write(c.Writer)
	})

	r.GET("/api/v1/triggers/:id/deliveries", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Trigger == nil {
			rawJSON{http.StatusOK, map[string]any{"deliveries": []any{}}}.write(c.Writer)
			return
		}
		rows, err := d.Trigger.ListDeliveries(c.Request.Context(), actorOf(p), c.Param("id"), 50)
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{"deliveries": rows}}.write(c.Writer)
	})

	// Public signed webhook ingress (POST + GET for verification challenges).
	webhookHandler := func(c *gin.Context) {
		if d.Trigger == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "triggers unavailable")
			return
		}
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBodyBytes+1))
		if err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "failed to read webhook body")
			return
		}
		if len(body) > maxBodyBytes {
			writeErr(c.Writer, http.StatusRequestEntityTooLarge, types.ErrCodeTooLarge, "webhook payload too large")
			return
		}
		res, err := d.Trigger.HandleWebhook(c.Request.Context(), c.Param("id"), c.Request.Header, body)
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		if len(res.ChallengeBody) > 0 {
			ct := res.ChallengeContentType
			if ct == "" {
				ct = "application/json"
			}
			c.Data(http.StatusOK, ct, res.ChallengeBody)
			return
		}
		rawJSON{http.StatusOK, res}.write(c.Writer)
	}
	r.POST("/api/v1/triggers/webhooks/:id", webhookHandler)
	r.GET("/api/v1/triggers/webhooks/:id", webhookHandler)
}
