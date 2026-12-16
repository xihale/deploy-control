package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"deploycontrol/internal/analytics"
	"deploycontrol/internal/config"
)

func (s *Server) shareStore() *analytics.ErrorShareStore {
	if s.ErrorShares == nil {
		s.ErrorShares = analytics.NewErrorShareStore("")
	}
	return s.ErrorShares
}

func (s *Server) handleAnalyticsAppTelemetry(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRole(w, r, config.RoleViewer); !ok {
		return
	}
	site := strings.TrimSpace(r.URL.Query().Get("site"))
	dir := s.Cfg.SiteTelemetryDir(site)
	if dir == "" {
		writeJSON(w, http.StatusOK, analytics.AppTelemetryResponse{
			Enabled:   false,
			Site:      site,
			Daily:     []analytics.AppDailyPoint{},
			Versions:  []analytics.AppBreakdownItem{},
			Channels:  []analytics.AppBreakdownItem{},
			Platforms: []analytics.AppBreakdownItem{},
			OSes:      []analytics.AppBreakdownItem{},
		})
		return
	}
	q := r.URL.Query()
	dr, err := analytics.ResolveDateRange(q.Get("range"), q.Get("from"), q.Get("to"), s.Cfg.AnalyticsLocation(), time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	resp, err := analytics.QueryAppTelemetry(site, dir, dr.From, dr.To)
	if err != nil {
		http.Error(w, "telemetry query failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAnalyticsAppErrorsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireRole(w, r, config.RoleViewer); !ok {
		return
	}
	site := strings.TrimSpace(r.URL.Query().Get("site"))
	dir := s.Cfg.SiteTelemetryDir(site)
	if dir == "" {
		writeJSON(w, http.StatusOK, analytics.AppErrorsListResponse{
			Enabled: false,
			Site:    site,
			Rows:    []analytics.AppErrorRecord{},
		})
		return
	}
	q := r.URL.Query().Get("q")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	resp, err := analytics.ListAppErrors(site, dir, q, limit, offset)
	if err != nil {
		http.Error(w, "error list failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAnalyticsAppErrorDetail(w http.ResponseWriter, r *http.Request, code string) {
	if _, ok := s.requireRole(w, r, config.RoleViewer); !ok {
		return
	}
	site := strings.TrimSpace(r.URL.Query().Get("site"))
	dir := s.Cfg.SiteTelemetryDir(site)
	if dir == "" {
		http.Error(w, "telemetry not configured for site", http.StatusNotFound)
		return
	}
	rec, err := analytics.GetAppError(dir, code)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "error report not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "read error report failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleAnalyticsAppErrorShareCreate(w http.ResponseWriter, r *http.Request, rawCode string) {
	if _, ok := s.requireRole(w, r, config.RoleViewer); !ok {
		return
	}
	var req struct {
		Site     string `json:"site"`
		TTLHours int    `json:"ttl_hours"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
	site := strings.TrimSpace(req.Site)
	if site == "" {
		site = strings.TrimSpace(r.URL.Query().Get("site"))
	}
	dir := s.Cfg.SiteTelemetryDir(site)
	if dir == "" {
		http.Error(w, "telemetry not configured for site", http.StatusNotFound)
		return
	}
	code, ok := analytics.NormalizeAppErrorCode(rawCode)
	if !ok {
		http.Error(w, "invalid error code", http.StatusBadRequest)
		return
	}
	if _, err := analytics.GetAppError(dir, code); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, "error report not found", http.StatusNotFound)
			return
		}
		http.Error(w, "read error report failed", http.StatusInternalServerError)
		return
	}
	entry, err := s.shareStore().Create(site, code, req.TTLHours)
	if err != nil {
		http.Error(w, "create share link failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      entry.Token,
		"code":       entry.Code,
		"site":       entry.Site,
		"path":       "/api/public/error-share/" + entry.Token,
		"expires_at": entry.ExpiresAt.Format(time.RFC3339),
	})
}

func (s *Server) handleAnalyticsAppErrorShareRevoke(w http.ResponseWriter, r *http.Request, token string) {
	if _, ok := s.requireRole(w, r, config.RoleViewer); !ok {
		return
	}
	token = strings.TrimSpace(token)
	if token == "" || strings.Contains(token, "/") {
		http.Error(w, "invalid token", http.StatusBadRequest)
		return
	}
	revoked := s.shareStore().Revoke(token)
	writeJSON(w, http.StatusOK, map[string]any{"revoked": revoked})
}

func (s *Server) handlePublicErrorShare(w http.ResponseWriter, r *http.Request, token string) {
	token = strings.TrimSpace(token)
	if token == "" || strings.Contains(token, "/") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	entry, ok := s.shareStore().Resolve(token)
	if !ok {
		http.Error(w, "share link expired or not found", http.StatusNotFound)
		return
	}
	dir := s.Cfg.SiteTelemetryDir(entry.Site)
	if dir == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	rec, err := analytics.GetAppError(dir, entry.Code)
	if err != nil {
		http.Error(w, "error report not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	if strings.EqualFold(r.URL.Query().Get("format"), "json") {
		writeJSON(w, http.StatusOK, map[string]any{
			"site":       entry.Site,
			"expires_at": entry.ExpiresAt.Format(time.RFC3339),
			"report":     rec,
		})
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(analytics.FormatAppErrorMarkdown(entry.Site, rec)))
}
