package authz

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSpiceDBEngineHTTPProtocolAndFailClosed(t *testing.T) {
	var mu sync.Mutex
	var schemaWritten string
	tuples := map[string]bool{}
	var failChecks bool

	key := func(rt, rid, rel, st, sid string) string {
		return rt + ":" + rid + "#" + rel + "@" + st + ":" + sid
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sdb_test_token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/healthz":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/schema/write":
			var body struct {
				Schema string `json:"schema"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			schemaWritten = body.Schema
			mu.Unlock()
			_, _ = w.Write([]byte(`{"writtenAt":{"token":"t1"}}`))
		case "/v1/relationships/write":
			var body struct {
				Updates []struct {
					Operation    string `json:"operation"`
					Relationship struct {
						Resource spicedbObjectRef  `json:"resource"`
						Relation string            `json:"relation"`
						Subject  spicedbSubjectRef `json:"subject"`
					} `json:"relationship"`
				} `json:"updates"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			for _, u := range body.Updates {
				k := key(u.Relationship.Resource.ObjectType, u.Relationship.Resource.ObjectID, u.Relationship.Relation, u.Relationship.Subject.Object.ObjectType, u.Relationship.Subject.Object.ObjectID)
				if u.Operation == string(OpDelete) {
					delete(tuples, k)
				} else {
					tuples[k] = true
				}
			}
			mu.Unlock()
			_, _ = w.Write([]byte(`{"writtenAt":{"token":"t2"}}`))
		case "/v1/permissions/check":
			mu.Lock()
			fc := failChecks
			mu.Unlock()
			if fc {
				http.Error(w, "spicedb unavailable", http.StatusServiceUnavailable)
				return
			}
			var body struct {
				Resource   spicedbObjectRef  `json:"resource"`
				Permission string            `json:"permission"`
				Subject    spicedbSubjectRef `json:"subject"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			has := tuples[key(body.Resource.ObjectType, body.Resource.ObjectID, "app_invoker", body.Subject.Object.ObjectType, body.Subject.Object.ObjectID)] &&
				(body.Permission == "invoke" || body.Permission == "view")
			mu.Unlock()
			ps := "PERMISSIONSHIP_NO_PERMISSION"
			if has {
				ps = "PERMISSIONSHIP_HAS_PERMISSION"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"permissionship": ps})
		case "/v1/permissions/checkbulk":
			var body struct {
				Items []struct {
					Resource   spicedbObjectRef  `json:"resource"`
					Permission string            `json:"permission"`
					Subject    spicedbSubjectRef `json:"subject"`
				} `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			pairs := make([]map[string]any, len(body.Items))
			mu.Lock()
			for i, it := range body.Items {
				has := tuples[key(it.Resource.ObjectType, it.Resource.ObjectID, "app_invoker", it.Subject.Object.ObjectType, it.Subject.Object.ObjectID)] &&
					(it.Permission == "invoke" || it.Permission == "view")
				ps := "PERMISSIONSHIP_NO_PERMISSION"
				if has {
					ps = "PERMISSIONSHIP_HAS_PERMISSION"
				}
				pairs[i] = map[string]any{"item": map[string]any{"permissionship": ps}}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"pairs": pairs})
		case "/v1/permissions/resources":
			_, _ = w.Write([]byte("{\"result\":{\"resourceObjectId\":\"app_1\"}}\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	eng, err := NewSpiceDBEngine(ctx, Config{
		Engine:          "spicedb",
		SpiceDBEndpoint: srv.URL,
		SpiceDBToken:    "sdb_test_token",
		SpiceDBTimeout:  2 * time.Second,
		BootstrapSchema: true,
	})
	if err != nil {
		t.Fatalf("NewSpiceDBEngine: %v", err)
	}
	if eng.Name() != "spicedb" {
		t.Fatalf("expected name spicedb, got %s", eng.Name())
	}
	if !strings.Contains(schemaWritten, "definition application") {
		t.Fatalf("expected schema.zed to be bootstrapped on startup")
	}
	if err := eng.Health(ctx); err != nil {
		t.Fatalf("Health: %v", err)
	}

	// Touch tuple: application:app_1#app_invoker@user:usr_alice
	if err := eng.WriteRelationships(ctx, []RelationshipUpdate{{
		Op: OpTouch,
		Relationship: Relationship{
			Resource: Resource{Type: ResourceApplication, ID: "app_1"},
			Relation: "app_invoker",
			Subject:  UserSubject("usr_alice"),
		},
	}}); err != nil {
		t.Fatalf("WriteRelationships touch: %v", err)
	}

	// Allowed: invoke on app_1; Denied: configure on app_1 (no privilege escalation).
	okInvoke, err := eng.Check(ctx, CheckRequest{
		Subject:    UserSubject("usr_alice"),
		Permission: PermInvoke,
		Resource:   Resource{Type: ResourceApplication, ID: "app_1"},
	})
	if err != nil || !okInvoke {
		t.Fatalf("expected invoke allowed, got ok=%v err=%v", okInvoke, err)
	}
	okCfg, err := eng.Check(ctx, CheckRequest{
		Subject:    UserSubject("usr_alice"),
		Permission: PermConfigure,
		Resource:   Resource{Type: ResourceApplication, ID: "app_1"},
	})
	if err != nil || okCfg {
		t.Fatalf("expected configure denied, got ok=%v err=%v", okCfg, err)
	}

	// BatchCheck matches individual checks.
	batch, err := eng.BatchCheck(ctx, []CheckRequest{
		{Subject: UserSubject("usr_alice"), Permission: PermInvoke, Resource: Resource{Type: ResourceApplication, ID: "app_1"}},
		{Subject: UserSubject("usr_alice"), Permission: PermConfigure, Resource: Resource{Type: ResourceApplication, ID: "app_1"}},
	})
	if err != nil || len(batch) != 2 || !batch[0] || batch[1] {
		t.Fatalf("unexpected batch result: %v err=%v", batch, err)
	}

	// LookupResources returns app_1.
	ids, err := eng.LookupResources(ctx, UserSubject("usr_alice"), PermInvoke, ResourceApplication)
	if err != nil || len(ids) != 1 || ids[0] != "app_1" {
		t.Fatalf("unexpected LookupResources: %v err=%v", ids, err)
	}

	// Fail closed when SpiceDB is unavailable.
	mu.Lock()
	failChecks = true
	mu.Unlock()
	okDown, err := eng.Check(ctx, CheckRequest{
		Subject:    UserSubject("usr_alice"),
		Permission: PermInvoke,
		Resource:   Resource{Type: ResourceApplication, ID: "app_1"},
	})
	if err == nil || okDown {
		t.Fatalf("expected fail-closed (false, err) when SpiceDB returns 503, got ok=%v err=%v", okDown, err)
	}
}
