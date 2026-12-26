package api

import (
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"calcside/cmd/calcside/internal/auth"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/internal/authz"
	"calcside/internal/types"
)

func (d Deps) registerAuthzRoutes(r *gin.Engine) {
	// Active authorization engine status (Local ReBAC vs SpiceDB) + live health.
	r.GET("/api/v1/authz/status", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		eng := d.Access.Engine()
		healthy := eng.Health(c.Request.Context()) == nil
		rawJSON{http.StatusOK, map[string]any{
			"engine":  eng.Name(),
			"healthy": healthy,
		}}.write(c.Writer)
	})

	// Canonical workspace permission catalog across all 11 domains.
	r.GET("/api/v1/authz/catalog", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		rawJSON{http.StatusOK, map[string]any{
			"permissions": authz.WorkspacePermissionCatalog,
		}}.write(c.Writer)
	})

	// Self-inspection: every workspace member can inspect their own effective permissions.
	r.GET("/api/v1/workspaces/:id/authz/me", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		view, err := d.Access.MyPermissions(c.Request.Context(), actorOf(p), c.Param("id"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, view}.write(c.Writer)
	})

	// Admin per-user permission inspection (requires workspace:manage_grants or self).
	r.GET("/api/v1/workspaces/:id/authz/users/:userId", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		view, err := d.Access.UserPermissions(c.Request.Context(), actorOf(p), c.Param("id"), c.Param("userId"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, view}.write(c.Writer)
	})

	// Batch capability check: single source of truth for Console UI useCan / <Can> guards.
	r.POST("/api/v1/authz/check", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		var body struct {
			Checks []access.CapabilityCheckItem `json:"checks"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		if len(body.Checks) > 100 {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "at most 100 checks per batch")
			return
		}
		results, err := d.Access.BatchCan(c.Request.Context(), actorOf(p), body.Checks)
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{
			"engine":  d.Access.Engine().Name(),
			"results": results,
		}}.write(c.Writer)
	})

	// Owner-only live permission simulator for verifying zero privilege escalation.
	r.POST("/api/v1/workspaces/:id/authz/simulate", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		var body struct {
			SubjectID    string           `json:"subject_id"`
			ResourceType string           `json:"resource_type"`
			ResourceID   string           `json:"resource_id"`
			Permission   authz.Permission `json:"permission"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		allowed, err := d.Access.CheckSubject(c.Request.Context(), actorOf(p), c.Param("id"), body.SubjectID, authz.Resource{
			Type: body.ResourceType,
			ID:   body.ResourceID,
		}, body.Permission)
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{
			"engine":  d.Access.Engine().Name(),
			"allowed": allowed,
		}}.write(c.Writer)
	})

	// Fine-grained Resource Grants CRUD (persisted + mirrored to SpiceDB).
	r.GET("/api/v1/workspaces/:id/grants", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		grants, err := d.Access.ListGrants(c.Request.Context(), actorOf(p), c.Param("id"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{"grants": grants}}.write(c.Writer)
	})

	r.POST("/api/v1/workspaces/:id/grants", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		var body struct {
			ResourceType string `json:"resource_type"`
			ResourceID   string `json:"resource_id"`
			Relation     string `json:"relation"`
			SubjectID    string `json:"subject_id"`
			SubjectEmail string `json:"subject_email"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		g, err := d.Access.Grant(c.Request.Context(), actorOf(p), access.CreateGrantInput{
			WorkspaceID:  c.Param("id"),
			ResourceType: body.ResourceType,
			ResourceID:   body.ResourceID,
			Relation:     body.Relation,
			SubjectID:    body.SubjectID,
			SubjectEmail: body.SubjectEmail,
		})
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusCreated, g}.write(c.Writer)
	})

	r.DELETE("/api/v1/workspaces/:id/grants/:grantId", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if err := d.Access.RevokeGrant(c.Request.Context(), actorOf(p), c.Param("id"), c.Param("grantId")); err != nil {
			fail(err).write(c.Writer)
			return
		}
		c.Status(http.StatusNoContent)
	})

	// Unified per-resource visibility (private by default | workspace | public) & user sharing.
	r.GET("/api/v1/resources/:type/:id/sharing", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		v, err := d.Access.GetResourceSharing(c.Request.Context(), actorOf(p), c.Param("type"), c.Param("id"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, v}.write(c.Writer)
	})

	r.PUT("/api/v1/resources/:type/:id/visibility", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		var body struct {
			Visibility string `json:"visibility"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		v, err := d.Access.SetResourceVisibility(c.Request.Context(), actorOf(p), c.Param("type"), c.Param("id"), body.Visibility)
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, v}.write(c.Writer)
	})

	r.POST("/api/v1/resources/:type/:id/shares", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		var body struct {
			Relation     string `json:"relation"`
			SubjectID    string `json:"subject_id"`
			SubjectEmail string `json:"subject_email"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		g, err := d.Access.ShareResource(c.Request.Context(), actorOf(p), c.Param("type"), c.Param("id"), body.Relation, body.SubjectID, body.SubjectEmail)
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusCreated, g}.write(c.Writer)
	})

	r.DELETE("/api/v1/resources/:type/:id/shares/:grantId", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if err := d.Access.RevokeResourceShare(c.Request.Context(), actorOf(p), c.Param("type"), c.Param("id"), c.Param("grantId")); err != nil {
			fail(err).write(c.Writer)
			return
		}
		c.Status(http.StatusNoContent)
	})
}
