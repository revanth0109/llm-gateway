package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/revanth0109/llm-gateway/internal/api"
	"github.com/revanth0109/llm-gateway/internal/config"
	"github.com/revanth0109/llm-gateway/internal/keystore"
)

func TestAdminKeysAndTeams(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Admin.Key = "admin-secret"
	})

	// Admin routes need the admin key.
	res, err := http.Get(h.srv.URL + "/admin/v1/keys")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("keys without admin key = %d, want 401", res.StatusCode)
	}

	admin := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer admin-secret")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := admin(http.MethodPost, "/admin/v1/teams", `{"name":"eng","budget_usd":10,"rate_limit_rpm":100}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create team status = %d", resp.StatusCode)
	}
	decode(t, resp)

	resp = admin(http.MethodPost, "/admin/v1/keys", `{"name":"team-key","team":"eng","allowed_routes":["*"]}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create key status = %d", resp.StatusCode)
	}
	created := decode(t, resp)
	value, _ := created["value"].(string)
	if !strings.HasPrefix(value, "sk-gw-") {
		t.Fatalf("created key value = %q", value)
	}

	// The stored key works for chat.
	chat := h.chat(t, value, simpleBody("fast"))
	if chat.StatusCode != http.StatusOK {
		t.Fatalf("stored key chat status = %d", chat.StatusCode)
	}
	decode(t, chat)

	// List keys shows metadata and the hash, never the plain text value.
	resp = admin(http.MethodGet, "/admin/v1/keys", "")
	listed := decode(t, resp)
	data, _ := listed["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("keys = %v", listed)
	}
	rec, _ := data[0].(map[string]any)
	if rec["name"] != "team-key" || rec["team"] != "eng" {
		t.Fatalf("stored key = %v", rec)
	}
	if _, ok := rec["value"]; ok {
		t.Fatalf("listed key exposes plain text value: %v", rec)
	}
	if hash, _ := rec["value_hash"].(string); hash != keystore.HashValue(value) {
		t.Fatalf("listed value_hash = %q, want %q", hash, keystore.HashValue(value))
	}

	// Delete the key; it no longer authenticates.
	resp = admin(http.MethodDelete, "/admin/v1/keys/team-key", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete key status = %d", resp.StatusCode)
	}
	chat2 := h.chat(t, value, simpleBody("fast"))
	chat2.Body.Close()
	if chat2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("deleted key chat status = %d, want 401", chat2.StatusCode)
	}
}

func adminReq(t *testing.T, h *harness, method, path, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer admin-secret")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestVirtualKeyExpiry(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Admin.Key = "admin-secret" })

	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	resp := adminReq(t, h, http.MethodPost, "/admin/v1/keys",
		`{"name":"short-lived","expires_at":"`+future+`"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create key with expiry status = %d", resp.StatusCode)
	}
	created := decode(t, resp)
	value, _ := created["value"].(string)
	if created["expires_at"] == nil {
		t.Fatalf("created key has no expires_at: %v", created)
	}
	chat := h.chat(t, value, simpleBody("fast"))
	if chat.StatusCode != http.StatusOK {
		t.Fatalf("unexpired key chat status = %d", chat.StatusCode)
	}
	decode(t, chat)

	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	resp = adminReq(t, h, http.MethodPost, "/admin/v1/keys",
		`{"name":"too-late","expires_at":"`+past+`"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("create key with past expiry status = %d, want 400", resp.StatusCode)
	}

	// A key whose expiry time has passed no longer authenticates.
	when := time.Now().Add(-time.Minute)
	if err := h.gw.KeyStore().PutKey(context.Background(), keystore.Key{
		Name: "old", ValueHash: keystore.HashValue("sk-gw-old"), ExpiresAt: &when,
	}); err != nil {
		t.Fatal(err)
	}
	chat2 := h.chat(t, "sk-gw-old", simpleBody("fast"))
	chat2.Body.Close()
	if chat2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired key chat status = %d, want 401", chat2.StatusCode)
	}
}

func TestBudgetIncreaseRequests(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Admin.Key = "admin-secret" })

	resp := adminReq(t, h, http.MethodPost, "/admin/v1/keys",
		`{"name":"app","budget_usd":5,"monthly_budget_usd":50,"allowed_routes":["*"]}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create key status = %d", resp.StatusCode)
	}
	created := decode(t, resp)
	value, _ := created["value"].(string)
	if value == "" {
		t.Fatal("created key has no value")
	}

	keyReq := func(method, path, key, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// A reason of at least 10 characters is required.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", value, `{"daily_budget_usd":10,"reason":"short"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("short reason status = %d, want 400", resp.StatusCode)
	}

	// The requested budget must be higher than the current one.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", value, `{"daily_budget_usd":4,"reason":"Need more headroom for launch week traffic"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("lower budget status = %d, want 400", resp.StatusCode)
	}

	// Config keys cannot use the request flow.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", testKey, `{"daily_budget_usd":10,"reason":"Need more headroom for launch week traffic"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("config key request status = %d, want 400", resp.StatusCode)
	}

	// A valid request for both budgets with a reason.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", value,
		`{"daily_budget_usd":10,"monthly_budget_usd":100,"reason":"Need more headroom for launch week traffic"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create request status = %d", resp.StatusCode)
	}
	req1 := decode(t, resp)
	id1, _ := req1["id"].(string)
	if id1 == "" || req1["status"] != "pending" || req1["key"] != "app" ||
		req1["reason"] != "Need more headroom for launch week traffic" || req1["daily_budget_usd"] != 10.0 || req1["monthly_budget_usd"] != 100.0 {
		t.Fatalf("created request = %v", req1)
	}

	// Only one pending request per key.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", value, `{"daily_budget_usd":20,"reason":"Another request while the first is pending"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second pending request status = %d, want 409", resp.StatusCode)
	}

	// The key sees its own request.
	resp = keyReq(http.MethodGet, "/v1/budget-requests", value, "")
	mine := decode(t, resp)
	if data, _ := mine["data"].([]any); len(data) != 1 {
		t.Fatalf("own requests = %v", mine)
	}

	// The admin list needs the admin key.
	res, err := http.Get(h.srv.URL + "/admin/v1/budget-requests")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("admin list without key = %d, want 401", res.StatusCode)
	}
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/budget-requests?status=pending", "")
	pending := decode(t, resp)
	if data, _ := pending["data"].([]any); len(data) != 1 {
		t.Fatalf("pending requests = %v", pending)
	}

	// Approve raises both budgets and records the reviewer.
	resp = adminReq(t, h, http.MethodPost, "/admin/v1/budget-requests/"+id1+"/approve", `{"note":"Approved for launch"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve status = %d", resp.StatusCode)
	}
	approved := decode(t, resp)
	if approved["status"] != "approved" || approved["reviewed_by"] != "admin" ||
		approved["reviewed_at"] == nil || approved["review_note"] != "Approved for launch" {
		t.Fatalf("approved request = %v", approved)
	}
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/keys/app", "")
	keyOut := decode(t, resp)
	if keyOut["budget_usd"] != 10.0 || keyOut["monthly_budget_usd"] != 100.0 {
		t.Fatalf("key budgets after approval = %v", keyOut)
	}

	// A reviewed request cannot be reviewed again.
	resp = adminReq(t, h, http.MethodPost, "/admin/v1/budget-requests/"+id1+"/approve", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second approve status = %d, want 409", resp.StatusCode)
	}

	// The key still works after the budget change.
	chat := h.chat(t, value, simpleBody("fast"))
	if chat.StatusCode != http.StatusOK {
		t.Fatalf("chat with updated key status = %d", chat.StatusCode)
	}
	decode(t, chat)

	// Reject a second request with a note; the budget does not change.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", value, `{"monthly_budget_usd":200,"reason":"Quarter end campaign will double traffic"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("second request status = %d", resp.StatusCode)
	}
	req2 := decode(t, resp)
	id2, _ := req2["id"].(string)
	resp = adminReq(t, h, http.MethodPost, "/admin/v1/budget-requests/"+id2+"/reject", `{"note":"Use the cache first"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reject status = %d", resp.StatusCode)
	}
	rejected := decode(t, resp)
	if rejected["status"] != "rejected" || rejected["review_note"] != "Use the cache first" {
		t.Fatalf("rejected request = %v", rejected)
	}
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/keys/app", "")
	keyOut = decode(t, resp)
	if keyOut["monthly_budget_usd"] != 100.0 {
		t.Fatalf("key budgets after rejection = %v", keyOut)
	}

	// The audit log records the decision.
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/audit?limit=20", "")
	auditOut := decode(t, resp)
	entries, _ := auditOut["data"].([]any)
	found := false
	for _, e := range entries {
		ent, _ := e.(map[string]any)
		if ent["action"] == "approve" && ent["kind"] == "budget_request" && ent["name"] == id1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("approve audit entry missing: %v", auditOut)
	}
}

func TestTeamBudgetIncreaseRequests(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Admin.Key = "admin-secret" })

	resp := adminReq(t, h, http.MethodPost, "/admin/v1/teams",
		`{"name":"eng","budget_usd":20,"monthly_budget_usd":200,"rate_limit_rpm":100}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create team status = %d", resp.StatusCode)
	}
	decode(t, resp)

	resp = adminReq(t, h, http.MethodPost, "/admin/v1/keys",
		`{"name":"team-app","team":"eng","allowed_routes":["*"]}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create team key status = %d", resp.StatusCode)
	}
	teamKey, _ := decode(t, resp)["value"].(string)

	resp = adminReq(t, h, http.MethodPost, "/admin/v1/keys", `{"name":"outsider","allowed_routes":["*"]}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create outsider key status = %d", resp.StatusCode)
	}
	outsiderKey, _ := decode(t, resp)["value"].(string)

	keyReq := func(method, path, key, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, h.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// A key outside the team cannot ask for that team's budget.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", outsiderKey,
		`{"team":"eng","daily_budget_usd":40,"reason":"Team launch week traffic needs more headroom"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("outsider team request status = %d, want 403", resp.StatusCode)
	}

	// The same reason and budget rules apply to team requests.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", teamKey,
		`{"team":"eng","daily_budget_usd":40,"reason":"short"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("team short reason status = %d, want 400", resp.StatusCode)
	}
	resp = keyReq(http.MethodPost, "/v1/budget-requests", teamKey,
		`{"team":"eng","monthly_budget_usd":150,"reason":"Team launch week traffic needs more headroom"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("team lower budget status = %d, want 400", resp.StatusCode)
	}

	// A valid team request from a key in that team.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", teamKey,
		`{"team":"eng","daily_budget_usd":40,"monthly_budget_usd":400,"reason":"Team launch week traffic needs more headroom"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create team request status = %d", resp.StatusCode)
	}
	req1 := decode(t, resp)
	id1, _ := req1["id"].(string)
	if id1 == "" || req1["team"] != "eng" || req1["status"] != "pending" || req1["requested_by"] != "team-app" ||
		req1["daily_budget_usd"] != 40.0 || req1["monthly_budget_usd"] != 400.0 {
		t.Fatalf("created team request = %v", req1)
	}
	if _, hasKey := req1["key"]; hasKey {
		t.Fatalf("team request must not set a key target: %v", req1)
	}

	// One pending request per team.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", teamKey,
		`{"team":"eng","daily_budget_usd":60,"reason":"Another team request while the first is pending"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second pending team request status = %d, want 409", resp.StatusCode)
	}

	// The team key sees the team request; usage reports its team for the console.
	resp = keyReq(http.MethodGet, "/v1/budget-requests", teamKey, "")
	mine := decode(t, resp)
	if data, _ := mine["data"].([]any); len(data) != 1 {
		t.Fatalf("own team requests = %v", mine)
	}
	resp = keyReq(http.MethodGet, "/v1/usage", teamKey, "")
	usageOut := decode(t, resp)
	if usageOut["team"] != "eng" {
		t.Fatalf("usage team = %v, want eng", usageOut["team"])
	}

	// Admin list filters by team.
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/budget-requests?team=eng&status=pending", "")
	pending := decode(t, resp)
	if data, _ := pending["data"].([]any); len(data) != 1 {
		t.Fatalf("pending team requests = %v", pending)
	}

	// Approve raises the team budgets and keeps other team settings.
	resp = adminReq(t, h, http.MethodPost, "/admin/v1/budget-requests/"+id1+"/approve", `{"note":"Approved for launch"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("approve team request status = %d", resp.StatusCode)
	}
	approved := decode(t, resp)
	if approved["status"] != "approved" || approved["reviewed_by"] != "admin" || approved["reviewed_at"] == nil || approved["review_note"] != "Approved for launch" {
		t.Fatalf("approved team request = %v", approved)
	}
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/teams/eng", "")
	teamOut := decode(t, resp)
	if teamOut["budget_usd"] != 40.0 || teamOut["monthly_budget_usd"] != 400.0 || teamOut["rate_limit_rpm"] != 100.0 {
		t.Fatalf("team after approval = %v", teamOut)
	}

	// A reviewed team request cannot be approved again.
	resp = adminReq(t, h, http.MethodPost, "/admin/v1/budget-requests/"+id1+"/approve", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second approve status = %d, want 409", resp.StatusCode)
	}

	// Reject a second team request; the team budget stays the same.
	resp = keyReq(http.MethodPost, "/v1/budget-requests", teamKey,
		`{"team":"eng","monthly_budget_usd":500,"reason":"Quarter end campaign will double team traffic"}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("second team request status = %d", resp.StatusCode)
	}
	id2, _ := decode(t, resp)["id"].(string)
	resp = adminReq(t, h, http.MethodPost, "/admin/v1/budget-requests/"+id2+"/reject", `{"note":"Use the cache first"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reject team request status = %d", resp.StatusCode)
	}
	rejected := decode(t, resp)
	if rejected["status"] != "rejected" || rejected["review_note"] != "Use the cache first" {
		t.Fatalf("rejected team request = %v", rejected)
	}
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/teams/eng", "")
	teamOut = decode(t, resp)
	if teamOut["monthly_budget_usd"] != 400.0 {
		t.Fatalf("team after rejection = %v", teamOut)
	}

	// The team key still works after the team budget change.
	chat := h.chat(t, teamKey, simpleBody("fast"))
	if chat.StatusCode != http.StatusOK {
		t.Fatalf("chat with team key status = %d", chat.StatusCode)
	}
	decode(t, chat)

	// The audit log records the team approval with team and budgets.
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/audit?limit=20", "")
	auditOut := decode(t, resp)
	entries, _ := auditOut["data"].([]any)
	found := false
	for _, e := range entries {
		ent, _ := e.(map[string]any)
		detail, _ := ent["detail"].(string)
		if ent["action"] == "approve" && ent["kind"] == "budget_request" && ent["name"] == id1 && strings.Contains(detail, "team=eng") {
			found = true
		}
	}
	if !found {
		t.Fatalf("team approve audit entry missing: %v", auditOut)
	}
}

func TestBudgetRequestConcurrency(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Admin.Key = "admin-secret" })

	resp := adminReq(t, h, http.MethodPost, "/admin/v1/keys",
		`{"name":"app","budget_usd":5,"monthly_budget_usd":50,"allowed_routes":["*"]}`)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create key status = %d", resp.StatusCode)
	}
	value, _ := decode(t, resp)["value"].(string)
	if value == "" {
		t.Fatal("created key has no value")
	}

	post := func(path, auth, body string) (int, map[string]any, error) {
		req, err := http.NewRequest(http.MethodPost, h.srv.URL+path, strings.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+auth)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return resp.StatusCode, nil, err
		}
		return resp.StatusCode, out, nil
	}

	// Many simultaneous requests from one key: only one may be created.
	const workers = 10
	start := make(chan struct{})
	var created, conflict, failed int32
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			code, _, err := post("/v1/budget-requests", value,
				`{"daily_budget_usd":10,"reason":"Concurrent requests from the same key"}`)
			if err != nil {
				atomic.AddInt32(&failed, 1)
				return
			}
			switch code {
			case http.StatusCreated:
				atomic.AddInt32(&created, 1)
			case http.StatusConflict:
				atomic.AddInt32(&conflict, 1)
			default:
				atomic.AddInt32(&failed, 1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if failed != 0 || created != 1 || conflict != workers-1 {
		t.Fatalf("concurrent creates: created=%d conflict=%d failed=%d", created, conflict, failed)
	}

	resp = adminReq(t, h, http.MethodGet, "/admin/v1/budget-requests?key=app&status=pending", "")
	pending := decode(t, resp)
	data, _ := pending["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("pending requests after concurrent creates = %v", pending)
	}
	id, _ := data[0].(map[string]any)["id"].(string)

	// Many simultaneous approvals: only one admin may win.
	start = make(chan struct{})
	var approved, already, bad int32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			code, _, err := post("/admin/v1/budget-requests/"+id+"/approve", "admin-secret", `{"note":"Approved for launch"}`)
			if err != nil {
				atomic.AddInt32(&bad, 1)
				return
			}
			switch code {
			case http.StatusOK:
				atomic.AddInt32(&approved, 1)
			case http.StatusConflict:
				atomic.AddInt32(&already, 1)
			default:
				atomic.AddInt32(&bad, 1)
			}
		}()
	}
	close(start)
	wg.Wait()
	if bad != 0 || approved != 1 || already != workers-1 {
		t.Fatalf("concurrent approvals: approved=%d conflict=%d bad=%d", approved, already, bad)
	}

	resp = adminReq(t, h, http.MethodGet, "/admin/v1/keys/app", "")
	keyOut := decode(t, resp)
	if keyOut["budget_usd"] != 10.0 || keyOut["monthly_budget_usd"] != 50.0 {
		t.Fatalf("key budgets after concurrent approvals = %v", keyOut)
	}

	// Exactly one approval is written to the audit log.
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/audit?limit=50", "")
	auditOut := decode(t, resp)
	approveEntries := 0
	for _, e := range auditOut["data"].([]any) {
		ent, _ := e.(map[string]any)
		if ent["action"] == "approve" && ent["kind"] == "budget_request" && ent["name"] == id {
			approveEntries++
		}
	}
	if approveEntries != 1 {
		t.Fatalf("approve audit entries = %d, want 1", approveEntries)
	}

	// Approve and reject racing: only one review wins, and the budget changes
	// only when approve wins.
	code, reqBody, err := post("/v1/budget-requests", value,
		`{"daily_budget_usd":20,"reason":"Second request to race approve and reject"}`)
	if err != nil || code != http.StatusCreated {
		t.Fatalf("second request: status=%d err=%v", code, err)
	}
	id2, _ := reqBody["id"].(string)

	start = make(chan struct{})
	var approveCode, rejectCode int32
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		code, _, _ := post("/admin/v1/budget-requests/"+id2+"/approve", "admin-secret", `{"note":"yes"}`)
		atomic.StoreInt32(&approveCode, int32(code))
	}()
	go func() {
		defer wg.Done()
		<-start
		code, _, _ := post("/admin/v1/budget-requests/"+id2+"/reject", "admin-secret", `{"note":"no"}`)
		atomic.StoreInt32(&rejectCode, int32(code))
	}()
	close(start)
	wg.Wait()
	a, rj := int(atomic.LoadInt32(&approveCode)), int(atomic.LoadInt32(&rejectCode))
	if !((a == http.StatusOK && rj == http.StatusConflict) || (a == http.StatusConflict && rj == http.StatusOK)) {
		t.Fatalf("approve/reject race codes: approve=%d reject=%d", a, rj)
	}

	resp = adminReq(t, h, http.MethodGet, "/admin/v1/budget-requests?key=app", "")
	allOut := decode(t, resp)
	var finalStatus string
	for _, e := range allOut["data"].([]any) {
		ent, _ := e.(map[string]any)
		if ent["id"] == id2 {
			finalStatus, _ = ent["status"].(string)
		}
	}
	resp = adminReq(t, h, http.MethodGet, "/admin/v1/keys/app", "")
	keyOut = decode(t, resp)
	wantDaily := 10.0
	if finalStatus == "approved" {
		wantDaily = 20.0
	}
	if keyOut["budget_usd"] != wantDaily {
		t.Fatalf("race result status=%q budget=%v, want daily %v", finalStatus, keyOut["budget_usd"], wantDaily)
	}
}

func TestAdminAuditLog(t *testing.T) {
	h := newHarness(t, func(c *config.Config) { c.Admin.Key = "admin-secret" })

	res, err := http.Get(h.srv.URL + "/admin/v1/audit")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("audit without admin key = %d, want 401", res.StatusCode)
	}

	resp := adminReq(t, h, http.MethodPost, "/admin/v1/teams", `{"name":"eng"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create team status = %d", resp.StatusCode)
	}
	resp = adminReq(t, h, http.MethodPost, "/admin/v1/keys", `{"name":"mobile-app"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create key status = %d", resp.StatusCode)
	}
	resp = adminReq(t, h, http.MethodDelete, "/admin/v1/keys/mobile-app", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete key status = %d", resp.StatusCode)
	}

	resp = adminReq(t, h, http.MethodGet, "/admin/v1/audit?limit=10", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("audit status = %d", resp.StatusCode)
	}
	out := decode(t, resp)
	data, _ := out["data"].([]any)
	if len(data) < 3 {
		t.Fatalf("audit entries = %v", out)
	}
	first, _ := data[0].(map[string]any)
	if first["action"] != "delete" || first["kind"] != "key" || first["name"] != "mobile-app" {
		t.Fatalf("newest audit entry = %v", first)
	}
	if first["actor"] != "admin" || first["time"] == nil {
		t.Fatalf("audit entry missing actor or time: %v", first)
	}
}

func TestResponsesAPI(t *testing.T) {
	h := newHarness(t, nil)
	post := func(body string, key string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/responses", strings.NewReader(body))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := post(`{"model":"fast","input":"hello responses","instructions":"be brief"}`, testKey)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("responses status = %d", resp.StatusCode)
	}
	out := decode(t, resp)
	if out["object"] != "response" || out["status"] != "completed" {
		t.Fatalf("responses envelope = %v", out)
	}
	items, _ := out["output"].([]any)
	if len(items) == 0 {
		t.Fatalf("output = %v", out["output"])
	}
	item, _ := items[0].(map[string]any)
	if item["type"] != "message" || item["role"] != "assistant" {
		t.Fatalf("output item = %v", item)
	}
	parts, _ := item["content"].([]any)
	part, _ := parts[0].(map[string]any)
	if part["type"] != "output_text" {
		t.Fatalf("content part = %v", part)
	}
	if text, _ := part["text"].(string); !strings.Contains(text, "pong") || !strings.Contains(text, "hello responses") {
		t.Fatalf("output text = %q", text)
	}
	usage, _ := out["usage"].(map[string]any)
	if usage == nil || usage["input_tokens"].(float64) == 0 || usage["total_tokens"].(float64) == 0 {
		t.Fatalf("usage = %v", out["usage"])
	}

	// Input can be a list of messages with content parts.
	resp = post(`{"model":"fast","input":[{"role":"user","content":[{"type":"input_text","text":"array hello"}]}]}`, testKey)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("responses array input status = %d", resp.StatusCode)
	}
	out = decode(t, resp)
	items, _ = out["output"].([]any)
	item, _ = items[0].(map[string]any)
	parts, _ = item["content"].([]any)
	part, _ = parts[0].(map[string]any)
	if text, _ := part["text"].(string); !strings.Contains(text, "array hello") {
		t.Fatalf("array input output = %q", text)
	}

	// Streaming uses Responses SSE events.
	resp = post(`{"model":"fast","input":"stream responses","stream":true}`, testKey)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("responses stream status = %d", resp.StatusCode)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	s := string(raw)
	for _, want := range []string{"event: response.created", "event: response.output_text.delta", "event: response.completed", "stream responses"} {
		if !strings.Contains(s, want) {
			t.Fatalf("responses stream missing %q: %q", want, s)
		}
	}

	// The endpoint needs a gateway key.
	resp = post(`{"model":"fast","input":"no key"}`, "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("responses without key = %d, want 401", resp.StatusCode)
	}
}

func TestAdminReloadEndpoint(t *testing.T) {
	calls := 0
	h := newHarnessWithServices(t, func(c *config.Config) { c.Admin.Key = "admin-secret" }, api.Services{
		Reload: func() error { calls++; return nil },
	})

	res, err := http.Post(h.srv.URL+"/admin/v1/reload", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("reload without admin key = %d, want 401", res.StatusCode)
	}

	resp := adminReq(t, h, http.MethodPost, "/admin/v1/reload", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("reload status = %d", resp.StatusCode)
	}
	out := decode(t, resp)
	if out["reloaded"] != true || calls != 1 {
		t.Fatalf("reload response = %v calls = %d", out, calls)
	}

	resp = adminReq(t, h, http.MethodGet, "/admin/v1/audit", "")
	auditOut := decode(t, resp)
	data, _ := auditOut["data"].([]any)
	if len(data) == 0 {
		t.Fatalf("audit entries = %v", auditOut)
	}
	first, _ := data[0].(map[string]any)
	if first["action"] != "reload" || first["kind"] != "config" {
		t.Fatalf("reload audit entry = %v", first)
	}
}

func TestEmbeddingsImagesAudio(t *testing.T) {
	h := newHarness(t, func(c *config.Config) {
		c.Models["mock-embed"] = config.ModelConfig{Provider: "mock", Model: "mock-embed", Kind: "embedding"}
		c.Models["mock-image"] = config.ModelConfig{Provider: "mock", Model: "mock-image", Kind: "image"}
		c.Models["mock-audio"] = config.ModelConfig{Provider: "mock", Model: "mock-audio", Kind: "audio"}
	})
	post := func(path, body string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, h.srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+testKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := post("/v1/embeddings", `{"model":"mock-embed","input":["hello","world"]}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("embeddings status = %d", resp.StatusCode)
	}
	out := decode(t, resp)
	data, _ := out["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("embedding count = %d", len(data))
	}
	first, _ := data[0].(map[string]any)
	if vec, _ := first["embedding"].([]any); len(vec) != 8 {
		t.Fatalf("embedding length = %d", len(vec))
	}

	resp = post("/v1/images/generations", `{"model":"mock-image","prompt":"a cat"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("images status = %d", resp.StatusCode)
	}
	img := decode(t, resp)
	if data, _ := img["data"].([]any); len(data) == 0 {
		t.Fatalf("images response = %v", img)
	}

	speech := post("/v1/audio/speech", `{"model":"mock-audio","input":"hello"}`)
	defer speech.Body.Close()
	audio, _ := io.ReadAll(speech.Body)
	if speech.StatusCode != http.StatusOK || string(audio) != "mock audio data" {
		t.Fatalf("speech status = %d body = %q", speech.StatusCode, audio)
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("model", "mock-audio")
	fw, _ := mw.CreateFormFile("file", "a.wav")
	_, _ = fw.Write([]byte("RIFF"))
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/v1/audio/transcriptions", &buf)
	req.Header.Set("Authorization", "Bearer "+testKey)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	tr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if tr.StatusCode != http.StatusOK {
		t.Fatalf("transcriptions status = %d", tr.StatusCode)
	}
	tout := decode(t, tr)
	if tout["text"] != "mock transcript" {
		t.Fatalf("transcription = %v", tout)
	}
}

func TestGeminiDropIn(t *testing.T) {
	h := newHarness(t, nil)
	body := `{"contents":[{"role":"user","parts":[{"text":"hello gemini"}]}],"generationConfig":{"maxOutputTokens":64}}`

	req2, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/genai/v1beta/models/fast:generateContent", strings.NewReader(body))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("x-goog-api-key", testKey)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("genai with header key status = %d", resp2.StatusCode)
	}
	out2 := decode(t, resp2)
	cands, _ := out2["candidates"].([]any)
	if len(cands) == 0 {
		t.Fatalf("no candidates: %v", out2)
	}
	cand, _ := cands[0].(map[string]any)
	content, _ := cand["content"].(map[string]any)
	parts, _ := content["parts"].([]any)
	part, _ := parts[0].(map[string]any)
	if text, _ := part["text"].(string); !strings.Contains(text, "pong") {
		t.Fatalf("text = %v", part["text"])
	}
	if _, ok := out2["usageMetadata"]; !ok {
		t.Fatalf("missing usageMetadata: %v", out2)
	}

	// Streaming drop-in.
	streamBody := `{"contents":[{"role":"user","parts":[{"text":"stream gemini"}]}],"generationConfig":{"maxOutputTokens":64}}`
	req3, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/genai/v1beta/models/fast:streamGenerateContent", strings.NewReader(streamBody))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("x-goog-api-key", testKey)
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("genai stream status = %d", resp3.StatusCode)
	}
	raw, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	s := string(raw)
	for _, want := range []string{`"candidates"`, `pong`, `"usageMetadata"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("genai stream missing %q: %q", want, s)
		}
	}
}
