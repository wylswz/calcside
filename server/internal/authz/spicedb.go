package authz

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// SpiceDBEngine implements Engine against a live SpiceDB HTTP API v1
// gateway (authzed/spicedb --http-enabled). All checks fail closed on
// network or server errors.
type SpiceDBEngine struct {
	endpoint string
	token    string
	client   *http.Client
}

// NewSpiceDBEngine constructs a SpiceDB HTTP v1 client and optionally
// bootstraps Calcside's embedded schema.zed.
func NewSpiceDBEngine(ctx context.Context, cfg Config) (*SpiceDBEngine, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	e := &SpiceDBEngine{
		endpoint: cfg.SpiceDBEndpoint,
		token:    cfg.SpiceDBToken,
		client:   &http.Client{Timeout: cfg.SpiceDBTimeout},
	}
	if cfg.BootstrapSchema {
		if err := e.WriteSchema(ctx, SchemaZed); err != nil {
			return nil, fmt.Errorf("spicedb bootstrap schema: %w", err)
		}
	}
	return e, nil
}

func (e *SpiceDBEngine) Name() string { return "spicedb" }
func (e *SpiceDBEngine) Close() error { return nil }

func (e *SpiceDBEngine) doJSON(ctx context.Context, method, path string, reqBody, respBody any) error {
	var body io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.endpoint+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("spicedb %s %s: status %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if respBody != nil {
		return json.NewDecoder(resp.Body).Decode(respBody)
	}
	return nil
}

// WriteSchema writes the Zanzibar schema to SpiceDB via /v1/schema/write.
func (e *SpiceDBEngine) WriteSchema(ctx context.Context, schema string) error {
	return e.doJSON(ctx, http.MethodPost, "/v1/schema/write", map[string]any{
		"schema": schema,
	}, nil)
}

type spicedbObjectRef struct {
	ObjectType string `json:"objectType"`
	ObjectID   string `json:"objectId"`
}

type spicedbSubjectRef struct {
	Object spicedbObjectRef `json:"object"`
}

func (e *SpiceDBEngine) Check(ctx context.Context, req CheckRequest) (bool, error) {
	payload := map[string]any{
		"consistency": map[string]any{"fullyConsistent": true},
		"resource":    spicedbObjectRef{ObjectType: req.Resource.Type, ObjectID: req.Resource.ID},
		"permission":  string(req.Permission),
		"subject":     spicedbSubjectRef{Object: spicedbObjectRef{ObjectType: req.Subject.Type, ObjectID: req.Subject.ID}},
	}
	var out struct {
		Permissionship string `json:"permissionship"`
	}
	if err := e.doJSON(ctx, http.MethodPost, "/v1/permissions/check", payload, &out); err != nil {
		return false, err
	}
	return out.Permissionship == "PERMISSIONSHIP_HAS_PERMISSION", nil
}

func (e *SpiceDBEngine) BatchCheck(ctx context.Context, reqs []CheckRequest) ([]bool, error) {
	if len(reqs) == 0 {
		return []bool{}, nil
	}
	items := make([]map[string]any, len(reqs))
	for i, r := range reqs {
		items[i] = map[string]any{
			"resource":   spicedbObjectRef{ObjectType: r.Resource.Type, ObjectID: r.Resource.ID},
			"permission": string(r.Permission),
			"subject":    spicedbSubjectRef{Object: spicedbObjectRef{ObjectType: r.Subject.Type, ObjectID: r.Subject.ID}},
		}
	}
	payload := map[string]any{
		"consistency": map[string]any{"fullyConsistent": true},
		"items":       items,
	}
	var out struct {
		Pairs []struct {
			Item struct {
				Permissionship string `json:"permissionship"`
			} `json:"item"`
		} `json:"pairs"`
	}
	if err := e.doJSON(ctx, http.MethodPost, "/v1/permissions/checkbulk", payload, &out); err != nil {
		return nil, err
	}
	if len(out.Pairs) != len(reqs) {
		return nil, fmt.Errorf("spicedb checkbulk: expected %d pairs, got %d", len(reqs), len(out.Pairs))
	}
	res := make([]bool, len(reqs))
	for i, p := range out.Pairs {
		res[i] = p.Item.Permissionship == "PERMISSIONSHIP_HAS_PERMISSION"
	}
	return res, nil
}

func (e *SpiceDBEngine) WriteRelationships(ctx context.Context, updates []RelationshipUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	wire := make([]map[string]any, len(updates))
	for i, u := range updates {
		op := string(u.Op)
		if op == "" {
			op = string(OpTouch)
		}
		wire[i] = map[string]any{
			"operation": op,
			"relationship": map[string]any{
				"resource": spicedbObjectRef{
					ObjectType: u.Relationship.Resource.Type,
					ObjectID:   u.Relationship.Resource.ID,
				},
				"relation": u.Relationship.Relation,
				"subject": spicedbSubjectRef{
					Object: spicedbObjectRef{
						ObjectType: u.Relationship.Subject.Type,
						ObjectID:   u.Relationship.Subject.ID,
					},
				},
			},
		}
	}
	return e.doJSON(ctx, http.MethodPost, "/v1/relationships/write", map[string]any{
		"updates": wire,
	}, nil)
}

func (e *SpiceDBEngine) LookupResources(ctx context.Context, subject Subject, perm Permission, resourceType string) ([]string, error) {
	payload := map[string]any{
		"consistency":        map[string]any{"fullyConsistent": true},
		"resourceObjectType": resourceType,
		"permission":         string(perm),
		"subject":            spicedbSubjectRef{Object: spicedbObjectRef{ObjectType: subject.Type, ObjectID: subject.ID}},
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint+"/v1/permissions/resources", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("spicedb lookup resources: status %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	// SpiceDB HTTP gateway streams newline-delimited JSON envelopes: {"result":{"resourceObjectId":"..."}}
	var ids []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var env struct {
			Result struct {
				ResourceObjectID string `json:"resourceObjectId"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(line), &env); err == nil && env.Result.ResourceObjectID != "" {
			ids = append(ids, env.Result.ResourceObjectID)
		}
	}
	return ids, sc.Err()
}

func (e *SpiceDBEngine) Health(ctx context.Context) error {
	return e.doJSON(ctx, http.MethodGet, "/healthz", nil, nil)
}
