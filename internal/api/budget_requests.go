package api

import (
	"context"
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
	Team             string  `json:"team"`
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

// checkBudgetIncrease checks the requested budget values against the current
// budgets and returns a message when the request is not valid.
func checkBudgetIncrease(currentDaily, currentMonthly float64, in budgetRequestIn) string {
	if in.DailyBudgetUSD < 0 || in.MonthlyBudgetUSD < 0 {
		return "budgets must not be negative"
	}
	if in.DailyBudgetUSD == 0 && in.MonthlyBudgetUSD == 0 {
		return "daily_budget_usd or monthly_budget_usd is required"
	}
	if in.DailyBudgetUSD > 0 {
		if currentDaily <= 0 {
			return "the current daily budget is unlimited; it cannot be increased"
		}
		if in.DailyBudgetUSD <= currentDaily {
			return fmt.Sprintf("requested daily budget %.2f USD must be higher than the current daily budget %.2f USD", in.DailyBudgetUSD, currentDaily)
		}
	}
	if in.MonthlyBudgetUSD > 0 {
		if currentMonthly <= 0 {
			return "the current monthly budget is unlimited; it cannot be increased"
		}
		if in.MonthlyBudgetUSD <= currentMonthly {
			return fmt.Sprintf("requested monthly budget %.2f USD must be higher than the current monthly budget %.2f USD", in.MonthlyBudgetUSD, currentMonthly)
		}
	}
	return ""
}

func requestTarget(req budgetreq.Request) string {
	if req.Team != "" {
		return "team=" + req.Team
	}
	return "key=" + req.Key
}

// createBudgetRequest lets a key ask for a higher daily or monthly budget for
// itself or for its team. The request needs a reason and waits for an admin
// decision.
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
	team := strings.TrimSpace(in.Team)
	req := budgetreq.Request{
		ID:               "br_" + randomToken(12),
		RequestedBy:      p.Name,
		DailyBudgetUSD:   in.DailyBudgetUSD,
		MonthlyBudgetUSD: in.MonthlyBudgetUSD,
		Reason:           reason,
		Status:           budgetreq.StatusPending,
		RequestedAt:      time.Now().UTC(),
	}
	if team != "" {
		if p.Team != team {
			writeError(w, http.StatusForbidden, "wrong_team", "permission_error", fmt.Sprintf("this key does not belong to team %q", team))
			return
		}
		t, ok, err := a.keys.GetTeam(r.Context(), team)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
			return
		}
		if !ok {
			writeError(w, http.StatusBadRequest, "unknown_team", "invalid_request_error", fmt.Sprintf("team %q does not exist", team))
			return
		}
		if msg := checkBudgetIncrease(t.BudgetUSD, t.MonthlyBudgetUSD, in); msg != "" {
			writeError(w, http.StatusBadRequest, "invalid_budget", "invalid_request_error", msg)
			return
		}
		req.Team = team
		req.CurrentDailyBudgetUSD = t.BudgetUSD
		req.CurrentMonthlyBudgetUSD = t.MonthlyBudgetUSD
	} else {
		k, found := a.findKey(r, p.Name)
		if !found {
			writeError(w, http.StatusBadRequest, "not_virtual_key", "invalid_request_error", "budget increase requests work only for virtual keys; this key comes from config.yaml")
			return
		}
		if msg := checkBudgetIncrease(k.BudgetUSD, k.MonthlyBudgetUSD, in); msg != "" {
			writeError(w, http.StatusBadRequest, "invalid_budget", "invalid_request_error", msg)
			return
		}
		req.Key = p.Name
		req.CurrentDailyBudgetUSD = k.BudgetUSD
		req.CurrentMonthlyBudgetUSD = k.MonthlyBudgetUSD
	}
	if err := a.budgetReqs.Create(r.Context(), req); err != nil {
		if errors.Is(err, budgetreq.ErrPending) {
			msg := "this key already has a pending budget request"
			if req.Team != "" {
				msg = fmt.Sprintf("team %q already has a pending budget request", req.Team)
			}
			writeError(w, http.StatusConflict, "request_pending", "invalid_request_error", msg)
			return
		}
		writeError(w, http.StatusInternalServerError, "budget_request_error", "server_error", err.Error())
		return
	}
	a.recordAudit(r, "request", "budget_request", req.ID,
		fmt.Sprintf("%s daily=%.2f monthly=%.2f reason=%s", requestTarget(req), req.DailyBudgetUSD, req.MonthlyBudgetUSD, req.Reason))
	writeJSONStatus(w, http.StatusCreated, req)
}

// listMyBudgetRequests lists the budget requests for the calling key and team.
func (a *API) listMyBudgetRequests(w http.ResponseWriter, r *http.Request) {
	p, ok := gateway.PrincipalFrom(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication_error", "missing or invalid gateway key")
		return
	}
	a.writeBudgetRequests(w, r, p.Name, p.Team, r.URL.Query().Get("status"))
}

// adminListBudgetRequests lists budget requests, newest first. Optional key,
// team and status query values filter the list.
func (a *API) adminListBudgetRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	a.writeBudgetRequests(w, r, strings.TrimSpace(q.Get("key")), strings.TrimSpace(q.Get("team")), q.Get("status"))
}

func (a *API) writeBudgetRequests(w http.ResponseWriter, r *http.Request, key, team, status string) {
	status = strings.TrimSpace(status)
	if status != "" && status != budgetreq.StatusPending && status != budgetreq.StatusApproved && status != budgetreq.StatusRejected {
		writeError(w, http.StatusBadRequest, "invalid_status", "invalid_request_error", "status must be pending, approved or rejected")
		return
	}
	list, err := a.budgetReqs.List(r.Context(), key, team, status)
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

// adminApproveBudgetRequest raises the budget of the key or team in a pending
// request. The request is claimed atomically before the budget changes, so two
// admins cannot approve it, and a rejection cannot win the race after a budget
// change. If the budget update fails, the claim is undone.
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
	req, err := a.budgetReqs.Resolve(r.Context(), req.ID, budgetreq.StatusApproved, a.reviewer(r), strings.TrimSpace(in.Note), time.Now().UTC())
	if err != nil {
		a.writeBudgetReviewError(w, err)
		return
	}
	var detail string
	if req.Team != "" {
		t, found, err := a.keys.GetTeam(r.Context(), req.Team)
		if err != nil {
			a.reopenBudgetRequest(req.ID)
			writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
			return
		}
		if !found {
			a.reopenBudgetRequest(req.ID)
			writeError(w, http.StatusConflict, "team_missing", "invalid_request_error", "the team for this request no longer exists")
			return
		}
		if req.DailyBudgetUSD > 0 {
			t.BudgetUSD = req.DailyBudgetUSD
		}
		if req.MonthlyBudgetUSD > 0 {
			t.MonthlyBudgetUSD = req.MonthlyBudgetUSD
		}
		if err := a.keys.PutTeam(r.Context(), t); err != nil {
			a.reopenBudgetRequest(req.ID)
			writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
			return
		}
		detail = fmt.Sprintf("team=%s daily=%.2f monthly=%.2f", req.Team, t.BudgetUSD, t.MonthlyBudgetUSD)
	} else {
		k, found := a.findKey(r, req.Key)
		if !found {
			a.reopenBudgetRequest(req.ID)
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
			a.reopenBudgetRequest(req.ID)
			writeError(w, http.StatusInternalServerError, "keystore_error", "server_error", err.Error())
			return
		}
		detail = fmt.Sprintf("key=%s daily=%.2f monthly=%.2f", req.Key, k.BudgetUSD, k.MonthlyBudgetUSD)
	}
	a.recordAudit(r, "approve", "budget_request", req.ID, detail)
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
	req, err := a.budgetReqs.Resolve(r.Context(), req.ID, budgetreq.StatusRejected, a.reviewer(r), strings.TrimSpace(in.Note), time.Now().UTC())
	if err != nil {
		a.writeBudgetReviewError(w, err)
		return
	}
	a.recordAudit(r, "reject", "budget_request", req.ID, fmt.Sprintf("%s note=%s", requestTarget(req), req.ReviewNote))
	writeJSON(w, req)
}

// reopenBudgetRequest undoes a review claim when the budget update fails.
func (a *API) reopenBudgetRequest(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := a.budgetReqs.Reopen(ctx, id); err != nil {
		a.log.Warn("could not reopen budget request after failed approval", "id", id, "err", err)
	}
}

// writeBudgetReviewError reports a failed atomic review, including the case
// where another admin reviewed the request first.
func (a *API) writeBudgetReviewError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, budgetreq.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "invalid_request_error", "budget request not found")
	case errors.Is(err, budgetreq.ErrReviewed):
		writeError(w, http.StatusConflict, "already_reviewed", "invalid_request_error", "budget request has already been reviewed")
	default:
		writeError(w, http.StatusInternalServerError, "budget_request_error", "server_error", err.Error())
	}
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
