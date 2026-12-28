package report

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	reportuc "go-trade-bot/app/usecase/report"
	"go-trade-bot/internal/authz"
	"go-trade-bot/internal/handler"
)

// UseCase is the read-only surface of app/usecase/report.UseCase.
type UseCase interface {
	PerformanceByMode(ctx context.Context, filter reportuc.Filter) (reportuc.PerformanceByModeReport, error)
	Leaderboard(ctx context.Context, filter reportuc.Filter) (reportuc.LeaderboardReport, error)
	FeeSummary(ctx context.Context, filter reportuc.Filter) (reportuc.FeeSummaryReport, error)
	CorrelationMatrix(ctx context.Context, filter reportuc.Filter) (reportuc.CorrelationReport, error)
	AgentCostSummary(ctx context.Context, filter reportuc.Filter) (reportuc.AgentCostReport, error)
}

type Handler struct {
	uc UseCase
}

func NewHandler(uc UseCase) *Handler {
	return &Handler{uc: uc}
}

func (h *Handler) Handlers() []handler.Configuration {
	return []handler.Configuration{
		{Pattern: "/reports/performance", Action: h.PerformanceByMode, Method: http.MethodGet, Capability: authz.CapView},
		{Pattern: "/reports/leaderboard", Action: h.Leaderboard, Method: http.MethodGet, Capability: authz.CapView},
		{Pattern: "/reports/fees", Action: h.FeeSummary, Method: http.MethodGet, Capability: authz.CapView},
		{Pattern: "/reports/correlation", Action: h.CorrelationMatrix, Method: http.MethodGet, Capability: authz.CapView},
		{Pattern: "/reports/agent-costs", Action: h.AgentCostSummary, Method: http.MethodGet, Capability: authz.CapView},
	}
}

func parseFilter(r *http.Request) (reportuc.Filter, string) {
	q := r.URL.Query()
	var f reportuc.Filter
	f.Mode = strings.TrimSpace(q.Get("mode"))
	f.Symbol = strings.TrimSpace(q.Get("symbol"))

	if sid := strings.TrimSpace(q.Get("strategy_id")); sid != "" {
		v, err := strconv.ParseUint(sid, 10, 32)
		if err != nil {
			return f, "invalid strategy_id"
		}
		f.StrategyID = uint(v)
	}
	if capStr := strings.TrimSpace(q.Get("starting_capital")); capStr != "" {
		v, err := strconv.ParseFloat(capStr, 64)
		if err != nil || v <= 0 {
			return f, "invalid starting_capital"
		}
		f.StartingCapital = v
	}
	if daysStr := strings.TrimSpace(q.Get("days")); daysStr != "" {
		d, err := strconv.Atoi(daysStr)
		if err != nil || d < 1 || d > 3650 {
			return f, "days must be between 1 and 3650"
		}
		now := time.Now().UTC()
		f.To = now
		f.From = now.AddDate(0, 0, -d)
	}
	if fromStr := strings.TrimSpace(q.Get("from")); fromStr != "" {
		t, err := parseTimeParam(fromStr)
		if err != nil {
			return f, "invalid from timestamp"
		}
		f.From = t
	}
	if toStr := strings.TrimSpace(q.Get("to")); toStr != "" {
		t, err := parseTimeParam(toStr)
		if err != nil {
			return f, "invalid to timestamp"
		}
		f.To = t
	}
	return f, ""
}

func parseTimeParam(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, http.ErrNotSupported
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (h *Handler) PerformanceByMode(w http.ResponseWriter, r *http.Request) {
	f, bad := parseFilter(r)
	if bad != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": bad})
		return
	}
	res, err := h.uc.PerformanceByMode(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) Leaderboard(w http.ResponseWriter, r *http.Request) {
	f, bad := parseFilter(r)
	if bad != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": bad})
		return
	}
	res, err := h.uc.Leaderboard(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) FeeSummary(w http.ResponseWriter, r *http.Request) {
	f, bad := parseFilter(r)
	if bad != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": bad})
		return
	}
	res, err := h.uc.FeeSummary(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) CorrelationMatrix(w http.ResponseWriter, r *http.Request) {
	f, bad := parseFilter(r)
	if bad != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": bad})
		return
	}
	res, err := h.uc.CorrelationMatrix(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) AgentCostSummary(w http.ResponseWriter, r *http.Request) {
	f, bad := parseFilter(r)
	if bad != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": bad})
		return
	}
	res, err := h.uc.AgentCostSummary(r.Context(), f)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}
