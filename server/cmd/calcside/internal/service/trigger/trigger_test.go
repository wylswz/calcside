package trigger

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"

	_ "calcside/cmd/calcside/internal/gormstore"
	"calcside/cmd/calcside/internal/service"
	"calcside/cmd/calcside/internal/service/access"
	"calcside/cmd/calcside/internal/service/application"
	"calcside/cmd/calcside/internal/vaultcipher"
	"calcside/internal/store"
	"calcside/internal/store/storetest"
	"calcside/internal/types"
)

type fakeInvoker struct {
	calls     int
	lastEntry string
	last      json.RawMessage
}

func (f *fakeInvoker) InvokeEntry(_ context.Context, _ service.Actor, _, entry string, input json.RawMessage) (*application.RunView, error) {
	f.calls++
	f.lastEntry = entry
	f.last = append(json.RawMessage(nil), input...)
	return &application.RunView{RunID: "run_trg_1", RunStatus: "succeeded"}, nil
}

func signGitHub(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestGitHubWebhookTriggerEndToEnd(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, "sqlite", storetest.SQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	u, err := st.UpsertUserByEmail(ctx, "trg@example.com", "Trigger Owner", "")
	if err != nil {
		t.Fatal(err)
	}
	wsID := store.PersonalWorkspaceID(u.ID)
	app := &store.Application{
		ID:          store.NewID(store.PrefixApplication),
		WorkspaceID: wsID,
		UserID:      u.ID,
		Name:        "Issue Triage",
		Version:     1,
		Sections:    []store.ApplicationSection{{ID: "main", Code: "def main(input): return input"}},
		Spec:        json.RawMessage(`{}`),
	}
	if err := st.CreateApplication(ctx, app); err != nil {
		t.Fatal(err)
	}
	cipher, err := vaultcipher.NewCipher(base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	if err != nil {
		t.Fatal(err)
	}
	inv := &fakeInvoker{}
	svc := New(st, access.New(st), cipher, inv)
	actor := service.Actor{UserID: u.ID, WorkspaceID: wsID, Kind: types.AuthSession}

	created, err := svc.Create(ctx, actor, app.ID, "https://calcside.example", CreateRequest{
		Name:     "gh-issues",
		Provider: "github",
		Mode:     ModeWebhook,
		Config:   json.RawMessage(`{"events":["issues"],"actions":["opened"]}`),
	})
	if err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	if created.WebhookURL == "" || created.WebhookSecret == "" {
		t.Fatalf("expected webhook url and secret: %+v", created)
	}

	mkHdr := func(sig, ev, del string) http.Header {
		h := http.Header{}
		h.Set("X-Hub-Signature-256", sig)
		h.Set("X-GitHub-Event", ev)
		h.Set("X-GitHub-Delivery", del)
		return h
	}

	body := []byte(`{"action":"opened","issue":{"number":42}}`)

	// 1. Forged signature rejected.
	if _, err := svc.HandleWebhook(ctx, created.Trigger.ID, mkHdr("sha256=deadbeef", "issues", "del-bad"), body); err == nil {
		t.Fatal("expected forged signature rejection")
	}

	// 2. Ping event acknowledged without invoking.
	pingBody := []byte(`{"zen":"keep it simple"}`)
	pingRes, err := svc.HandleWebhook(ctx, created.Trigger.ID, mkHdr(signGitHub(created.WebhookSecret, pingBody), "ping", "del-ping"), pingBody)
	if err != nil || !pingRes.Ping || inv.calls != 0 {
		t.Fatalf("ping: res=%+v err=%v calls=%d", pingRes, err, inv.calls)
	}

	// 3. Non-matching action filtered without invoking.
	closedBody := []byte(`{"action":"closed","issue":{"number":42}}`)
	closedRes, err := svc.HandleWebhook(ctx, created.Trigger.ID, mkHdr(signGitHub(created.WebhookSecret, closedBody), "issues", "del-closed"), closedBody)
	if err != nil || closedRes.Status != "filtered" || inv.calls != 0 {
		t.Fatalf("filtered: res=%+v err=%v calls=%d", closedRes, err, inv.calls)
	}

	// 4. Matching event dispatches to application live release and records run_id.
	okHdr := mkHdr(signGitHub(created.WebhookSecret, body), "issues", "del-1")
	res, err := svc.HandleWebhook(ctx, created.Trigger.ID, okHdr, body)
	if err != nil || res.Status != "dispatched" || res.RunID != "run_trg_1" || inv.calls != 1 {
		t.Fatalf("dispatch: res=%+v err=%v calls=%d", res, err, inv.calls)
	}

	// 5. Duplicate delivery is deduplicated without a second invoke.
	dupRes, err := svc.HandleWebhook(ctx, created.Trigger.ID, okHdr, body)
	if err != nil || dupRes.Status != "deduplicated" || inv.calls != 1 {
		t.Fatalf("dedup: res=%+v err=%v calls=%d", dupRes, err, inv.calls)
	}

	// 6. Deliveries list shows both filtered and dispatched records.
	dels, err := svc.ListDeliveries(ctx, actor, created.Trigger.ID, 20)
	if err != nil || len(dels) != 2 {
		t.Fatalf("deliveries: len=%d err=%v", len(dels), err)
	}

	// 7. Second trigger on the SAME application: Feishu -> named handler on_feishu.
	feishuTrig, err := svc.Create(ctx, actor, app.ID, "https://calcside.example", CreateRequest{
		Name:     "feishu-im",
		Provider: "feishu",
		Mode:     ModeWebhook,
		Handler:  "on_feishu",
		Config:   json.RawMessage(`{"events":["im.message.receive_v1"]}`),
	})
	if err != nil {
		t.Fatalf("create feishu trigger: %v", err)
	}
	// Feishu url_verification challenge returns exact {"challenge":...} synchronously without invoking.
	challengeBody, _ := json.Marshal(map[string]any{
		"type":      "url_verification",
		"token":     feishuTrig.WebhookSecret,
		"challenge": "ch_xyz_123",
	})
	chRes, err := svc.HandleWebhook(ctx, feishuTrig.Trigger.ID, http.Header{}, challengeBody)
	if err != nil || !chRes.Ping || string(chRes.ChallengeBody) != `{"challenge":"ch_xyz_123"}` || inv.calls != 1 {
		t.Fatalf("feishu challenge: res=%+v body=%s err=%v calls=%d", chRes, chRes.ChallengeBody, err, inv.calls)
	}
	// Feishu v2.0 event dispatches to named handler "on_feishu" and deduplicates by header.event_id.
	feishuEvBody, _ := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"event_id":   "ev_feishu_1",
			"event_type": "im.message.receive_v1",
			"token":      feishuTrig.WebhookSecret,
		},
		"event": map[string]any{"message": map[string]any{"text": "hello"}},
	})
	fRes, err := svc.HandleWebhook(ctx, feishuTrig.Trigger.ID, http.Header{}, feishuEvBody)
	if err != nil || fRes.Status != "dispatched" || fRes.Handler != "on_feishu" || inv.lastEntry != "on_feishu" || inv.calls != 2 {
		t.Fatalf("feishu dispatch: res=%+v lastEntry=%q err=%v calls=%d", fRes, inv.lastEntry, err, inv.calls)
	}
	fDup, err := svc.HandleWebhook(ctx, feishuTrig.Trigger.ID, http.Header{}, feishuEvBody)
	if err != nil || fDup.Status != "deduplicated" || inv.calls != 2 {
		t.Fatalf("feishu dedup: res=%+v err=%v calls=%d", fDup, err, inv.calls)
	}
}
