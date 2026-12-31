package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/revanth0109/llm-gateway/internal/budgetreq"
	"github.com/revanth0109/llm-gateway/internal/gateway"
)

type budgetRequestIn struct {
	DailyBudgetUSD   float64 `json:"daily_budget_usd"`
	MonthlyBudgetUSD float64 `json:"monthly_budget_usd"`
	Reason           string  `json:"reason"`
}

type budgetReviewIn struct {
	Note string `json:"note"`
}

// decodeOptionalJSON reads a JSON body and accepts an empty body.
func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, v any) error {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// createBudgetRequest lets a virtual key ask for a higher daily or monthly
// budget. The request needs a reason and waits for an admin decision.
func (a *API) createBudgetRequest(w http.ResponseWriter, r *http.Request) {
	p, ok := gateway.PrincipalFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", "missing or invalid gateway key")
		return
	}
	var in budgetRequestIn
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "invalid JSON: "+err.Error())
		return
	}
	reason := strings.TrimSpace(in.Reason)
	if len([]rune(reason)) < 10 {
		writeError(w, http.StatusBadRequest, "reason_required", "invalid_request_error", "a reason of at least 10 characters is required")
		return
	}
	if in.DailyBudgetUSD < 0 || in.MonthlyBudgetUSD < 0 {
		writeError(w, http.StatusBadRequest, "invalid_budget", "invalid_request_error", "budgets must not be negative")
		return
	}
	if in.DailyBudgetUSD == 0 && in.MonthlyBudgetUSD == 0 {
		writeError(w, http.StatusBadRequest, "invalid_budget", "invalid_request_error", "daily_budget_usd or monthly_budget_usd is required")
		return
	}
	k, found := a.findKey(r, p.Name)
	if !found {
		writeError(w, http.StatusBadRequest, "not_virtual_key", "invalid_request_error", "budget increase requests work only for virtual keys; this key comes from config.yaml")
		return
	}
	if in.DailyBudgetUSD > 0 {
		if k.BudgetUSD <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_budget", "invalid_request_error", "the current daily budget is unlimited; it cannot be increased")
			return
		}
		if in.DailyBudgetUSD <= k.BudgetUSD {
			writeError(w, http.StatusBadRequest, "invalid_budget", "invalid_request_error",
				fmt.Sprintf("requested daily budget %.2f USD must be higher than the current daily budget %.2f USD", in.DailyBudgetUSD, k.BudgetUSD))
			return
		}
	}
	if in.MonthlyBudgetUSD > 0 {
		if k.MonthlyBudgetUSD <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_budget", "invalid_request_error", "the current monthly budget is unlimited; it cannot be increased")
			return
		}
		if in.MonthlyBudgetUSD <= k.MonthlyBudgetUSD {
			writeError(w, http.StatusBadRequest, "invalid_budget", "invalid_request_error",
				fmt.Sprintf("requested monthly budget %.2f USD must be higher than the current monthly budget %.2f USD", in.MonthlyBudgetUSD, k.MonthlyBudgetUSD))
			return
		}
	}
	pending, err := a.budgetReqs.List(r.Context(), p.Name, budgetreq.StatusPending)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "budget_request_error", "server_error", err.Error())
		return
	}
	if len(pending) > 0 {
		writeError(w, http.StatusConflict, "request_pending", "invalid_request_error", "this key already has a pending budget request")
		return
	}
	req := budgetreq.Request{
		ID:                      "br_" + randomToken(12),
		Key:                     p.Name,
		CurrentDailyBudgetUSD:   k.BudgetUSD,
		CurrentMonthlyBudgetUSD: k.MonthlyBudgetUSD,
		DailyBudgetUSD:          in.DailyBudgetUSD,
		MonthlyBudgetUSD:        in.MonthlyBudgetUSD,
		Reason:                  reason,
		Status:                  budgetreq.StatusPending,
		RequestedAt:             time.Now().UTC(),
	}
	if err := a.budgetReqs.Create(r.Context(), req); err != nil {
		writeError(w, http.StatusInternalServerError, "budget_request_error", "server_error", err.Error())
		return
	}
	a.recordAudit(r, "request", "budget_request", req.ID,
		fmt.Sprintf("key=%s daily=%.2f monthly=%.2f reason=%s", req.Key, req.DailyBudgetUSD, req.MonthlyBudgetUSD, req.Reason))
	writeJSONStatus(w, http.StatusCreated, req)
}

// listMyBudgetRequests lists the budget requests of the calling key.
func (a *API) listMyBudgetRequests(w http.ResponseWriter, r *http.Request) {
	p, ok := gateway.PrincipalFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", "missing or invalid gateway key")
		return
	}
	a.writeBudgetRequests(w, r, p.Name)
}

// adminListBudgetRequests lists all budget requests, newest first.
func (a *API) adminListBudgetRequests(w http.ResponseWriter, r *http.Request) {
	a.writeBudgetRequests(w, r, "")
}

func (a *API) writeBudgetRequests(w http.ResponseWriter, r *http.Request, key string) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status != "" && status != budgetreq.StatusPending && status != budgetreq.StatusApproved && status != budgetreq.StatusRejected {
		writeError(w, http.StatusBadRequest, "invalid_status", "invalid_request_error", "status must be pending, approved or rejected")
		return
	}
	list, err := a.budgetReqs.List(r.Context(), key, status)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "budget_request_error", "server_error", err.Error())
		return
	}
	if list == nil {
		list = []budgetreq.Request{}
	}
	writeJSON(w, map[string]any{"object": "list", "data": list})
}

func (a *API) reviewer(r *http.Request) string {
	if id, ok := a.session(r); ok && id.Email != "" {
		return id.Email
	}
	return "admin"
}

// adminApproveBudgetRequest raises the budget of the key in a pending request.
func (a *API) adminApproveBudgetRequest(w http.ResponseWriter, r *http.Request) {
	var in budgetReviewIn
	if err := decodeOptionalJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "invalid JSON: "+err.Error())
		return
	}
	req, ok := a.pendingBudgetRequest(w, r)
	if !ok {
		return
	}
	k, found := a.findKey(r, req.Key)
	if !found {
		writeError(w, http.StatusConflict, "key_missing", "invalid_request_error", "the key for this request no longer exists")
		return
	}
	if req.DailyBudgetUSD > 0 {
		k.BudgetUSD = req.DailyBudgetUSD
	}
	if req.MonthlyBudgetUSD > 0 {
		k.MonthlyBudgetUSD = req.MonthlyBudgetUSD
	}
	if err := a.keys.PutKey(r.Context(), k); err != nil {
		writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
		return
	}
	now := time.Now().UTC()
	req.Status = budgetreq.StatusApproved
	req.ReviewedBy = a.reviewer(r)
	req.ReviewedAt = &now
	req.ReviewNote = strings.TrimSpace(in.Note)
	if err := a.budgetReqs.Update(r.Context(), req); err != nil {
		writeError(w, http.StatusInternalServerError, "budget_request_error", "server_error", err.Error())
		return
	}
	a.recordAudit(r, "approve", "budget_request", req.ID,
		fmt.Sprintf("key=%s daily=%.2f monthly=%.2f", req.Key, k.BudgetUSD, k.MonthlyBudgetUSD))
	writeJSON(w, req)
}

// adminRejectBudgetRequest closes a pending request without a budget change.
func (a *API) adminRejectBudgetRequest(w http.ResponseWriter, r *http.Request) {
	var in budgetReviewIn
	if err := decodeOptionalJSON(w, r, &in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid_request_error", "invalid JSON: "+err.Error())
		return
	}
	req, ok := a.pendingBudgetRequest(w, r)
	if !ok {
		return
	}
	now := time.Now().UTC()
	req.Status = budgetreq.StatusRejected
	req.ReviewedBy = a.reviewer(r)
	req.ReviewedAt = &now
	req.ReviewNote = strings.TrimSpace(in.Note)
	if err := a.budgetReqs.Update(r.Context(), req); err != nil {
		writeError(w, http.StatusInternalServerError, "budget_request_error", "server_error", err.Error())
		return
	}
	a.recordAudit(r, "reject", "budget_request", req.ID, fmt.Sprintf("key=%s note=%s", req.Key, req.ReviewNote))
	writeJSON(w, req)
}

// pendingBudgetRequest loads a request by path id and checks that it is still
// pending. It writes the error response itself when the check fails.
func (a *API) pendingBudgetRequest(w http.ResponseWriter, r *http.Request) (budgetreq.Request, bool) {
	id := r.PathValue("id")
	req, ok, err := a.budgetReqs.Get(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "budget_request_error", "server_error", err.Error())
		return req, false
	}
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "invalid_request_error", "budget request not found")
		return req, false
	}
	if req.Status != budgetreq.StatusPending {
		writeError(w, http.StatusConflict, "already_reviewed", "invalid_request_error", "budget request is already "+req.Status)
		return req, false
	}
	return req, true
}
