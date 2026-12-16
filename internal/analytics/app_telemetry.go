package analytics

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// AppTelemetryBucket mirrors goke-telemetry's daily bucket schema.
type AppTelemetryBucket struct {
	Platform string `json:"platform"`
	Channel  string `json:"channel"`
	Version  string `json:"version"`
	OS       string `json:"os"`
	Count    int64  `json:"count"`
}

type rawAppDailyFile struct {
	Date    string                        `json:"date"`
	Total   int64                         `json:"total"`
	Buckets map[string]AppTelemetryBucket `json:"buckets"`
}

// AppDailyPoint is one day of App DAU.
type AppDailyPoint struct {
	Date string `json:"date"`
	DAU  int64  `json:"dau"`
}

// AppBreakdownItem is an aggregated count by version/channel/platform/os.
type AppBreakdownItem struct {
	Key   string  `json:"key"`
	Count int64   `json:"count"`
	Share float64 `json:"share"`
}

// AppTelemetryResponse is returned by GET /api/analytics/app-telemetry.
type AppTelemetryResponse struct {
	Enabled   bool               `json:"enabled"`
	Site      string             `json:"site"`
	From      string             `json:"from"`
	To        string             `json:"to"`
	TotalDAU  int64              `json:"total_dau"`
	LatestDAU int64              `json:"latest_dau"`
	AvgDAU    float64            `json:"avg_dau"`
	PeakDAU   int64              `json:"peak_dau"`
	PeakDate  string             `json:"peak_date,omitempty"`
	Daily     []AppDailyPoint    `json:"daily"`
	Versions  []AppBreakdownItem `json:"versions"`
	Channels  []AppBreakdownItem `json:"channels"`
	Platforms []AppBreakdownItem `json:"platforms"`
	OSes      []AppBreakdownItem `json:"oses"`
}

// AppErrorRecord mirrors goke-telemetry's error report schema.
type AppErrorRecord struct {
	Code        string `json:"code"`
	ReceivedAt  string `json:"received_at"`
	Platform    string `json:"platform"`
	Channel     string `json:"channel"`
	Version     string `json:"version"`
	OS          string `json:"os"`
	DeviceModel string `json:"device_model,omitempty"`
	Source      string `json:"source"`
	Summary     string `json:"summary"`
	Detail      string `json:"detail,omitempty"`
	Fatal       bool   `json:"fatal"`
	Note        string `json:"note,omitempty"`
}

// AppErrorsListResponse is returned by GET /api/analytics/app-errors.
type AppErrorsListResponse struct {
	Enabled bool             `json:"enabled"`
	Site    string           `json:"site"`
	Total   int              `json:"total"`
	Rows    []AppErrorRecord `json:"rows"`
}

const errorCodeAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

// NormalizeAppErrorCode validates and uppercases a GK-XXXX-XXXX code (preventing path traversal).
func NormalizeAppErrorCode(raw string) (string, bool) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if len(code) != 12 || !strings.HasPrefix(code, "GK-") || code[7] != '-' {
		return "", false
	}
	for i, ch := range code {
		if i == 0 || i == 1 || i == 2 || i == 7 {
			continue
		}
		if !strings.ContainsRune(errorCodeAlphabet, ch) {
			return "", false
		}
	}
	return code, true
}

// QueryAppTelemetry reads daily/*.json from telemetryDir within [fromDay, toDay] (YYYY-MM-DD inclusive).
func QueryAppTelemetry(site, telemetryDir, fromDay, toDay string) (AppTelemetryResponse, error) {
	resp := AppTelemetryResponse{
		Enabled:   true,
		Site:      site,
		From:      fromDay,
		To:        toDay,
		Daily:     []AppDailyPoint{},
		Versions:  []AppBreakdownItem{},
		Channels:  []AppBreakdownItem{},
		Platforms: []AppBreakdownItem{},
		OSes:      []AppBreakdownItem{},
	}
	dailyDir := filepath.Join(telemetryDir, "daily")
	entries, err := os.ReadDir(dailyDir)
	if errors.Is(err, os.ErrNotExist) {
		return resp, nil
	}
	if err != nil {
		return resp, err
	}

	byDate := make(map[string]rawAppDailyFile)
	verMap := make(map[string]int64)
	chanMap := make(map[string]int64)
	platMap := make(map[string]int64)
	osMap := make(map[string]int64)

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		day := strings.TrimSuffix(e.Name(), ".json")
		if (fromDay != "" && day < fromDay) || (toDay != "" && day > toDay) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dailyDir, e.Name()))
		if err != nil {
			continue
		}
		var doc rawAppDailyFile
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		doc.Date = day
		byDate[day] = doc
		for _, b := range doc.Buckets {
			if b.Count <= 0 {
				continue
			}
			verMap[nonEmpty(b.Version, "unknown")] += b.Count
			chanMap[nonEmpty(b.Channel, "unknown")] += b.Count
			platMap[nonEmpty(b.Platform, "unknown")] += b.Count
			osMap[nonEmpty(b.OS, "unknown")] += b.Count
		}
	}

	// Build continuous date axis when fromDay & toDay are valid dates.
	startT, errS := time.Parse("2006-01-02", fromDay)
	endT, errE := time.Parse("2006-01-02", toDay)
	if errS == nil && errE == nil && !endT.Before(startT) && endT.Sub(startT) <= 400*24*time.Hour {
		for d := startT; !d.After(endT); d = d.AddDate(0, 0, 1) {
			day := d.Format("2006-01-02")
			dau := byDate[day].Total
			resp.Daily = append(resp.Daily, AppDailyPoint{Date: day, DAU: dau})
		}
	} else {
		dates := make([]string, 0, len(byDate))
		for d := range byDate {
			dates = append(dates, d)
		}
		sort.Strings(dates)
		for _, day := range dates {
			resp.Daily = append(resp.Daily, AppDailyPoint{Date: day, DAU: byDate[day].Total})
		}
	}

	var activeDays int64
	for _, pt := range resp.Daily {
		resp.TotalDAU += pt.DAU
		if pt.DAU > 0 {
			activeDays++
		}
		if pt.DAU > resp.PeakDAU {
			resp.PeakDAU = pt.DAU
			resp.PeakDate = pt.Date
		}
	}
	if len(resp.Daily) > 0 {
		resp.LatestDAU = resp.Daily[len(resp.Daily)-1].DAU
	}
	if activeDays > 0 {
		resp.AvgDAU = float64(resp.TotalDAU) / float64(activeDays)
	}

	resp.Versions = buildBreakdown(verMap, resp.TotalDAU, 20)
	resp.Channels = buildBreakdown(chanMap, resp.TotalDAU, 10)
	resp.Platforms = buildBreakdown(platMap, resp.TotalDAU, 10)
	resp.OSes = buildBreakdown(osMap, resp.TotalDAU, 20)
	return resp, nil
}

// ListAppErrors reads errors/*.json from telemetryDir, sorted newest-first, with optional search.
func ListAppErrors(site, telemetryDir, q string, limit, offset int) (AppErrorsListResponse, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	if offset < 0 {
		offset = 0
	}
	resp := AppErrorsListResponse{
		Enabled: true,
		Site:    site,
		Rows:    []AppErrorRecord{},
	}
	errDir := filepath.Join(telemetryDir, "errors")
	entries, err := os.ReadDir(errDir)
	if errors.Is(err, os.ErrNotExist) {
		return resp, nil
	}
	if err != nil {
		return resp, err
	}

	needle := strings.ToLower(strings.TrimSpace(q))
	all := make([]AppErrorRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(errDir, e.Name()))
		if err != nil {
			continue
		}
		var rec AppErrorRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			continue
		}
		if needle != "" && !matchesErrorQuery(rec, needle) {
			continue
		}
		rec.Detail = "" // omit large stacktrace in list view
		all = append(all, rec)
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].ReceivedAt != all[j].ReceivedAt {
			return all[i].ReceivedAt > all[j].ReceivedAt
		}
		return all[i].Code > all[j].Code
	})

	resp.Total = len(all)
	if offset >= len(all) {
		return resp, nil
	}
	end := offset + limit
	if end > len(all) {
		end = len(all)
	}
	resp.Rows = all[offset:end]
	return resp, nil
}

// GetAppError loads a single full error record by its GK-XXXX-XXXX code.
func GetAppError(telemetryDir, rawCode string) (AppErrorRecord, error) {
	code, ok := NormalizeAppErrorCode(rawCode)
	if !ok {
		return AppErrorRecord{}, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(telemetryDir, "errors", code+".json"))
	if err != nil {
		return AppErrorRecord{}, err
	}
	var rec AppErrorRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return AppErrorRecord{}, err
	}
	return rec, nil
}

// FormatAppErrorMarkdown formats an AppErrorRecord into clean, AI-friendly Markdown.
func FormatAppErrorMarkdown(site string, rec AppErrorRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Error Report `%s`\n\n", rec.Code)
	fmt.Fprintf(&b, "- **Site**: %s\n", site)
	fmt.Fprintf(&b, "- **Received At**: %s\n", rec.ReceivedAt)
	fmt.Fprintf(&b, "- **Client**: %s (%s) v%s\n", rec.Platform, rec.Channel, rec.Version)
	fmt.Fprintf(&b, "- **OS**: %s\n", rec.OS)
	if rec.DeviceModel != "" {
		fmt.Fprintf(&b, "- **Device**: %s\n", rec.DeviceModel)
	}
	fmt.Fprintf(&b, "- **Source**: %s (fatal=%v)\n", rec.Source, rec.Fatal)
	fmt.Fprintf(&b, "- **Summary**: %s\n", rec.Summary)
	if rec.Note != "" {
		fmt.Fprintf(&b, "- **User Note**: %s\n", rec.Note)
	}
	b.WriteString("\n## Stacktrace / Detail\n\n```text\n")
	b.WriteString(strings.TrimRight(rec.Detail, "\n"))
	b.WriteString("\n```\n")
	return b.String()
}

func matchesErrorQuery(rec AppErrorRecord, needle string) bool {
	fields := []string{
		rec.Code, rec.Summary, rec.Source, rec.Version, rec.OS,
		rec.DeviceModel, rec.Platform, rec.Channel, rec.Note,
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), needle) {
			return true
		}
	}
	return false
}

func buildBreakdown(counts map[string]int64, total int64, limit int) []AppBreakdownItem {
	out := make([]AppBreakdownItem, 0, len(counts))
	for k, c := range counts {
		var share float64
		if total > 0 {
			share = float64(c) / float64(total)
		}
		out = append(out, AppBreakdownItem{Key: k, Count: c, Share: share})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// ErrorShareEntry is a temporary public read-only link for sharing one error report (e.g. with an AI assistant).
type ErrorShareEntry struct {
	Token     string    `json:"token"`
	Site      string    `json:"site"`
	Code      string    `json:"code"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ErrorShareStore manages short-lived public share tokens persisted as JSON.
type ErrorShareStore struct {
	mu      sync.Mutex
	file    string
	entries map[string]ErrorShareEntry
	now     func() time.Time
}

// NewErrorShareStore loads or initializes a persistent share store at filePath (or in-memory if empty).
func NewErrorShareStore(filePath string) *ErrorShareStore {
	st := &ErrorShareStore{
		file:    filePath,
		entries: make(map[string]ErrorShareEntry),
		now:     func() time.Time { return time.Now().UTC() },
	}
	if filePath != "" {
		if raw, err := os.ReadFile(filePath); err == nil {
			var list []ErrorShareEntry
			if json.Unmarshal(raw, &list) == nil {
				now := st.now()
				for _, e := range list {
					if e.Token != "" && e.ExpiresAt.After(now) {
						st.entries[e.Token] = e
					}
				}
			}
		}
	}
	return st
}

// Create mints a random 24-byte hex share token with TTL clamped to [1h, 168h] (default 24h).
func (s *ErrorShareStore) Create(site, code string, ttlHours int) (ErrorShareEntry, error) {
	if ttlHours <= 0 {
		ttlHours = 24
	}
	if ttlHours > 168 {
		ttlHours = 168
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return ErrorShareEntry{}, err
	}
	token := hex.EncodeToString(buf)

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.pruneLocked(now)
	entry := ErrorShareEntry{
		Token:     token,
		Site:      site,
		Code:      code,
		CreatedAt: now,
		ExpiresAt: now.Add(time.Duration(ttlHours) * time.Hour),
	}
	s.entries[token] = entry
	s.persistLocked()
	return entry, nil
}

// Resolve returns an active (non-expired) share entry for token.
func (s *ErrorShareStore) Resolve(token string) (ErrorShareEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	entry, ok := s.entries[token]
	if !ok {
		return ErrorShareEntry{}, false
	}
	if !entry.ExpiresAt.After(now) {
		delete(s.entries, token)
		s.persistLocked()
		return ErrorShareEntry{}, false
	}
	return entry, true
}

// Revoke deletes a share token immediately.
func (s *ErrorShareStore) Revoke(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.entries[token]; !ok {
		return false
	}
	delete(s.entries, token)
	s.persistLocked()
	return true
}

func (s *ErrorShareStore) pruneLocked(now time.Time) {
	for k, v := range s.entries {
		if !v.ExpiresAt.After(now) {
			delete(s.entries, k)
		}
	}
}

func (s *ErrorShareStore) persistLocked() {
	if s.file == "" {
		return
	}
	list := make([]ErrorShareEntry, 0, len(s.entries))
	for _, v := range s.entries {
		list = append(list, v)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.file), 0o750)
	tmp := s.file + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, s.file)
	}
}
