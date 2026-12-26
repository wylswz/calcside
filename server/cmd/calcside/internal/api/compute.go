package api

import (
	"encoding/json"
	"net/http"

	"github.com/gin-gonic/gin"

	"calcside/cmd/calcside/internal/auth"
	computesvc "calcside/cmd/calcside/internal/service/compute"
	"calcside/internal/store"
	"calcside/internal/types"
)

func (d Deps) registerComputeRoutes(r *gin.Engine) {
	// Engine profile catalog (standardized compute sizes XS..XL).
	r.GET("/api/v1/engine-profiles", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			rawJSON{http.StatusOK, map[string]any{"profiles": []any{}}}.write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{"profiles": d.Compute.Profiles()}}.write(c.Writer)
	})

	// Workspace Environments CRUD.
	r.GET("/api/v1/workspaces/:id/environments", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			rawJSON{http.StatusOK, map[string]any{"environments": []any{}}}.write(c.Writer)
			return
		}
		envs, err := d.Compute.ListEnvironments(c.Request.Context(), actorOf(p), c.Param("id"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{"environments": envs}}.write(c.Writer)
	})

	r.POST("/api/v1/workspaces/:id/environments", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "compute service not configured")
			return
		}
		var body struct {
			Name               string            `json:"name"`
			Kind               string            `json:"kind"`
			Description        string            `json:"description"`
			EnvVars            map[string]string `json:"env_vars"`
			ConnectionBindings map[string]string `json:"connection_bindings"`
			Policies           []string          `json:"policies"`
			AllowedEngineSizes []string          `json:"allowed_engine_sizes"`
			DefaultEngineSize  string            `json:"default_engine_size"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		env, err := d.Compute.CreateEnvironment(c.Request.Context(), actorOf(p), computesvc.CreateEnvironmentInput{
			WorkspaceID:        c.Param("id"),
			Name:               body.Name,
			Kind:               store.EnvironmentKind(body.Kind),
			Description:        body.Description,
			EnvVars:            body.EnvVars,
			ConnectionBindings: body.ConnectionBindings,
			Policies:           body.Policies,
			AllowedEngineSizes: body.AllowedEngineSizes,
			DefaultEngineSize:  body.DefaultEngineSize,
		})
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusCreated, env}.write(c.Writer)
	})

	r.PATCH("/api/v1/environments/:id", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "compute service not configured")
			return
		}
		var body struct {
			Name               *string           `json:"name"`
			Kind               *string           `json:"kind"`
			Description        *string           `json:"description"`
			EnvVars            map[string]string `json:"env_vars"`
			ConnectionBindings map[string]string `json:"connection_bindings"`
			Policies           []string          `json:"policies"`
			AllowedEngineSizes []string          `json:"allowed_engine_sizes"`
			DefaultEngineSize  *string           `json:"default_engine_size"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		var kindPtr *store.EnvironmentKind
		if body.Kind != nil {
			k := store.EnvironmentKind(*body.Kind)
			kindPtr = &k
		}
		env, err := d.Compute.UpdateEnvironment(c.Request.Context(), actorOf(p), c.Param("id"), computesvc.UpdateEnvironmentInput{
			Name:               body.Name,
			Kind:               kindPtr,
			Description:        body.Description,
			EnvVars:            body.EnvVars,
			ConnectionBindings: body.ConnectionBindings,
			Policies:           body.Policies,
			AllowedEngineSizes: body.AllowedEngineSizes,
			DefaultEngineSize:  body.DefaultEngineSize,
		})
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, env}.write(c.Writer)
	})

	r.DELETE("/api/v1/environments/:id", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "compute service not configured")
			return
		}
		if err := d.Compute.DeleteEnvironment(c.Request.Context(), actorOf(p), c.Param("id")); err != nil {
			fail(err).write(c.Writer)
			return
		}
		c.Status(http.StatusNoContent)
	})

	// Workspace Quota & live compute utilization.
	r.GET("/api/v1/workspaces/:id/quota", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "compute service not configured")
			return
		}
		qs, err := d.Compute.GetQuota(c.Request.Context(), actorOf(p), c.Param("id"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, qs}.write(c.Writer)
	})

	r.PUT("/api/v1/workspaces/:id/quota", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "compute service not configured")
			return
		}
		var body struct {
			MaxEngineUnits int `json:"max_engine_units"`
			MaxDeployments int `json:"max_deployments"`
			MaxInstances   int `json:"max_instances"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		qs, err := d.Compute.UpdateQuota(c.Request.Context(), actorOf(p), c.Param("id"), computesvc.UpdateQuotaInput{
			MaxEngineUnits: body.MaxEngineUnits,
			MaxDeployments: body.MaxDeployments,
			MaxInstances:   body.MaxInstances,
		})
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, qs}.write(c.Writer)
	})

	// Application Deployments (Release × Environment × Engine Size).
	r.GET("/api/v1/applications/:id/deployments", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			rawJSON{http.StatusOK, map[string]any{"deployments": []any{}}}.write(c.Writer)
			return
		}
		deps, err := d.Compute.ListDeployments(c.Request.Context(), actorOf(p), c.Param("id"))
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusOK, map[string]any{"deployments": deps}}.write(c.Writer)
	})

	r.POST("/api/v1/applications/:id/deployments", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "compute service not configured")
			return
		}
		var body struct {
			EnvironmentID string `json:"environment_id"`
			EngineSize    string `json:"engine_size"`
			ReleaseID     string `json:"release_id"`
		}
		if err := json.NewDecoder(c.Request.Body).Decode(&body); err != nil {
			writeErr(c.Writer, http.StatusBadRequest, types.ErrCodeBadRequest, "invalid JSON body")
			return
		}
		dep, err := d.Compute.Deploy(c.Request.Context(), actorOf(p), c.Param("id"), computesvc.DeployInput{
			EnvironmentID: body.EnvironmentID,
			EngineSize:    body.EngineSize,
			ReleaseID:     body.ReleaseID,
		})
		if err != nil {
			fail(err).write(c.Writer)
			return
		}
		rawJSON{http.StatusCreated, dep}.write(c.Writer)
	})

	r.DELETE("/api/v1/applications/:id/deployments/:depId", d.authMiddleware(), func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			writeErr(c.Writer, http.StatusUnauthorized, types.ErrCodeUnauthorized, "authentication required")
			return
		}
		if d.Compute == nil {
			writeErr(c.Writer, http.StatusServiceUnavailable, types.ErrCodeInternal, "compute service not configured")
			return
		}
		if err := d.Compute.DeleteDeployment(c.Request.Context(), actorOf(p), c.Param("id"), c.Param("depId")); err != nil {
			fail(err).write(c.Writer)
			return
		}
		c.Status(http.StatusNoContent)
	})
}
